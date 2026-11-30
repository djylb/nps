package conn

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"time"

	"github.com/djylb/netx"
	"github.com/djylb/netx/proxyproto"
	"github.com/djylb/netx/safedial"
	"github.com/djylb/netx/socks5"
	"github.com/djylb/nps/lib/crypt"
	"github.com/djylb/nps/lib/netaddr"
	"github.com/djylb/nps/lib/rate"
	"github.com/djylb/slogx"
)

var log = slogx.Module("conn")

// GetConn returns LinkConn of conn limited and counted by rt and entry, as
// rate.NewRateConn does.
func GetConn(conn net.Conn, cpt, snappy bool, rt *rate.Rate, cert *tls.Certificate, isLocal bool, entry ...*rate.Directional) io.ReadWriteCloser {
	return rate.NewRateConn(LinkConn(conn, cpt, snappy, cert, isLocal), rt, entry...)
}

// LinkConn wraps conn, a link to an npc, with its encryption or compression;
// a local link is used as it is. cert is the certificate of the side that
// opened the link, the TLS server of an encrypted link; it is nil on the
// side that accepted it.
func LinkConn(conn net.Conn, cpt, snappy bool, cert *tls.Certificate, isLocal bool) io.ReadWriteCloser {
	switch {
	case isLocal:
		return conn
	case cpt && cert != nil:
		return crypt.NewTlsServerConn(conn, *cert)
	case cpt:
		return crypt.NewTlsClientConn(conn)
	case snappy:
		return NewSnappyConn(conn)
	default:
		return conn
	}
}

// HandleUdp5 relays the SOCKS5 UDP datagrams of serverConn, one per frame,
// through a local UDP socket bound to localIP, if it is an IP address: each
// datagram's payload goes to its destination, and each datagram received
// goes back with its source as the address. It returns, closing serverConn,
// when ctx ends, either side closes or fails, or no datagram passed in
// either direction for timeout.
func HandleUdp5(ctx context.Context, serverConn net.Conn, timeout time.Duration, localIP string) {
	HandleUdp5Policy(ctx, serverConn, timeout, localIP, nil)
}

// UDP5Policy decides the destination of a datagram, addr being host:port. It
// is called with ips nil for a name not yet resolved, where it refuses what
// the name alone refuses, and again with the addresses the name resolved to;
// an IP destination comes with itself as ips.
type UDP5Policy func(addr string, ips []netip.Addr) bool

// HandleUdp5Policy is HandleUdp5 dropping the datagrams allow refuses; nil
// allows all. A name is sent to the address it was judged by.
func HandleUdp5Policy(ctx context.Context, serverConn net.Conn, timeout time.Duration, localIP string, allow UDP5Policy) {
	local, err := net.ListenUDP("udp", netaddr.BuildUDPBindAddr(localIP))
	if err != nil {
		_ = serverConn.Close()
		log.Debug("local udp port not bound", "listen", localIP, "err", err)
		return
	}
	relay := socks5.DatagramRelay{
		IdleTimeout: timeout,
		OnError:     func(err error) { log.Debug("socks5 udp datagram failed", "err", err) },
	}
	//noinspection GoResourceLeak
	var pc safedial.AddrPacketConn = socks5.NewPacketConn(local)
	if allow != nil {
		relay.Allow = func(dst netx.Addr) bool {
			if dst.IP.IsValid() {
				return allow(netip.AddrPortFrom(dst.IP, dst.Port).String(), []netip.Addr{dst.IP})
			}
			return allow(dstAddr(dst), nil)
		}
		pc = udp5Dialer(allow).WrapAddrPacketConn(pc)
	}
	framed := netx.NewFramedConn(serverConn, netx.WithFramedDatagrams())
	if err := relay.Relay(ctx, framed, pc); err != nil {
		log.Debug("socks5 udp relay ended", "err", err)
	}
}

func dstAddr(dst netx.Addr) string {
	return net.JoinHostPort(dst.Name, strconv.Itoa(int(dst.Port)))
}

