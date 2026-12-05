package bridge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/djylb/nps/bridge/legacy"
	"github.com/djylb/nps/internal/coreproto/coreapi"
	"github.com/djylb/nps/lib/conn"
	"github.com/djylb/nps/lib/model"
	"github.com/djylb/nps/lib/netaddr"
)

const clientConnectGraceWindow = 3 * time.Second

// defaultLinkOpenTimeout bounds opening a link when the link carries no timeout.
const defaultLinkOpenTimeout = 5 * time.Second

// reconnectGrace is how long after its session ended a client counts as
// reconnecting, so that links to it wait for it rather than fail.
const reconnectGrace = 30 * time.Second

func linkOpenTimeout(link *conn.Link) time.Duration {
	if link.Option.Timeout > 0 {
		return link.Option.Timeout
	}
	return defaultLinkOpenTimeout
}

// Session returns the way to open links to client clientId.
func (s *Bridge) Session(clientId int) conn.ClientSession {
	return clientSession{bridge: s, id: clientId}
}

type clientSession struct {
	bridge *Bridge
	id     int
}

// OpenLink asks the client for a connection to link's target, or serves a
// local link itself. taskID is the task the link is for, 0 if none.
func (c clientSession) OpenLink(link *conn.Link, taskID int) (net.Conn, error) {
	return c.bridge.openLink(c.id, link, taskID)
}

func (s *Bridge) openLink(clientId int, link *conn.Link, taskID int) (target net.Conn, err error) {
	if link == nil {
		return nil, errors.New("link is nil")
	}

	// One open of the link, waits included, takes at most its timeout.
	deadline := time.Now().Add(linkOpenTimeout(link))
	clientValue, ok := s.Client.Load(clientId)
	if !ok {
		// A client dropped by a short outage reconnects in seconds: wait for
		// it as long as the link may take to open, instead of failing what
		// arrives in between.
		if clientValue, ok = s.awaitClient(clientId, time.Until(deadline), link.Option.Gone); !ok {
			err = fmt.Errorf("the client %d is not connect", clientId)
			return
		}
	}

	// if the proxy type is local
	if link.LocalProxy || clientId < 0 {
		if link.ConnType == conn.LinkUDP5 {
			//noinspection GoResourceLeak
			serverSide, handlerSide := net.Pipe()
			go conn.HandleUdp5(context.Background(), handlerSide, link.Option.Timeout, "")
			return serverSide, nil
		}
		raw := strings.TrimSpace(link.Host)
		if raw == "" {
			return nil, fmt.Errorf("empty host")
		}
		if before, after, ok := strings.Cut(raw, "://"); ok {
			scheme := strings.ToLower(strings.TrimSpace(before))
			targetStr := strings.TrimSpace(after)
			if targetStr == "" {
				return nil, fmt.Errorf("missing target in %q", raw)
			}
			switch scheme {
			case "tunnel":
				id, convErr := strconv.Atoi(targetStr)
				if convErr != nil {
					return nil, fmt.Errorf("invalid tunnel id %q: %w", targetStr, convErr)
				}
				if taskID != 0 && taskID == id {
					return nil, fmt.Errorf("task %d cannot connect to itself (tunnel://%d)", taskID, id)
				}
				return s.TunnelConn(id, link.RemoteAddr)
			case "bridge":
				// bridge://tcp|tls|ws|wss|mix|web|ipreg
				ctx, cancel := context.WithTimeout(context.Background(), linkOpenTimeout(link))
				defer cancel()
				switch strings.ToLower(targetStr) {
				case conn.TransportTCP:
					return conn.DialVirtual(ctx, s.VirtualTcpListener, link.RemoteAddr)
				case conn.TransportTLS:
					return conn.DialVirtual(ctx, s.VirtualTlsListener, link.RemoteAddr)
				case conn.TransportWS:
					return conn.DialVirtual(ctx, s.VirtualWsListener, link.RemoteAddr)
				case conn.TransportWSS:
					return conn.DialVirtual(ctx, s.VirtualWssListener, link.RemoteAddr)
				case bridgeTargetMix:
					return conn.DialVirtual(ctx, s.VirtualMixListener, link.RemoteAddr)
				case bridgeTargetWeb:
					return s.WebServerConn(ctx, link.RemoteAddr)
				case bridgeTargetIPReg:
					return s.IPRegisterConn(ctx, link.RemoteAddr)
				default:
					return nil, fmt.Errorf("invalid bridge target %q in %q", targetStr, raw)
				}
			default:
				return nil, fmt.Errorf("unsupported scheme %q in %q", scheme, raw)
			}
		}
		network := "tcp"
		if link.ConnType == conn.LinkUDP {
			network = "udp"
		}
		target, err = net.DialTimeout(network, netaddr.FormatAddress(link.Host), linkOpenTimeout(link))
		return
	}

	client := clientValue.(*Client)

	var path linkPath
	var node *Node
	// pick is the choice below again, for a request that has to wait.
	pick := client.GetNode
	serviceKey, isService := strings.CutPrefix(strings.TrimSpace(link.Host), model.ServiceScheme)
	if link.Option.Node != "" {
		// The route chose the node; its absence says nothing about the others.
		pick = func() *Node {
			n, _ := client.GetNodeByUUID(link.Option.Node)
			return n
		}
		if node, ok = client.GetNodeByUUID(link.Option.Node); ok {
			path = node.path()
		}
		if path == nil {
			return nil, fmt.Errorf("node %s of client %d is not connected", link.Option.Node, clientId)
		}
	} else if isService {
		pick = func() *Node {
			n, _ := client.nodeOfService(serviceKey)
			return n
		}
		node, ok = client.nodeOfService(serviceKey)
		if ok {
			path = node.path()
		} else {
			log.Debug("no node reports the service", "client", clientId)
			err = coreapi.ServiceUnavailable()
			client.RemoveOfflineNodes(false)
			return
		}
	} else {
		node = client.GetNode()
		if node != nil {
			path = node.path()
		}
	}

	if node == nil {
		if client.InConnectGraceWindow(clientConnectGraceWindow) || client.awaitingTunnel() {
			err = errors.New("client is connecting, please retry")
			return
		}
		s.delClient(clientId, "closed")
		err = errors.New("the client connect error")
		return
	}
	if path == nil {
		sig := node.GetSignal()
		if sig == nil || sig.IsClosed() {
			if client.InConnectGraceWindow(clientConnectGraceWindow) || client.awaitingTunnel() {
				err = errors.New("client is connecting, please retry")
				return
			}
			s.delClient(clientId, "closed")
			err = errors.New("the client is offline")
			return
		}
		if client.InConnectGraceWindow(clientConnectGraceWindow) || client.awaitingTunnel() {
			err = errors.New("client tunnel is reconnecting, please retry")
			return
		}
		s.delClient(clientId, "closed")
		err = errors.New("the client tunnel is unavailable")
		return
	}

	if node.suspended() {
		if path, err = s.awaitPath(client, pick, time.Until(deadline), link.Option.Gone); err != nil {
			return nil, err
		}
	}
	return path.open(clientId, link)
}

