package proxy

import (
	"context"
	"io"
	"net"
	"time"

	"github.com/djylb/netx"
	"github.com/djylb/netx/udpflow"
	"github.com/djylb/nps/lib/conn"
	"github.com/djylb/nps/lib/model"
	"github.com/djylb/nps/lib/rate"
)

const (
	// udpSessionIdleTimeout ends a session once neither direction has
	// carried a datagram for this long.
	udpSessionIdleTimeout = 60 * time.Second
	// udpSessionQueue is how many datagrams of a session wait to be relayed.
	udpSessionQueue = 1024
)

type UdpModeServer struct {
	*BaseServer
	listener *udpflow.PacketListener
}

func NewUdpModeServer(bridge NetBridge, task *model.Tunnel, allowLocalProxy bool) *UdpModeServer {
	return &UdpModeServer{BaseServer: NewBaseServer(bridge, task, allowLocalProxy)}
}

// Bind opens the UDP socket. Each visitor address becomes a session; the
// datagrams of all of them are limited by the task's rates, dropping those
// over the limits.
func (s *UdpModeServer) Bind() error {
	return s.BindLocked(func() error {
		if s.listener != nil {
			return nil
		}
		udp, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP(s.Task.ListenIP()), Port: s.Task.Port})
		if err != nil {
			return err
		}
		pc := rate.NewVisitorPacketConn(udp, s.Task.Client.Rate, s.Task.RateLimiter())
		s.listener = udpflow.NewPacketListener(pc,
			udpflow.WithPacketAcceptFilter(func(peer net.Addr, _ []byte) bool {
				return !s.Bridge.IsServer() || !datagramDenied(peer, s.Bridge.GlobalSource(), s.Task.Client, s.Task.View().Source)
			}),
			udpflow.WithPacketIdleTimeout(udpSessionIdleTimeout),
			udpflow.WithPacketQueue(udpSessionQueue),
		)
		return nil
	})
}

func (s *UdpModeServer) Start() error {
	if err := s.Bind(); err != nil {
		return err
	}
	for {
		c, err := s.listener.Accept()
		if err != nil {
			return nil
		}
		trace("udp session", "client", s.Task.Client.Id, "tunnel", s.Task.Id, "src_ip", srcIP(c.RemoteAddr()))
		go s.serve(c)
	}
}

// serve relays the datagrams of visitor, one session, through a link to the
// client until either side ends or the session idles out.
func (s *UdpModeServer) serve(visitor net.Conn) {
	defer func() { _ = visitor.Close() }()
	if s.Bridge.IsServer() {
		release, err := s.AcquireForwarding(s.Task.Client, s.Task.ControlGroup())
		if err != nil {
			limitExceeded(s.Task, s.Task.Client.Flow, err)
			return
		}
		defer release()
		if err := conn.CheckFlowLimits(s.Task.Flow, "Task"); err != nil {
			limitExceeded(s.Task, s.Task.Flow, err)
			return
		}
	}
	addr := visitor.RemoteAddr()
	route := s.Task.Route()
	isLocal := s.AllowLocalProxy && route.Target.LocalProxy || s.Task.Client.Id < 0
	link := conn.NewLink(conn.LinkUDP, route.Target.TargetStr, s.Task.Client.Cnf.Crypt, s.Task.Client.Cnf.Compress, addr.String(), isLocal)
	link.Option.Node = route.Node
	clientConn, err := s.Bridge.Session(s.Task.Client.Id).OpenLink(link, s.Task.Id)
	if err != nil {
		relayFailed(s.Task, route.Target.TargetStr, err)
		return
	}
	target := conn.LinkConn(clientConn, link.Crypt, link.Compress, s.Bridge.LinkCert(), isLocal)
	var tunnel net.Conn = conn.NewFlowConn(target, s.Task.Flow, s.Task.Client.Flow)
	if !isLocal || !s.Bridge.IsServer() {
		tunnel = netx.NewFramedConn(tunnel, netx.WithFramedDatagrams())
	}
	defer func() { _ = tunnel.Close() }()
	start := time.Now()
	var in, out int64
	defer func() { connClosed(s.Task, addr, route.Target.TargetStr, in, out, start) }()

	// The PROXY header, if any, goes in front of the first datagram, or of
	// every datagram with ProxyProtocolEach. It is built once.
	var visitorSide io.ReadWriteCloser = visitor
	var hc *headerConn
	if hdr := conn.ProxyProtocolHeader(route.Target.ProxyProtocol, addr, &net.UDPAddr{Port: s.Task.Port}); hdr != nil {
		if header, err := hdr.AppendBinary(nil); err != nil {
			log.Warn("proxy protocol header not built", "src_ip", srcIP(addr), "err", err)
		} else {
			hc = &headerConn{Conn: visitor, header: header, each: route.Target.ProxyProtocolEach}
			visitorSide = hc
		}
	}
	// The relay ends with either side and closes both.
	in, out, err = netx.Relay(context.Background(), visitorSide, tunnel)
	if hc != nil {
		in = hc.payload // the datagrams without their headers
	}
	if err != nil && !netx.IsClosed(err) {
		log.Debug("udp session ended", "src_ip", srcIP(addr), "err", err)
	}
}

// headerConn is the visitor side of a session whose datagrams carry a PROXY
// header: Read puts the header in front of each datagram it returns, of the
// first only unless each is set.
type headerConn struct {
	net.Conn
	header  []byte
	payload int64 // the bytes read without the headers
	each    bool
}

func (c *headerConn) Read(p []byte) (int, error) {
	h := len(c.header)
	if h == 0 {
		n, err := c.Conn.Read(p)
		c.payload += int64(n)
		return n, err
	}
	if len(p) <= h {
		return 0, io.ErrShortBuffer
	}
	n, err := c.Conn.Read(p[h:])
	if err != nil {
		return n, err
	}
	copy(p, c.header)
	c.payload += int64(n)
	if !c.each {
		c.header = nil // later datagrams go without
	}
	return n + h, nil
}

func (s *UdpModeServer) Close() error {
	var listener *udpflow.PacketListener
	s.MarkClosed(func() { listener = s.listener })
	if listener != nil {
		_ = listener.Close()
	}
	return nil
}