var errUDP5Refused = errors.New("socks5 udp destination refused")

// udp5Dialer judges every destination by allow. Names are resolved by the
// wrapper that it makes, so that a datagram goes to an address the policy
// has seen and a later answer of the DNS cannot change it.
func udp5Dialer(allow UDP5Policy) *safedial.Dialer {
	return &safedial.Dialer{Policy: safedial.PolicyFunc(func(t safedial.Target) error {
		addr, ips := t.String(), []netip.Addr{t.Addr}
		if t.Name != "" {
			addr = net.JoinHostPort(t.Name, strconv.Itoa(int(t.Port)))
		}
		if !t.Addr.IsValid() { // a name not yet resolved
			ips = nil
		}
		if allow(addr, ips) {
			return nil
		}
		return errUDP5Refused
	})}
}

// CopyWaitGroup relays between conn1, a link to an npc, and conn2. cert is
// the certificate of the side that opened the link, as for LinkConn; the
// limits of task apply on that side only. It returns the bytes written out
// to conn2 and read in from it.
func CopyWaitGroup(conn1, conn2 net.Conn, crypt bool, snappy bool, rt *rate.Rate,
	flows []Flow, cert *tls.Certificate, proxyProtocol int, rb []byte, task Entry, isLocal, isFramed bool) (out, in int64) {
	var limit *rate.Directional
	if cert != nil && task != nil {
		// Client-side relay wrappers stay out of server-side metering.
		limit = task.RateLimiter()
	}
	connHandle := GetConn(conn1, crypt, snappy, rt, cert, isLocal, limit)
	if isFramed {
		// connHandle only wraps conn1, which every path below closes.
		//noinspection GoResourceLeak
		connHandle = netx.NewFramedConn(netx.WrapConn(connHandle, conn1, netx.WithWrapParentClose()), netx.WithFramedDatagrams())
	}
	if proxyHeader := ProxyProtocolHeader(proxyProtocol, conn2.RemoteAddr(), conn2.LocalAddr()); proxyHeader != nil {
		log.Debug("proxy protocol header sent", "version", proxyProtocol, "addr", proxyHeader.Source)
		if _, err := proxyHeader.WriteTo(connHandle); err != nil {
			log.Debug("proxy protocol header not written", "err", err)
			_ = conn1.Close()
			_ = conn2.Close()
			return
		}
	}
	if rb != nil {
		if _, err := connHandle.Write(rb); err != nil {
			log.Debug("pre-read data not written", "err", err)
			_ = conn1.Close()
			_ = conn2.Close()
			return
		}
	}
	remote := ""
	if task != nil {
		if ra := conn2.RemoteAddr(); ra != nil {
			remote = ra.String()
		}
	}
	out, in = relay(connHandle, conn2, flows, task, remote)
	_ = conn1.Close()
	_ = conn2.Close()
	return out, in
}

// ProxyProtocolHeader returns the PROXY protocol header of version 1 or 2
// for a connection from client to target, or nil for any other version. The
// addresses are taken as proxyproto.NewHeader takes them: an unknown or
// unspecified target becomes the zero address of the client's family, and an
// IPv4 and an IPv6 address are both sent as IPv6. A pair that it rejects, such
// as a nil client, an address without an IP or addresses of other types,
// gives a header without addresses ("PROXY UNKNOWN" for version 1, a PROXY
// command of the AF_UNSPEC family for version 2), so that the backend uses
// the connection's own addresses.
func ProxyProtocolHeader(version int, client, target net.Addr) *proxyproto.Header {
	v := proxyproto.Version(version)
	if v != proxyproto.V1 && v != proxyproto.V2 {
		return nil
	}
	h, err := proxyproto.NewHeader(v, client, target)
	if err != nil {
		log.Debug("proxy protocol header without addresses", "err", err)
		return &proxyproto.Header{Version: v}
	}
	return h
}
