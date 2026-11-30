package bridge

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/djylb/holepunch"
	"github.com/djylb/holepunch/coord"
	"github.com/djylb/holepunch/natprobe"
	"github.com/djylb/holepunch/protocol"
	"github.com/djylb/nps/bridge/legacy"
	"github.com/djylb/nps/lib/conn"
	"github.com/djylb/nps/lib/logevent"
	"github.com/djylb/slogx"
)

// p2pLog is the log of P2P sessions, shared with the hole punching library.
var p2pLog = slogx.Module("p2p")

const (
	// p2pHandshakeTimeout bounds reading a P2P request and the TLS handshake
	// that follows it.
	p2pHandshakeTimeout = 10 * time.Second
	// p2pJoinTimeout bounds the wait for the invited provider's join.
	p2pJoinTimeout = 10 * time.Second
	// p2pSlots is how many addresses one session announces the observers at
	// per address family: a family has 16 observers, three ports each.
	p2pSlots = 5
)

// P2PConfig configures the bridge's P2P service: the NAT observers and the
// coordinator that pairs a visitor with a provider.
type P2PConfig struct {
	// BasePort is the first of the observers' three UDP ports, up to 65533,
	// 0 lets the kernel choose;
	// they listen on 0.0.0.0 and, when IPv6 is set and the host allows it,
	// on ::.
	BasePort int
	// IP is p2p_ip: the addresses (IPs or host names, comma separated)
	// announced to the clients; 0.0.0.0 and :: detect the host's IPv4 and
	// IPv6 address.
	IP string
	// IPv6 lets the observers listen on :: too (p2p_ip allows IPv6).
	IPv6        bool
	STUNServers []string          // host:port of public STUN servers handed to the clients; empty: none
	Timeouts    protocol.Timeouts // zero fields take the library defaults
	// PortMapping enables the clients' port mapping methods.
	PortMapping protocol.PortMappingPolicy
}

// p2pService runs the P2P sessions of a bridge.
type p2pService struct {
	host     *coord.Host
	tlsCfg   *tls.Config
	announce *p2pAnnouncer
	ctx      context.Context // ends when the service closes
	cancel   context.CancelFunc

	succeeded, failed atomic.Int64

	mu       sync.Mutex
	invites  map[string]*p2pInvite // by invitation id, while the visitor waits
	nodes    map[string]*p2pBucket // request budget by visitor node (client id and npc UUID)
	clients  map[int]*p2pBucket    // request budget by visitor client id, all its nodes together
	inflight map[int]int           // requests and sessions in progress by visitor client id
}

// P2P request budgets: a visitor node (one npc) may make p2pNodeBurst
// requests at once, refilled at p2pNodeRate per second; all nodes of one
// client together p2pClientBurst at p2pClientRate, with at most
// p2pClientInflight requests and sessions in progress. An npc backs off
// between attempts; these bound clients that do not, wrong passwords
// included, while devices sharing a vkey do not crowd each other out.
const (
	p2pNodeRate       = 1.0
	p2pNodeBurst      = 10.0
	p2pClientRate     = 5.0
	p2pClientBurst    = 30.0
	p2pClientInflight = 32
)

type p2pBucket struct {
	tokens float64
	at     time.Time
}

