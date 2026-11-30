package client

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/djylb/holepunch"
	"github.com/djylb/nps/internal/coreproto/coreapi"
	"github.com/djylb/nps/lib/crypt"
	"github.com/djylb/slogx"
	"github.com/quic-go/quic-go"
)

var p2pLog = slogx.Module("p2p")

// p2pTransportMode is the upper layer both sides of a punch offer: QUIC,
// each side's TransportData its certificate's SHA-256 (0.35.6's encoding).
const p2pTransportMode = "quic"

// p2pIdleTimeout is the QUIC idle timeout of a path without keepalive
// advice; p2pTransportTimeout bounds the QUIC handshake when the session
// names no transport timeout.
const (
	p2pIdleTimeout      = 30 * time.Second
	p2pTransportTimeout = 10 * time.Second
)

var errP2PTransport = errors.New("p2p session did not settle on pinned QUIC")

// QuicConfig is the base of the QUIC configuration of a direct path.
var QuicConfig = &quic.Config{
	KeepAlivePeriod:    10 * time.Second,
	MaxIdleTimeout:     30 * time.Second,
	MaxIncomingStreams: 100000,
}

// p2pLocalAddrs parses local_ip as the preferred local address of the
// direct path's sockets; anything that is not a unicast IP binds every
// address.
func p2pLocalAddrs(localIP string) []netip.Addr {
	a, err := netip.ParseAddr(strings.Trim(strings.TrimSpace(localIP), "[]"))
	if err != nil || a.IsUnspecified() || a.IsMulticast() {
		return nil
	}
	return []netip.Addr{a.Unmap()}
}

// p2pQUICConfig is the base QUIC configuration of a punched path; the
// keepalive, idle and handshake timeouts come from the session (p2pPathQUIC).
func p2pQUICConfig() *quic.Config {
	return &quic.Config{MaxIncomingStreams: QuicConfig.MaxIncomingStreams}
}

// p2pPathQUIC completes base with the timeouts the session advises for its
// path: the handshake bounded by the transport timeout, the idle timeout
// and keepalive by the path's NAT mapping.
func p2pPathQUIC(base *quic.Config, res holepunch.Result) *quic.Config {
	c := base.Clone()
	if c.HandshakeIdleTimeout <= 0 {
		c.HandshakeIdleTimeout = p2pHandshakeTimeout(res)
	}
	if c.MaxIdleTimeout <= 0 {
		c.MaxIdleTimeout = res.Path.Keepalive.Timeout
		if c.MaxIdleTimeout <= 0 {
			c.MaxIdleTimeout = p2pIdleTimeout
		}
	}
	if c.KeepAlivePeriod <= 0 {
		c.KeepAlivePeriod = res.Path.Keepalive.Interval
		if c.KeepAlivePeriod <= 0 || c.KeepAlivePeriod >= c.MaxIdleTimeout {
			c.KeepAlivePeriod = c.MaxIdleTimeout / 3
		}
	}
	return c
}

func p2pHandshakeTimeout(res holepunch.Result) time.Duration {
	if res.TransportTimeout > 0 {
		return res.TransportTimeout
	}
	return p2pTransportTimeout
}

// p2pLocalPin is this side's certificate fingerprint, sent to the peer as
// TransportData.
func p2pLocalPin() []byte {
	return crypt.GetCertFingerprint(*localCert())
}

// p2pServerTLS is the provider's QUIC TLS configuration: the visitor must
// present the certificate with pin, the fingerprint it sent through the
// coordinator. No session tickets: every connection authenticates afresh.
func p2pServerTLS(pin []byte, alpn string) *tls.Config {
	return crypt.PinFingerprint(pin).ServerConfig(&tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{*localCert()},
		SessionTicketsDisabled: true,
		NextProtos:             []string{alpn},
	})
}

// p2pClientTLS is the visitor's QUIC TLS configuration: the provider's
// fingerprint, sent through the coordinator, replaces the chain verification.
func p2pClientTLS(pin []byte, alpn string) *tls.Config {
	return crypt.PinFingerprint(pin).ClientConfig(&tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{*localCert()},
		ServerName:   crypt.GetFakeDomainName(),
		NextProtos:   []string{alpn},
	})
}

// p2pQUIC brings pinned QUIC up on sess's primary socket: the visitor dials
// the confirmed peer address, the provider accepts from it alone. The
// returned path owns sess.
func p2pQUIC(ctx context.Context, sess *holepunch.Session, base *quic.Config, alpn string, accept bool) (*coreapi.DirectPath, error) {
	res := sess.Result()
	if res.TransportMode != p2pTransportMode || len(res.PeerTransportData) == 0 {
		return nil, fmt.Errorf("%w: mode %q", errP2PTransport, res.TransportMode)
	}
	pin, peer := res.PeerTransportData, res.Path.RemoteAddr
	cfg := p2pPathQUIC(base, res)
	ctx, cancel := context.WithTimeout(ctx, p2pHandshakeTimeout(res))
	defer cancel()
	// QUIC drops the peer's late handshake packets by their first byte, so
	// the socket needs no FilterResidual.
	tr := &quic.Transport{Conn: sess.PacketConn()}
	var qc *quic.Conn
	var err error
	if accept {
		qc, err = p2pAccept(ctx, tr, p2pServerTLS(pin, alpn), cfg, peer)
	} else {
		qc, err = tr.Dial(ctx, net.UDPAddrFromAddrPort(peer), p2pClientTLS(pin, alpn), cfg)
	}
	if err != nil {
		_ = tr.Close()
		return nil, fmt.Errorf("p2p quic with %v: %w", peer, err)
	}
	return &coreapi.DirectPath{QUIC: qc, Close: func() {
		_ = qc.CloseWithError(0, "")
		_ = tr.Close()
		_ = sess.Close()
	}}, nil
}

// p2pAccept accepts the QUIC connection of peer on tr, closing any other.
func p2pAccept(ctx context.Context, tr *quic.Transport, t *tls.Config, cfg *quic.Config, peer netip.AddrPort) (*quic.Conn, error) {
	ln, err := tr.Listen(t, cfg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ln.Close() }()
	for {
		qc, err := ln.Accept(ctx)
		if err != nil {
			return nil, err
		}
		if a, ok := qc.RemoteAddr().(*net.UDPAddr); ok && a.AddrPort().Addr().Unmap() == peer.Addr().Unmap() && a.AddrPort().Port() == peer.Port() {
			return qc, nil
		}
		_ = qc.CloseWithError(0, "unexpected peer")
	}
}