// sourceGonePoll is how often a waiting link looks at its connection.
const sourceGonePoll = 100 * time.Millisecond

// errSourceGone ends a wait whose connection left.
var errSourceGone = errors.New("the connection went away while waiting for the client")

// awaitPath waits, up to timeout, for a way to the client that is not on a
// suspended session (§3.8): pick may find another session, or the one it
// finds resumes. It holds no lock and starts nothing: it sleeps on the
// client's change channel, which every session change closes. It fails at
// once when no session is left to wait for, or when gone, which may be nil,
// says the connection it is waiting for has left.
func (s *Bridge) awaitPath(client *Client, pick func() *Node, timeout time.Duration, gone func() bool) (linkPath, error) {
	t := time.NewTimer(timeout)
	defer t.Stop()
	var goneTick <-chan time.Time
	if gone != nil {
		tick := time.NewTicker(sourceGonePoll)
		defer tick.Stop()
		goneTick = tick.C
	}
	for {
		changed := client.changes()
		node := pick()
		if node == nil {
			return nil, coreapi.TunnelOffline()
		}
		path := node.path()
		if path == nil {
			return nil, coreapi.TunnelOffline()
		}
		if !node.suspended() {
			return path, nil
		}
		select {
		case <-changed:
		case <-goneTick:
			if gone() {
				return nil, errSourceGone
			}
		case <-t.C:
			return nil, coreapi.TunnelOffline()
		case <-s.scope.Done():
			return nil, coreapi.TunnelOffline()
		}
	}
}