// take takes a token from b, refilled at rate up to burst.
func (b *p2pBucket) take(now time.Time, rate, burst float64) bool {
	b.tokens = min(burst, b.tokens+now.Sub(b.at).Seconds()*rate)
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// admit takes a request of a visitor node from the budgets; done releases
// it when the request or its session ends.
func (p *p2pService) admit(clientID int, nodeUUID string) bool {
	now := time.Now()
	key := strconv.Itoa(clientID) + "/" + nodeUUID
	p.mu.Lock()
	defer p.mu.Unlock()
	nb := p.nodes[key]
	if nb == nil {
		nb = &p2pBucket{tokens: p2pNodeBurst, at: now}
		p.nodes[key] = nb
	}
	cb := p.clients[clientID]
	if cb == nil {
		cb = &p2pBucket{tokens: p2pClientBurst, at: now}
		p.clients[clientID] = cb
	}
	if p.inflight[clientID] >= p2pClientInflight || !nb.take(now, p2pNodeRate, p2pNodeBurst) || !cb.take(now, p2pClientRate, p2pClientBurst) {
		return false
	}
	p.inflight[clientID]++
	return true
}

// done ends a request or session of the visitor client.
func (p *p2pService) done(clientID int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inflight[clientID]--; p.inflight[clientID] <= 0 {
		delete(p.inflight, clientID)
	}
}

// p2pInvite is an invitation waiting for its provider's join.
type p2pInvite struct {
	providerID int
	token      string
	joined     bool
	join       chan p2pJoined // capacity 1: the claiming join hands its stream over
}

// p2pJoined is the provider's answer: its control stream, the server address
// it reported and whether that address may be used, or its refusal.
type p2pJoined struct {
	c        *conn.Conn
	serverIP string
	trusted  bool
	decline  string
}

var (
	errP2PUnknownInvite = errors.New("unknown or expired invitation")
	errP2PBadToken      = errors.New("join token mismatch")
	errP2PJoined        = errors.New("invitation already joined")
)

// StartP2P starts the NAT observers and the coordinator. It must be called
// before the bridge serves clients; without it P2P requests are refused.
func (s *Bridge) StartP2P(cfg P2PConfig) error {
	svc, err := newP2PService(cfg, s.cert)
	if err != nil {
		return err
	}
	s.p2p.Store(svc)
	return nil
}

// StopP2P closes the P2P service; running sessions end.
func (s *Bridge) StopP2P() {
	if svc := s.p2p.Load(); svc != nil {
		svc.close()
	}
}

func newP2PService(cfg P2PConfig, cert tls.Certificate) (*p2pService, error) {
	if len(cert.Certificate) == 0 {
		return nil, errors.New("p2p: no bridge certificate")
	}
	if cfg.BasePort < 0 || cfg.BasePort > math.MaxUint16-2 {
		return nil, fmt.Errorf("p2p: base port %d out of range", cfg.BasePort)
	}
	ctx, cancel := context.WithCancel(context.Background())
	svc := &p2pService{
		tlsCfg:   &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}},
		announce: newP2PAnnouncer(cfg.IP),
		ctx:      ctx,
		cancel:   cancel,
		invites:  make(map[string]*p2pInvite),
		nodes:    make(map[string]*p2pBucket),
		clients:  make(map[int]*p2pBucket),
		inflight: make(map[int]int),
	}
	// The wildcard sockets follow addresses that change at run time and
	// reply from the address each probe was sent to, so one set serves every
	// address of the host: each peer gets the observers announced at the
	// addresses p2pAnnouncer lists for it. The IPv6 group is left out when
	// the host has no IPv6.
	groups := []natprobe.ObserverGroup{{Bind: netip.IPv4Unspecified(), Slots: p2pSlots}}
	if cfg.IPv6 {
		groups = append(groups, natprobe.ObserverGroup{Bind: netip.IPv6Unspecified(), Slots: p2pSlots, Optional: true})
	}
	host, err := coord.NewHost(ctx, coord.HostConfig{
		Env: holepunch.Env{Logger: p2pLog},
		// The bridge authorizes a pair before it asks for it.
		Policy:      holepunch.PolicyFuncs{Pair: func(context.Context, holepunch.PeerID, holepunch.PeerID) error { return nil }},
		Announce:    svc.announceFor,
		PortMapping: cfg.PortMapping,
		Groups:      groups,
		BasePort:    uint16(cfg.BasePort),
		STUN:        cfg.STUNServers,
		Timeouts:    cfg.Timeouts,
		Families:    p2pFamilies(cfg.IPv6),
	})
	if err != nil {
		cancel()
		return nil, err
	}
	svc.host = host
	if d := host.Diagnose(); cfg.IPv6 && !d.IPv6 {
		p2pLog.Warn("observers listen on ipv4 only", "warnings", d.Warnings)
	}
	return svc, nil
}

