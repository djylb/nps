package session

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djylb/netx"
	"github.com/djylb/nps/internal/coreproto/coreapi"
	"github.com/djylb/nps/internal/coreproto/wire"
	"github.com/quic-go/quic-go"
	"github.com/zmuxio/zmux-go"
	"github.com/zmuxio/zmux-go/seal"
	"github.com/zmuxio/zmux-go/zmuxquic"
)

// quicPuncher makes direct paths on loopback: the provider listens and sends
// its address over the control stream, the visitor connects to it.
type quicPuncher struct {
	t     *testing.T
	fail  atomic.Bool
	punch atomic.Int64
}

func (p *quicPuncher) Punch(ctx context.Context, ctrl net.Conn, _, accept bool) (*coreapi.DirectPath, error) {
	p.punch.Add(1)
	if p.fail.Load() {
		return nil, errors.New("no path")
	}
	if accept {
		ln, err := quic.ListenAddr("127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{testCert(p.t)}, NextProtos: []string{"h3"}}, zmuxquic.QUICConfig(nil))
		if err != nil {
			return nil, err
		}
		if _, err := ctrl.Write([]byte(ln.Addr().String() + "\n")); err != nil {
			_ = ln.Close()
			return nil, err
		}
		qc, err := ln.Accept(ctx)
		if err != nil {
			_ = ln.Close()
			return nil, err
		}
		return &coreapi.DirectPath{QUIC: qc, Close: func() { _ = qc.CloseWithError(0, ""); _ = ln.Close() }}, nil
	}
	var buf [64]byte
	n := 0
	for n == 0 || buf[n-1] != '\n' {
		m, err := ctrl.Read(buf[n:])
		if err != nil {
			return nil, err
		}
		n += m
	}
	qc, err := quic.DialAddr(ctx, string(buf[:n-1]), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h3"}}, zmuxquic.QUICConfig(nil))
	if err != nil {
		return nil, err
	}
	return &coreapi.DirectPath{QUIC: qc, Close: func() { _ = qc.CloseWithError(0, "") }}, nil
}

// fixedExit picks the target of a stream that names none.
type fixedExit struct {
	plainExit
	target string
}

func (e fixedExit) Dial(ctx context.Context, network, target string) (net.Conn, error) {
	if target == "" {
		target = e.target
	}
	return e.plainExit.Dial(ctx, network, target)
}

type peerEnv struct {
	*env
	punch    *quicPuncher
	provider *clientSession
	outer    *OuterSessions
	// exitTarget is the target the last server-exit stream named.
	exitTarget atomic.Pointer[string]
	// onDirect, when set, also takes what AddDirect is given.
	onDirect atomic.Pointer[func(in, out uint64)]
	// relayWatch is the changed callback of the last grant's WatchRelay.
	relayWatch atomic.Pointer[func()]
	admit      func(stop func()) (func(), error)
	limiters   func() (coreapi.Limiter, coreapi.Limiter)
	exitErr    error
	echo       string
	// Set before the LINK that should see them.
	// directIn and directOut add up what the grant's AddDirect received.
	directIn, directOut atomic.Uint64
	// usageEvery is the provider's DialConfig.UsageInterval, set by
	// startPeerUsage.
	usageEvery time.Duration
	valid      atomic.Bool
	// askedExit is whether the last LINK asked for the server as the exit.
	askedExit atomic.Bool
	// noRelay is what the grant's RelayAllowed denies.
	noRelay atomic.Bool
}

// setNoRelay changes what RelayAllowed reports and tells the watch.
func (p *peerEnv) setNoRelay(v bool) {
	p.noRelay.Store(v)
	if f := p.relayWatch.Load(); f != nil {
		(*f)()
	}
}

// allowAll is the exit of a provider that reaches everything.
func startPeer(t *testing.T, serverExit bool) *peerEnv {
	t.Helper()
	return startPeerOpts(t, serverExit, 0)
}

func startPeerLanes(t *testing.T, lanes int) *peerEnv {
	t.Helper()
	return startPeerOpts(t, false, lanes)
}

func startPeerOpts(t *testing.T, serverExit bool, lanes int) *peerEnv {
	t.Helper()
	return startPeerUsage(t, serverExit, lanes, 0)
}

// startPeerUsage is startPeerOpts with the provider reporting its direct
// traffic every usageEvery.
func startPeerUsage(t *testing.T, serverExit bool, lanes int, usageEvery time.Duration) *peerEnv {
	t.Helper()
	return startPeerTarget(t, serverExit, lanes, usageEvery, listenEcho(t))
}

// startPeerTarget is startPeerUsage with the provider's target at echo.
func startPeerTarget(t *testing.T, serverExit bool, lanes int, usageEvery time.Duration, echo string) *peerEnv {
	t.Helper()
	p := &peerEnv{punch: &quicPuncher{t: t}, echo: echo, usageEvery: usageEvery}
	p.valid.Store(true)
	p.env = startHooks(t, coreapi.Hooks{
		ResolveLink: func(client int, r coreapi.LinkResolve) (*coreapi.LinkGrant, error) {
			if !bytes.Equal(r.AccessID, wire.AccessID([]byte("secret"))) || !r.Verify([]byte("secret")) {
				return nil, linkError(wire.CodeNotAllowed)
			}
			p.askedExit.Store(r.ServerExit)
			return &coreapi.LinkGrant{Tunnel: 7, Provider: 1, ServerExit: serverExit,
				Policy: coreapi.LinkPolicy{Targets: []string{p.echo}},
				Valid:  p.valid.Load,
				Admit:  p.admit, Limiters: p.limiters,
				RelayAllowed: func() bool { return !p.noRelay.Load() },
				WatchRelay: func(changed func()) func() {
					p.relayWatch.Store(&changed)
					return func() { p.relayWatch.CompareAndSwap(&changed, nil) }
				},
				AddDirect: func(in, out uint64) {
					p.directIn.Add(in)
					p.directOut.Add(out)
					if f := p.onDirect.Load(); f != nil {
						(*f)(in, out)
					}
				},
				ServeExit: func(ctx context.Context, c net.Conn, _, target string, ack func() error) error {
					if p.exitErr != nil {
						return p.exitErr
					}
					if a, ok := c.RemoteAddr().(*net.TCPAddr); !ok || !a.IP.IsLoopback() {
						t.Errorf("remote %v", c.RemoteAddr())
					}
					p.exitTarget.Store(&target)
					if err := ack(); err != nil {
						return err
					}
					u, err := net.Dial("tcp", p.echo)
					if err == nil {
						_, _, _ = netx.Relay(ctx, c, u, netx.WithRelayHalfClose())
					}
					return nil
				}}, nil
		},
		Coordinate: func(ctx context.Context, q coreapi.PunchPair) {
			_, _, _ = netx.Relay(ctx, q.Visitor, q.Provider)
		},
	}, rec(1, "prov", true), rec(2, "vis", true), rec(3, "other", true))
	d := func(vkey string) DialConfig {
		return DialConfig{Candidates: p.cands(p.addr), VKey: vkey, Agent: "t", Timeout: 3 * time.Second, Puncher: p.punch, Exit: plainExit{}, MaxLanes: lanes, UsageInterval: usageEvery,
			PeerExit: func(coreapi.LinkPolicy) (coreapi.Exit, error) { return fixedExit{plainExit{}, p.echo}, nil }}
	}
	p.provider = p.dial(NewDialer(d("prov")))
	p.waitOnline()
	p.outer = NewOuterSessions(NewDialer(d("vis")))
	t.Cleanup(p.outer.Close)
	return p
}

func (p *peerEnv) visitor(t *testing.T, mode uint64, idle time.Duration) *Visitor {
	t.Helper()
	v := NewVisitor(VisitorConfig{Outer: p.outer, Access: []byte("secret"), Mode: mode, RelayIdle: idle, Tick: 20 * time.Millisecond, Timeout: 5 * time.Second})
	t.Cleanup(func() { _ = v.Close() })
	return v
}

func peerCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func echoOnce(t *testing.T, ctx context.Context, v *Visitor, msg string) {
	t.Helper()
	c, err := v.OpenLink(ctx, coreapi.LinkRequest{Network: coreapi.NetworkTCP, ProviderTarget: true, WantReply: true})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() { _ = c.Close() }()
	checkEcho(t, c, msg)
}

func checkEcho(t *testing.T, c net.Conn, msg string) {
	t.Helper()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}
	b := make([]byte, len(msg))
	if _, err := io.ReadFull(c, b); err != nil || string(b) != msg {
		t.Fatalf("echo %q %v", b, err)
	}
}

func waitPipes(t *testing.T, v *Visitor, what string, f func(direct, relay bool) bool) {
	t.Helper()
	waitUntil(t, what, func() bool {
		l := v.live()
		if l == nil || l.zc == nil {
			return false
		}
		var d, r bool
		for _, p := range l.zc.PipeStats() {
			if usable(p) {
				d = d || isDirectPipe(p)
				r = r || !isDirectPipe(p)
			}
		}
		return f(d, r)
	})
}

func TestPeerRelayMode(t *testing.T) {
	p := startPeer(t, false)
	v := p.visitor(t, wire.ConnRelay, 10*time.Millisecond)
	ctx := peerCtx(t)
	echoOnce(t, ctx, v, "relay")
	time.Sleep(200 * time.Millisecond)
	waitPipes(t, v, "relay stays", func(d, r bool) bool { return r && !d })
	if p.punch.punch.Load() != 0 {
		t.Fatal("relay mode punched")
	}
}

func TestPeerDirectMode(t *testing.T) {
	p := startPeer(t, false)
	v := p.visitor(t, wire.ConnDirect, time.Minute)
	echoOnce(t, peerCtx(t), v, "direct")
	waitPipes(t, v, "direct only", func(d, r bool) bool { return d && !r })
}

// Auto: relay first, direct joins, relay closes idle and the visitor leaves
// the server; a lost direct path comes back through a new relay, the stream
// surviving.
func TestPeerAutoRelayClosesAndRejoins(t *testing.T) {
	p := startPeer(t, false)
	v := p.visitor(t, wire.ConnAuto, 100*time.Millisecond)
	ctx := peerCtx(t)
	c, err := v.OpenLink(ctx, coreapi.LinkRequest{Network: coreapi.NetworkTCP, ProviderTarget: true, WantReply: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	checkEcho(t, c, "first")
	waitPipes(t, v, "direct alone", func(d, r bool) bool { return d && !r })
	waitUntil(t, "outer idle", func() bool { return p.outer.live() == nil })
	checkEcho(t, c, "direct only")

	p.punch.fail.Store(true)
	v.live().closeDirect()
	waitPipes(t, v, "relay back", func(_, r bool) bool { return r })
	checkEcho(t, c, "after rejoin")

	p.punch.fail.Store(false)
	v.live().mu.Lock()
	v.live().nextTry = time.Time{}
	v.live().mu.Unlock()
	waitPipes(t, v, "direct again", func(d, r bool) bool { return d && !r })
	checkEcho(t, c, "direct again")
}

func TestPeerRevokedByServer(t *testing.T) {
	p := startPeer(t, false)
	v := p.visitor(t, wire.ConnRelay, time.Minute)
	ctx := peerCtx(t)
	echoOnce(t, ctx, v, "up")
	l := v.live()
	p.a.RevokeLinks(func(tunnel, visitor, provider int) bool { return tunnel == 7 && visitor == 2 && provider == 1 })
	waitUntil(t, "nested closed", func() bool { return l.ended() })
}

func linkReply(t *testing.T, ctx context.Context, s *clientSession) wire.LinkReply {
	t.Helper()
	return linkReplyMode(t, ctx, s, wire.ConnRelay)
}

func linkReplyMode(t *testing.T, ctx context.Context, s *clientSession, mode uint64) wire.LinkReply {
	t.Helper()
	ekm, err := s.zc.ExportKeyingMaterial(wire.AccessExportLabel, nil, wire.AccessExportLen)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := wire.AppendLinkOpen(&wire.LinkOpen{Access: wire.AppendAccess([]byte("secret"), ekm), ConnMode: mode})
	st, err := s.zc.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetPreamble(info)
	_ = st.Flush()
	rep, err := wire.ReadReply(st, replyLimit)
	if err != nil || rep.Code != 0 {
		t.Fatal(rep, err)
	}
	r, err := wire.ParseLinkReply(rep.Fields)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func wantPipeRefused(t *testing.T, ctx context.Context, s *clientSession, id uint64) {
	t.Helper()
	info, _ := wire.AppendPathOpen(&wire.PathOpen{Op: wire.OpPipe, LinkID: id})
	st, err := s.zc.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetPreamble(info)
	_ = st.Flush()
	wantReset(t, st, wire.CodeNotAllowed)
}

// A link_id is the visitor client's, and only while the grant holds (§4.6).
func TestPeerPathChecks(t *testing.T) {
	p := startPeer(t, false)
	ctx := peerCtx(t)
	vis, err := p.outer.get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := linkReply(t, ctx, vis)
	other := p.dial(NewDialer(DialConfig{Candidates: p.cands(p.addr), VKey: "other", Agent: "t", Timeout: 3 * time.Second}))
	wantPipeRefused(t, ctx, other, r.LinkID)
	wantPipeRefused(t, ctx, vis, r.LinkID+1)
	p.valid.Store(false)
	wantPipeRefused(t, ctx, vis, r.LinkID)
}

// A visitor that reconnects still holds its link.
func TestPeerVisitorOfflineKeepsLink(t *testing.T) {
	p := startPeer(t, false)
	ctx := peerCtx(t)
	vis, err := p.outer.get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := linkReply(t, ctx, vis)
	_ = vis.Close()
	<-vis.Done()
	if p.a.linkOf(r.LinkID) == nil {
		t.Fatal("link gone with the visitor")
	}
	again, err := p.outer.get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if l := p.a.linkOf(r.LinkID); l == nil || l.visitor != 2 || again == nil {
		t.Fatal("link lost")
	}
}

// The session of a client that provides a live link stays, whatever its
// visitors need; p2p_visitor_keep_server keeps it too.
func TestOuterMayDisconnect(t *testing.T) {
	p := startPeer(t, false)
	ctx := peerCtx(t)
	s, err := p.outer.get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v := NewVisitor(VisitorConfig{Outer: p.outer})
	defer func() { _ = v.Close() }()
	s.mu.Lock()
	s.provided = map[uint64]*providerLink{1: {}}
	s.mu.Unlock()
	p.outer.setNeed(v, false)
	if p.outer.live() == nil {
		t.Fatal("a provider's session closed")
	}
	s.mu.Lock()
	s.provided = nil
	s.mu.Unlock()
	p.outer.Keep = true
	p.outer.setNeed(v, false)
	if p.outer.live() == nil {
		t.Fatal("kept session closed")
	}
	p.outer.Keep = false
	p.outer.Hosting = func() bool { return true }
	p.outer.setNeed(v, false)
	if p.outer.live() == nil {
		t.Fatal("hosting session closed")
	}
	p.outer.Hosting = nil
	p.outer.setNeed(v, false)
	if p.outer.live() != nil {
		t.Fatal("idle session kept")
	}
}

func TestPeerProviderGoneRevokes(t *testing.T) {
	p := startPeer(t, false)
	ctx := peerCtx(t)
	vis, _ := p.outer.get(ctx)
	r := linkReply(t, ctx, vis)
	_ = p.provider.Close()
	waitUntil(t, "link dropped", func() bool { return p.a.linkOf(r.LinkID) == nil })
}

func TestPeerServerExit(t *testing.T) {
	p := startPeer(t, true)
	v := p.visitor(t, wire.ConnAuto, time.Minute)
	ctx := peerCtx(t)
	c, err := v.OpenLink(ctx, coreapi.LinkRequest{Network: coreapi.NetworkTCP, Target: p.echo, WantReply: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	checkEcho(t, c, "exit")
	c2, err := v.OpenLink(ctx, coreapi.LinkRequest{Network: coreapi.NetworkTCP, ProviderTarget: true, WantReply: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()
	checkEcho(t, c2, "no target")
	if got := p.exitTarget.Load(); got == nil || *got != "" {
		t.Fatalf("server exit got target %v", got)
	}
	s, err := p.outer.get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	info, err := wire.AppendStreamOpen(&wire.StreamOpen{Op: wire.OpTCP, ProviderTarget: true})
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.zc.OpenStreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.SetPreamble(info)
	_ = st.Flush()
	wantReset(t, st, wire.CodeMalformed)
	if p.punch.punch.Load() != 0 {
		t.Fatal("server exit punched")
	}
}

// concurrentEcho runs six streams at once, checks every byte, and returns the
// most outbound lanes a pipe had.
func concurrentEcho(t *testing.T, ctx context.Context, v *Visitor) int {
	t.Helper()
	var most atomic.Int64
	stop := make(chan struct{})
	var watch sync.WaitGroup
	watch.Go(func() {
		for {
			if l := v.live(); l != nil {
				for _, s := range l.zc.PipeStats() {
					if int64(s.LanesOut) > most.Load() {
						most.Store(int64(s.LanesOut))
					}
				}
			}
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	})
	var wg sync.WaitGroup
	for i := range 6 {
		c, err := v.OpenLink(ctx, coreapi.LinkRequest{Network: coreapi.NetworkTCP, ProviderTarget: true, WantReply: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		_ = c.SetDeadline(time.Now().Add(15 * time.Second))
		data := bytes.Repeat([]byte{byte(i + 1), byte(i * 3), 7}, 4<<20/3)
		wg.Go(func() {
			if _, err := c.Write(data); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() {
			got := make([]byte, len(data))
			if _, err := io.ReadFull(c, got); err != nil || !bytes.Equal(got, data) {
				t.Errorf("stream %d: corrupted or short: %v", i, err)
			}
		})
	}
	wg.Wait()
	close(stop)
	watch.Wait()
	return int(most.Load())
}

// Bound on the direct path: concurrent streams spread over several lanes,
// within session_max_lanes.
func TestPeerLanesOnDirect(t *testing.T) {
	p := startPeer(t, false)
	v := p.visitor(t, wire.ConnDirect, time.Minute)
	ctx := peerCtx(t)
	echoOnce(t, ctx, v, "x")
	n := concurrentEcho(t, ctx, v)
	t.Logf("lanes out: %d", n)
	if n < 2 || n > DefaultMaxLanes {
		t.Fatalf("%d lanes", n)
	}
	for _, s := range mustLive(v.live()).zc.PipeStats() {
		if s.RecordMode != zmux.RecordBound || s.Carrier != zmux.CarrierQUIC {
			t.Fatalf("pipe %+v", s.RecordMode)
		}
	}
}

func TestPeerLanesCapped(t *testing.T) {
	p := startPeerLanes(t, 3)
	v := p.visitor(t, wire.ConnDirect, time.Minute)
	ctx := peerCtx(t)
	echoOnce(t, ctx, v, "x")
	n := concurrentEcho(t, ctx, v)
	t.Logf("lanes out: %d", n)
	if n < 2 || n > 3 {
		t.Fatalf("%d lanes, cap 3", n)
	}
}

func TestPeerRelayOneLane(t *testing.T) {
	p := startPeer(t, false)
	v := p.visitor(t, wire.ConnRelay, time.Minute)
	ctx := peerCtx(t)
	echoOnce(t, ctx, v, "x")
	if n := concurrentEcho(t, ctx, v); n != 1 {
		t.Fatalf("%d lanes on a relay", n)
	}
	for _, s := range mustLive(v.live()).zc.PipeStats() {
		if s.RecordMode != zmux.RecordSealed {
			t.Fatalf("relay in %v", s.RecordMode)
		}
	}
}

// secureLie declares a carrier secure that is not.
type secureLie struct{ io.WriteCloser }

func (*secureLie) CarrierSecure() bool { return true }

func (*secureLie) ExportKeyingMaterial(string, []byte, int) ([]byte, error) {
	return make([]byte, 32), nil
}

// A relay is no secure carrier: Bound is refused on it.
func TestPeerRelayRefusesBound(t *testing.T) {
	p := startPeer(t, false)
	ctx := peerCtx(t)
	vis, err := p.outer.get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := linkReply(t, ctx, vis)
	info, _ := wire.AppendPathOpen(&wire.PathOpen{Op: wire.OpPipe, LinkID: r.LinkID})
	pipe, err := vis.zc.OpenPipeStream(ctx, &zmux.PipeStreamOptions{Info: info})
	if err != nil {
		t.Fatal(err)
	}
	pipe = relayPipe(pipe)
	if zmux.IsCarrierSecure(pipe) {
		t.Fatal("relay declared secure")
	}
	handle, psk, _ := seal.DeriveHandlePSK(r.LinkKey, []byte(linkDomain), nil)
	ectx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := seal.Establish(ectx, pipe, &seal.ClientConfig{Anchor: &anchor{}, RecordMode: zmux.RecordBound, Handle: handle, PSK: psk}); err == nil {
		t.Fatal("Bound established on a relay")
	} else {
		t.Log(err)
	}
	// A visitor lying about its carrier is refused by the provider.
	r2 := linkReply(t, ctx, vis)
	info2, _ := wire.AppendPathOpen(&wire.PathOpen{Op: wire.OpPipe, LinkID: r2.LinkID})
	lying, err := vis.zc.OpenPipeStream(ctx, &zmux.PipeStreamOptions{Info: info2})
	if err != nil {
		t.Fatal(err)
	}
	lying.W = &secureLie{lying.W}
	h2, k2, _ := seal.DeriveHandlePSK(r2.LinkKey, []byte(linkDomain), nil)
	ectx2, cancel2 := context.WithTimeout(ctx, 5*time.Second)
	defer cancel2()
	if _, err := seal.Establish(ectx2, lying, &seal.ClientConfig{Anchor: &anchor{}, RecordMode: zmux.RecordBound, Handle: h2, PSK: k2}); err == nil {
		t.Fatal("provider took Bound on a relay")
	} else {
		t.Log(err)
	}
	if allowNestedMode(zmux.RecordPolicyInput{}, zmux.RecordBound, nil) || allowNestedMode(zmux.RecordPolicyInput{Secure: true}, zmux.RecordTrusted, nil) {
		t.Fatal("record mode allowed")
	}
}

// The nested Hello tells the visitor what the provider decompresses (§9.3).
func TestPeerNestedCompression(t *testing.T) {
	p := startPeer(t, false)
	v := p.visitor(t, wire.ConnRelay, 0)
	ctx := peerCtx(t)
	c, err := v.OpenLink(ctx, coreapi.LinkRequest{Network: coreapi.NetworkTCP, ProviderTarget: true, WantReply: true, Compress: []string{"zstd"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, ok := c.(*linkConn); ok {
		t.Fatal("stream was not compressed")
	}
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 5)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c, b); err != nil || string(b) != "hello" {
		t.Fatalf("%q, %v", b, err)
	}
}

// quotaLimiter refuses every byte once the grant stopped being valid.
type quotaLimiter struct{ valid *atomic.Bool }

func (quotaLimiter) MaxBurstBytes() int64 { return -1 }

func (q quotaLimiter) Acquire(_ context.Context, _, maxBytes int64) (int64, error) {
	if !q.valid.Load() {
		return 0, errors.New("quota")
	}
	return maxBytes, nil
}
func (q quotaLimiter) TryAcquire(_, maxBytes int64) (int64, error) {
	if !q.valid.Load() {
		return 0, errors.New("quota")
	}
	return maxBytes, nil
}
func (quotaLimiter) Refund(int64) {}

// A relay pipe stopped by a quota ends the link at once, well before the
// nested session's resume timeout.
// An expiry (Valid false) ends the whole link.
func TestPeerQuotaEndsLink(t *testing.T) {
	p := startPeer(t, false)
	lim := quotaLimiter{&p.valid}
	p.limiters = func() (coreapi.Limiter, coreapi.Limiter) { return lim, lim }
	v := p.visitor(t, wire.ConnRelay, time.Minute)
	ctx := peerCtx(t)
	echoOnce(t, ctx, v, "up")
	l := v.live()
	p.valid.Store(false)
	c, err := v.OpenLink(ctx, coreapi.LinkRequest{Network: coreapi.NetworkTCP, Target: p.echo})
	if err == nil {
		_, _ = c.Write([]byte("more"))
		defer func() { _ = c.Close() }()
	}
	start := time.Now()
	waitUntil(t, "link ended", func() bool { return l.ended() })
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %v", d)
	}
}

// A visitor's local_proxy reaches the server's resolution as the request
// for the exit; the grant says whether it is one.
func TestPeerVisitorAsksForServerExit(t *testing.T) {
	for _, ask := range []bool{false, true} {
		p := startPeer(t, false)
		v := NewVisitor(VisitorConfig{Outer: p.outer, Access: []byte("secret"), Mode: wire.ConnRelay, ServerExit: ask, Tick: 20 * time.Millisecond, Timeout: 5 * time.Second})
		t.Cleanup(func() { _ = v.Close() })
		c, err := v.OpenLink(peerCtx(t), coreapi.LinkRequest{Network: coreapi.NetworkTCP, Target: p.echo, WantReply: true})
		if err != nil {
			t.Fatal(err)
		}
		checkEcho(t, c, "asked")
		_ = c.Close()
		if got := p.askedExit.Load(); got != ask {
			t.Fatalf("visitor asking %v: the server saw %v", ask, got)
		}
		if l := v.live(); l == nil || l.exit != nil {
			t.Fatalf("the grant did not allow the exit, yet the link is one")
		}
	}
}

// mustLive is p, which a test has seen connected.
func mustLive[T any](p *T) *T {
	if p == nil {
		panic("no live session")
	}
	return p
}

// A server-first target (it speaks on accept) reaches a visitor that sends
// nothing until it has read: the banner crosses the relay, then one echo.
func TestPeerServerFirstBanner(t *testing.T) {
	const banner = "220 hello\r\n"
	p := startPeerTarget(t, false, 0, 0, listenBanner(t, banner))
	v := p.visitor(t, wire.ConnRelay, 0)
	c, err := v.OpenLink(peerCtx(t), coreapi.LinkRequest{Network: coreapi.NetworkTCP, ProviderTarget: true, WantReply: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, len(banner))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != banner {
		t.Fatalf("banner %q, %v", got, err)
	}
	checkEcho(t, c, "ping")
}

// TestPeerSameKeyVisitor: a pure visitor with the provider's own key does not
// come online as the client and the provider stays the one dialing the
// target.
func TestPeerSameKeyVisitor(t *testing.T) {
	p := startPeer(t, false)
	var wrong atomic.Int64
	d := NewDialer(DialConfig{Candidates: p.cands(p.addr), VKey: "prov", Agent: "t", Timeout: 3 * time.Second, Puncher: p.punch, Exit: plainExit{},
		PeerExit: func(coreapi.LinkPolicy) (coreapi.Exit, error) {
			wrong.Add(1)
			return nil, errors.New("the visitor is no provider")
		}})
	outer := NewOuterSessions(d)
	outer.Hold(false, func() bool { return false })
	t.Cleanup(outer.Close)
	v := NewVisitor(VisitorConfig{Outer: outer, Access: []byte("secret"), Mode: wire.ConnAuto, Tick: 20 * time.Millisecond, Timeout: 5 * time.Second})
	t.Cleanup(func() { _ = v.Close() })
	ctx := peerCtx(t)
	echoOnce(t, ctx, v, "same key")
	waitPipes(t, v, "direct", func(d, _ bool) bool { return d })
	echoOnce(t, ctx, v, "same key direct")
	select {
	case s := <-p.online:
		t.Fatalf("visitor came online as client %d", s.ClientID())
	default:
	}
	if wrong.Load() != 0 {
		t.Fatal("the visitor was asked to provide")
	}
	if p.provider.zc.Context().Err() != nil {
		t.Fatal("provider session displaced")
	}
	if got := p.a.providerOf(1); got == nil || got.visitorOnly {
		t.Fatalf("provider of client 1: %v", got)
	}
}

// A failed punch waits its backoff, lengthened to what the server advised.
func TestPunchWaitFollowsAdvice(t *testing.T) {
	cause := errors.New("x")
	for _, tc := range []struct {
		err  error
		want time.Duration
	}{
		{cause, 4 * time.Second},
		{&coreapi.PunchFailure{Err: cause, RetryAfter: time.Minute}, time.Minute},
		{&coreapi.PunchFailure{Err: cause, RetryAfter: time.Second}, 4 * time.Second},
		{fmt.Errorf("wrapped: %w", &coreapi.PunchFailure{Err: cause, RelayOnly: true}), relayOnlyWait},
		{&coreapi.PunchFailure{Err: cause, RelayOnly: true, RetryAfter: time.Hour}, time.Hour},
	} {
		if got := punchWait(tc.err, 4*time.Second); got != tc.want {
			t.Errorf("%v: wait %v, want %v", tc.err, got, tc.want)
		}
	}
}