// awaitClient waits, up to timeout, for client id to come online, when it is
// an enabled client that dropped less than reconnectGrace ago. It polls: a client that is offline has no
// change channel to sleep on. gone, which may be nil, ends the wait when the
// connection waiting for it has left.
func (s *Bridge) awaitClient(id int, timeout time.Duration, gone func() bool) (any, bool) {
	if c, err := s.store.GetClient(id); err != nil || c == nil || !c.Status {
		return nil, false
	}
	// Only a client that dropped lately may be on its way back: one offline
	// for longer fails at once, as before.
	v, ok := s.droppedAt.Load(id)
	if !ok {
		return nil, false
	}
	timeout = min(timeout, reconnectGrace-time.Since(v.(time.Time)))
	if timeout <= 0 {
		return nil, false
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	tick := time.NewTicker(sourceGonePoll)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if v, ok := s.Client.Load(id); ok {
				return v, true
			}
			if gone != nil && gone() {
				return nil, false
			}
		case <-t.C:
			return nil, false
		case <-s.scope.Done():
			return nil, false
		}
	}
}

// linkPath is how links reach one node, whichever protocol it speaks.
type linkPath interface {
	open(clientId int, link *conn.Link) (net.Conn, error)
}

// legacyPath opens links on a carrier of the old protocol.
type legacyPath struct {
	node   *Node
	tunnel legacy.Carrier
}

func (p legacyPath) open(clientId int, link *conn.Link) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), linkOpenTimeout(link))
	target, err := p.tunnel.OpenStream(ctx)
	cancel()
	if err != nil {
		return nil, err
	}

	if err = legacy.WriteLink(target, link); err != nil {
		log.Debug("writing link failed", "client", clientId, "target", link.Host, "err", err)
		_ = target.Close()
		return nil, err
	}

	caps := p.node.Caps()
	if link.Option.NeedAck && caps.LinkAck {
		if err := legacy.ReadAck(target, link.Option.Timeout); err != nil {
			_ = target.Close()
			log.Debug("reading link ack failed", "client", clientId, "target", link.Host, "err", err)
			p.node.CloseIfTunnelCurrent(p.tunnel)
			return nil, err
		}
	}

	if link.ConnType == conn.LinkUDP && !caps.FramedUDP && p.node.udpWarned.CompareAndSwap(false, true) {
		log.Info("udp link needs a newer npc", "client", clientId, "version", legacy.CoreVersion(caps.Index))
	}
	return target, nil
}

// corePath opens links on a core protocol session, which encrypts and
// compresses them itself.
type corePath struct{ s coreapi.Session }

func (p corePath) open(clientId int, link *conn.Link) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), linkOpenTimeout(link))
	defer cancel()
	req := coreapi.LinkRequest{Source: link.RemoteAddr, WantReply: link.Option.NeedAck, Compress: link.Option.Compress}
	if id, ok := model.ParseServiceTarget(link.Host); ok {
		req.Service = id
		req.Network = coreapi.NetworkTCP
		if link.ConnType == conn.LinkUDP {
			req.Network = coreapi.NetworkUDP
		}
		return p.finish(ctx, clientId, link, req)
	}
	switch link.ConnType {
	case conn.LinkPing:
		if _, err := p.s.Ping(ctx); err != nil {
			return nil, err
		}
		return closedConn(), nil
	case conn.LinkTCP:
		req.Network, req.Target = coreapi.NetworkTCP, netaddr.FormatAddress(link.Host)
	case conn.LinkUDP:
		req.Network, req.Target = coreapi.NetworkUDP, netaddr.FormatAddress(link.Host)
	case conn.LinkUDP5:
		req.Network = coreapi.NetworkUDP
	default:
		return nil, fmt.Errorf("the client %d cannot serve a %s link", clientId, link.ConnType)
	}
	return p.finish(ctx, clientId, link, req)
}

func (p corePath) finish(ctx context.Context, clientId int, link *conn.Link, req coreapi.LinkRequest) (net.Conn, error) {
	target, err := p.s.OpenLink(ctx, req)
	if err != nil {
		log.Debug("opening link failed", "client", clientId, "target", link.Host, "err", err)
		return nil, err
	}
	link.Crypt, link.Compress = false, false
	return target, nil
}

// closedConn is the connection of a link that carries nothing.
func closedConn() net.Conn {
	c, peer := net.Pipe()
	_ = peer.Close()
	return c
}

// Local targets of bridge:// addresses besides the bridge transports.
const (
	bridgeTargetMix   = "mix"
	bridgeTargetWeb   = "web"
	bridgeTargetIPReg = "ipreg"
)