// p2pFamilies keeps IPv6 out of the sessions when p2p_ip names no IPv6;
// nil allows both families.
func p2pFamilies(ipv6 bool) []protocol.Family {
	if ipv6 {
		return nil
	}
	return []protocol.Family{protocol.FamilyUDP4}
}

func (p *p2pService) close() {
	p.cancel()
	_ = p.host.Close()
}

// announceFor lists the addresses a peer probes the observers at.
func (p *p2pService) announceFor(ctx context.Context, info coord.AnnounceInfo) []netip.Addr {
	return p.announce.candidates(ctx, info.ReportedServer, info.Client, info.ControlLocal)
}

// p2pAddrs are the addresses of a peer's control stream c as this server
// sees them, with the server address the peer reported when trusted.
func p2pAddrs(c net.Conn, reportedServerIP string, trusted bool) coord.PeerAddresses {
	addrs := coord.PeerAddresses{Client: addrIP(c.RemoteAddr()), ControlLocal: addrIP(c.LocalAddr())}
	if ip, err := netip.ParseAddr(reportedServerIP); trusted && err == nil {
		addrs.ReportedServer = ip.Unmap().WithZone("")
	}
	return addrs
}

// p2pLabels name the parties of a pair in its log lines.
type p2pLabels struct {
	invite                  string // the invitation id, "" for the core protocol
	tunnel, visitor, server int
}

// open opens the pair of a visitor and the provider responder: the
// visitor, whose stream it consumes, probes while the provider joins.
// release ends the pairing's context; it is called once the pair is over.
func (p *p2pService) open(ctx context.Context, visitor coord.Peer, responder string, background bool) (pp *coord.PendingPair, release func(), err error) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(p.ctx, cancel)
	release = func() { stop(); cancel() }
	var opts coord.PairOptions
	if background {
		opts.Mode = protocol.ModeBackground
	}
	pp, err = p.host.Open(ctx, visitor, holepunch.PeerID(responder), opts)
	if err != nil {
		release()
		return nil, nil, err
	}
	return pp, release, nil
}

// report logs the outcome of a pair.
func (p *p2pService) report(l p2pLabels, res coord.PairResult, err error) {
	args := []any{"session", res.SessionID, "tunnel", l.tunnel, "client", l.visitor, "peer", l.server}
	if l.invite != "" {
		args = append(args, "invite", l.invite)
	}
	if err == nil {
		n := p.succeeded.Add(1)
		family := ""
		if path := res.Path[0]; path != nil {
			family = string(path.Family)
		}
		slogx.Emit(context.Background(), p2pLog, &logevent.P2PConnected, append(args, "via", "direct", "family", family,
			"rounds", res.Rounds, "pair", res.PairClass, "connected_total", n, "failed_total", p.failed.Load())...)
		return
	}
	n := p.failed.Add(1)
	args = append(args, "err", err)
	if he, ok := errors.AsType[*holepunch.Error](err); ok {
		args = append(args, "reason", he.Reason, "detail", he.Detail, "side", he.AbortedBy, "advice", he.Advice)
	}
	slogx.Emit(context.Background(), p2pLog, &logevent.P2PFailed, append(args, "connected_total", p.succeeded.Load(), "failed_total", n)...)
}

// abort ends a pair whose provider will not join, the reason sent to the
// waiting visitor, and logs it.
func (p *p2pService) abort(pp *coord.PendingPair, l p2pLabels, reason protocol.Reason, detail string) {
	pp.Abort(reason, protocol.Detail(detail))
	p.report(l, coord.PairResult{}, &holepunch.Error{Reason: reason, Detail: protocol.Detail(detail)})
}

// invite records an invitation for the provider; drop removes it.
func (p *p2pService) invite(providerID int) (id, token string, inv *p2pInvite, drop func(), err error) {
	var raw [48]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", nil, nil, err
	}
	id = base64.RawURLEncoding.EncodeToString(raw[:16])
	token = base64.RawURLEncoding.EncodeToString(raw[16:])
	inv = &p2pInvite{providerID: providerID, token: token, join: make(chan p2pJoined, 1)}
	p.mu.Lock()
	p.invites[id] = inv
	p.mu.Unlock()
	return id, token, inv, func() {
		p.mu.Lock()
		delete(p.invites, id)
		p.mu.Unlock()
		// A join handed over before the removal but never taken.
		select {
		case j := <-inv.join:
			_ = j.c.Close()
		default:
		}
	}, nil
}

// claim accepts the join of an invitation by the invited provider with its
// token, once, and hands the provider's stream to the waiting visitor. The
// hand-over happens under the lock, so that an invitation removed at the
// same time either never gets the stream or finds it when it is removed.
func (p *p2pService) claim(id string, providerID int, token string, j p2pJoined) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	inv := p.invites[id]
	switch {
	case inv == nil || inv.providerID != providerID:
		return errP2PUnknownInvite
	case subtle.ConstantTimeCompare([]byte(token), []byte(inv.token)) != 1:
		return errP2PBadToken
	case inv.joined:
		return errP2PJoined
	}
	inv.joined = true
	inv.join <- j // capacity 1, sent once
	return nil
}

// handleP2PVisitor serves a WorkP2P stream: it checks the request and
// admits it to the visitor's budgets, then runs the session.
func (s *Bridge) handleP2PVisitor(c *conn.Conn, id int, caps legacy.Caps, uuid, tunnelType string) {
	ip, port := srcIPPort(c.RemoteAddr())
	if !caps.P2P {
		p2pLog.Info("p2p request refused", "client", id, "src_ip", ip, "src_port", port, "reason", "unsupported",
			"version", caps.ClientVersion, "min_version", legacy.P2PMinVersion)
		_ = c.Close()
		return
	}
	_ = c.SetDeadline(time.Now().Add(p2pHandshakeTimeout))
	var req legacy.P2PRequest
	if err := legacy.ReadP2P(c, &req); err != nil {
		p2pLog.Debug("reading p2p request failed", "client", id, "src_ip", ip, "src_port", port, "err", err)
		_ = c.Close()
		return
	}
	svc := s.p2p.Load()
	if svc == nil {
		refuseP2P(c, id, legacy.P2PCodeRefused, "P2P is disabled on this server (p2p_port is not set)")
		return
	}
	if !svc.admit(id, uuid) {
		p2pLog.Debug("p2p request dropped", "client", id, "src_ip", ip, "src_port", port, "reason", "busy")
		_ = legacy.WriteP2P(c, legacy.P2PReply{Code: legacy.P2PCodeBusy, Message: "too many P2P requests"})
		_ = c.Close()
		return
	}
	defer svc.done(id)
	s.runP2PSession(svc, c, id, uuid, tunnelType, req)
}

// runP2PSession runs an admitted visitor request: it invites the provider,
// answers the visitor, turns its stream into TLS and opens the pair, so that
// the visitor probes while the provider joins; the provider's stream, turned
// into TLS, joins the pair when the provider answers.
func (s *Bridge) runP2PSession(svc *p2pService, c *conn.Conn, id int, uuid, tunnelType string, req legacy.P2PRequest) {
	g := s.secrets.get(req.Grant, id, uuid)
	if g == nil {
		refuseP2P(c, id, legacy.P2PCodeRefused, "unknown or revoked grant: attach again")
		return
	}
	t := g.tunnel
	node, code, msg := s.secretProvider(g)
	if code != "" {
		refuseP2P(c, id, code, msg)
		return
	}
	if !g.invited(node) {
		refuseP2P(c, id, legacy.P2PCodeRefused, "the grant was revoked")
		return
	}
	inviteID, token, inv, drop, err := svc.invite(t.Client.Id)
	if err != nil {
		refuseP2P(c, id, legacy.P2PCodeBusy, err.Error())
		return
	}
	defer drop()
	invite := legacy.P2PInvite{SessionID: inviteID, Token: token, Policy: g.wire, Grant: g.id, Tunnel: t.Id, Route: t.LogRoute(), Visitor: id}
	if err := node.sendSignal(legacy.P2PPunchStart, invite, p2pHandshakeTimeout); err != nil {
		refuseP2P(c, id, legacy.P2PCodeOffline, fmt.Sprintf("client %d unreachable: %v", t.Client.Id, err))
		return
	}
	l := p2pLabels{invite: inviteID, tunnel: t.Id, visitor: id, server: t.Client.Id}
	vcSig := acceptP2PSignal(c, svc.tlsCfg, legacy.P2PReply{SessionID: inviteID, Tunnel: t.Id, Peer: t.Client.Id})
	if vcSig == nil {
		return
	}
	// The visitor's identity is its node, so that devices sharing a vkey do
	// not share the coordinator's per-key limits. svc.open consumes the signal.
	visitor := coord.Peer{ID: holepunch.PeerID("client:" + strconv.Itoa(id) + "/" + uuid), Signal: vcSig,
		Addresses: p2pAddrs(c, req.ServerIP, p2pDirect(tunnelType))}
	pp, release, err := svc.open(context.Background(), visitor, "client:"+strconv.Itoa(t.Client.Id), req.Background)
	if err != nil {
		svc.report(l, coord.PairResult{}, err)
		return
	}
	defer release()
	joined, state := waitJoin(svc, pp, inv)
	switch {
	case state == joinPairEnded:
		// the visitor left or the pair failed: the library tells which
		res, err := pp.Result()
		svc.report(l, res, err)
		return
	case state == joinTimedOut:
		svc.abort(pp, l, protocol.ReasonPeerOffline, fmt.Sprintf("client %d did not answer the invitation", t.Client.Id))
		return
	case joined.decline != "":
		// A provider without P2P offers no direct transport: the visitor
		// backs off as from a configuration problem.
		svc.abort(pp, l, protocol.ReasonTransportMismatch, fmt.Sprintf("client %d declined: %s", t.Client.Id, joined.decline))
		return
	}
	p2pLog.Debug("p2p peer joined", "invite", inviteID, "tunnel", t.Id, "client", id, "peer", t.Client.Id)
	// PendingPair.Join consumes the fresh signal, including when the pair has ended.
	//goland:noinspection GoResourceLeak
	pcSig := acceptP2PSignal(joined.c, svc.tlsCfg, legacy.P2PReply{SessionID: inviteID})
	if pcSig == nil {
		svc.abort(pp, l, protocol.ReasonPeerOffline, fmt.Sprintf("client %d gone while joining", t.Client.Id))
		return
	}
	res, err := pp.Join(pcSig, coord.JoinOptions{Addresses: p2pAddrs(joined.c, joined.serverIP, joined.trusted)})
	svc.report(l, res, err)
}

// joinState is what waitJoin saw.
type joinState int

const (
	joinArrived joinState = iota
	joinTimedOut
	joinPairEnded
)

// waitJoin waits up to p2pJoinTimeout for the provider's join, while the
// pair is open and the service runs.
func waitJoin(svc *p2pService, pp *coord.PendingPair, inv *p2pInvite) (p2pJoined, joinState) {
	timer := time.NewTimer(p2pJoinTimeout)
	defer timer.Stop()
	select {
	case j := <-inv.join:
		return j, joinArrived
	case <-pp.Done():
		return p2pJoined{}, joinPairEnded
	case <-timer.C:
	case <-svc.ctx.Done():
	}
	return p2pJoined{}, joinTimedOut
}

// handleP2PJoin serves a WorkP2PSession stream: the provider answers an
// invitation, and the stream goes to the visitor's handler.
func (s *Bridge) handleP2PJoin(c *conn.Conn, id int, caps legacy.Caps, tunnelType string) {
	ip, port := srcIPPort(c.RemoteAddr())
	svc := s.p2p.Load()
	if svc == nil || !caps.P2P {
		_ = c.Close()
		return
	}
	_ = c.SetDeadline(time.Now().Add(p2pHandshakeTimeout))
	var join legacy.P2PJoin
	if err := legacy.ReadP2P(c, &join); err != nil {
		p2pLog.Debug("reading p2p join failed", "client", id, "src_ip", ip, "src_port", port, "err", err)
		_ = c.Close()
		return
	}
	j := p2pJoined{c: c, serverIP: join.ServerIP, trusted: p2pDirect(tunnelType)}
	if join.Decline != "" {
		j.decline = join.Decline
		_ = c.Close()
	}
	if err := svc.claim(join.SessionID, id, join.Token, j); err != nil {
		refuseP2P(c, id, legacy.P2PCodeRefused, fmt.Sprintf("join of invitation %q: %v", join.SessionID, err))
	}
}

// p2pDirect reports whether a bridge connection of tunnelType reaches the
// bridge directly, so that the server address its client reports is the
// bridge's own: a WebSocket bridge may sit behind a reverse proxy or CDN.
func p2pDirect(tunnelType string) bool {
	return tunnelType != conn.TransportWS && tunnelType != conn.TransportWSS
}

// secretProvider finds the provider node that serves direct paths of
// grant g; code is empty when the request may proceed.
func (s *Bridge) secretProvider(g *secretGrant) (node *Node, code, msg string) {
	t := g.tunnel
	if !g.policy.Direct() {
		return nil, legacy.P2PCodeRefused, fmt.Sprintf("task %d is reached by the server itself (local proxy): relay only", t.Id)
	}
	route := t.Route()
	v, ok := s.Client.Load(t.Client.Id)
	if !ok {
		return nil, legacy.P2PCodeOffline, fmt.Sprintf("client %d is offline", t.Client.Id)
	}
	if route.Node != "" {
		node, _ = v.(*Client).GetNodeByUUID(route.Node)
	} else {
		node = v.(*Client).GetNode()
	}
	if node == nil || node.GetSignal() == nil {
		return nil, legacy.P2PCodeOffline, fmt.Sprintf("client %d is offline", t.Client.Id)
	}
	if _, vs := node.versions(); !node.Caps().P2P {
		return nil, legacy.P2PCodeUnsupported, fmt.Sprintf("npc %s of client %d does not speak the P2P protocol of this server, upgrade it to %s or newer",
			vs, t.Client.Id, legacy.P2PMinVersion)
	}
	return node, "", ""
}

// refuseP2P answers a P2P request with a refusal and closes the stream.
func refuseP2P(c *conn.Conn, id int, code, msg string) {
	ip, port := srcIPPort(c.RemoteAddr())
	p2pLog.Info("p2p request refused", "client", id, "src_ip", ip, "src_port", port, "reason", code, "detail", msg)
	_ = legacy.WriteP2P(c, legacy.P2PReply{Code: code, Message: msg})
	_ = c.Close()
}

// acceptP2PSignal answers a control stream with reply and completes the TLS
// server handshake. It closes the stream on failure; the returned signal owns
// the stream on success.
func acceptP2PSignal(c *conn.Conn, cfg *tls.Config, reply legacy.P2PReply) holepunch.Signal {
	ip, port := srcIPPort(c.RemoteAddr())
	_ = c.SetDeadline(time.Now().Add(p2pHandshakeTimeout))
	if err := legacy.WriteP2P(c, reply); err != nil {
		p2pLog.Debug("p2p reply failed", "src_ip", ip, "src_port", port, "err", err)
		_ = c.Close()
		return nil
	}
	// A failed handshake closes tc below; otherwise StreamSignal takes ownership.
	//goland:noinspection GoResourceLeak
	tc := tls.Server(c, cfg)
	if err := tc.Handshake(); err != nil {
		p2pLog.Debug("p2p tls handshake failed", "src_ip", ip, "src_port", port, "err", err)
		_ = tc.Close()
		return nil
	}
	_ = c.SetDeadline(time.Time{})
	return holepunch.StreamSignal(tc)
}
