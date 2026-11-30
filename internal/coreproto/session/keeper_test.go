package session

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/djylb/nps/internal/coreproto/coreapi"
	"github.com/djylb/nps/lib/connprofile"
	"github.com/zmuxio/zmux-go"
)

// The tests of this file run a client session and its server over an
// in-memory network inside a synctest bubble: the time is the bubble's, so
// hours of carrier failures, cooldowns and retries pass deterministically in
// moments, through the Dialer, its controller and the Acceptor as they run.

// bubbleLog starts the asynchronous log output outside the bubbles: its
// worker would otherwise start inside one, waiting on a channel of the
// process, which stops the bubble's clock.
func bubbleLog() { log.Info("session controller test") }

// memAddr is how an address of memNet behaves.
type memAddr struct {
	conns   []net.Conn
	mu      sync.Mutex
	silence atomic.Int64 // carriers go silent this long after they connect; 0 never
	dials   atomic.Int32
	refuse  atomic.Bool // dials fail
}

// memNet is the network of a bubble: each dial is a net.Pipe whose server
// end the Acceptor serves as a tcp carrier.
type memNet struct {
	a     *Acceptor
	ctx   context.Context
	addrs map[string]*memAddr
	wg    sync.WaitGroup
}

func (n *memNet) dial(ctx context.Context, _, addr string) (net.Conn, error) {
	m := n.addrs[addr]
	if m == nil {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("no such host")}
	}
	m.dials.Add(1)
	if m.refuse.Load() {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, srv := net.Pipe()
	n.wg.Go(func() { n.a.Serve(n.ctx, srv, "tcp") })
	m.mu.Lock()
	m.conns = append(m.conns, c, srv)
	m.mu.Unlock()
	if d := time.Duration(m.silence.Load()); d > 0 {
		return newSilentConn(c, time.Now().Add(d)), nil
	}
	return c, nil
}

// cut closes the carriers of addr.
func (m *memAddr) cut() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.conns {
		_ = c.Close()
	}
	m.conns = nil
}

// silentConn is a carrier that stays up but carries nothing from at on, in
// either direction: what a quic path does that lets the handshake through
// and then stalls. Its writes block, as on a stalled path, until it closes.
type silentConn struct {
	net.Conn
	at     time.Time
	closed chan struct{}
	once   sync.Once
}

func newSilentConn(c net.Conn, at time.Time) *silentConn {
	return &silentConn{Conn: c, at: at, closed: make(chan struct{})}
}

func (c *silentConn) Read(p []byte) (int, error) {
	if time.Now().Before(c.at) {
		return c.Conn.Read(p)
	}
	for {
		if _, err := c.Conn.Read(p); err != nil {
			return 0, err
		}
	}
}

func (c *silentConn) Write(p []byte) (int, error) {
	if time.Now().Before(c.at) {
		return c.Conn.Write(p)
	}
	<-c.closed
	return 0, net.ErrClosed
}

func (c *silentConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// bubbleEnv is a server and a client profile in a bubble.
type bubbleEnv struct {
	t   *testing.T
	net *memNet
	d   *Dialer
	cs  *clientSession
}

// startBubble serves the client "key" and dials cands from it, in multi-pipe
// mode when pipes is set; addrs are the addresses of the network.
func startBubble(t *testing.T, cands []connprofile.Candidate, pipes string, addrs ...string) *bubbleEnv {
	t.Helper()
	a, err := NewAcceptor(memStore{rec(1, "key", true)}, Options{ResumeTimeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := a.Start(ctx, coreapi.Hooks{}); err != nil {
		t.Fatal(err)
	}
	n := &memNet{a: a, ctx: ctx, addrs: map[string]*memAddr{}}
	for _, addr := range addrs {
		n.addrs[addr] = &memAddr{}
	}
	d := NewDialer(DialConfig{Candidates: cands, VKey: "key", Agent: "t", Timeout: 5 * time.Second, Pipes: pipes, Dial: n.dial,
		ResumeTimeout: 30 * time.Second, Key: newKey(t)})
	d.network = func() string { return "n" }
	e := &bubbleEnv{t: t, net: n, d: d}
	dctx, dcancel := context.WithTimeout(ctx, 30*time.Second)
	defer dcancel()
	s, err := d.Dial(dctx)
	if err != nil {
		t.Fatal(err)
	}
	e.cs = s.(*clientSession)
	t.Cleanup(func() {
		_ = e.cs.Close()
		<-e.cs.Done()
		cancel()
		_ = a.Close()
		for _, m := range n.addrs {
			m.cut()
		}
		n.wg.Wait()
	})
	return e
}

// managed waits until the controller holds the session.
func (e *bubbleEnv) managed() {
	e.t.Helper()
	for e.cs.keep.control() == nil {
		time.Sleep(10 * time.Millisecond)
	}
}

// pipesOf counts the client's pipes that carry data, by address; the first
// pipe, which has no label, under "".
func (e *bubbleEnv) pipesOf() map[string]int {
	out := map[string]int{}
	for _, p := range e.cs.zc.Pipes() {
		if st, ok := p.Stats(); ok && usable(st) {
			out[e.d.attemptOf(st.Label).Addr]++
		}
	}
	return out
}

// attemptOf is the attempt of a pipe label (its key).
func (d *Dialer) attemptOf(label string) connprofile.Candidate {
	for _, c := range connprofile.Attempts(d.cfg.Candidates) {
		if c.Key() == label {
			return c
		}
	}
	return connprofile.Candidate{}
}

// tcpCand is a tcp candidate of group g asking for count pipes.
func tcpCand(addr string, g, count int) connprofile.Candidate {
	return connprofile.Candidate{Carrier: "tcp", Addr: addr, Raw: "tcp://" + addr, Group: g, Index: g, Count: count, Kinds: []string{}}
}

// groupLink is a boot address and a group of two carriers, the flaky one
// first (it is tried first, as quic is after a won race).
func groupLink() []connprofile.Candidate {
	flaky, good := tcpCand("flaky:1", 1, 2), tcpCand("good:1", 1, 2)
	good.Index = 2
	return []connprofile.Candidate{tcpCand("boot:1", 0, 1), flaky, good}
}

// A carrier that joins and goes silent seconds later fails, cools down and
// gives way to the other carrier of its group, which keeps the group's
// pipes; in six hours it is dialed a few times only.
func TestKeeperUnstableCarrierCoolsAndGivesWay(t *testing.T) {
	bubbleLog()
	synctest.Test(t, func(t *testing.T) {
		e := startBubble(t, groupLink(), connprofile.PipesMulti, "boot:1", "flaky:1", "good:1")
		flaky := e.net.addrs["flaky:1"]
		flaky.silence.Store(int64(5 * time.Second))
		time.Sleep(10 * time.Minute)
		if got := e.pipesOf(); got["good:1"] != 2 || got[""] != 1 {
			t.Fatalf("pipes %v after 10 min", got)
		}
		first := flaky.dials.Load()
		if first == 0 {
			t.Fatal("the flaky carrier was never tried")
		}
		time.Sleep(6 * time.Hour)
		n := flaky.dials.Load()
		t.Logf("flaky dialed %d times in the first 10 min, %d in all", first, n)
		if n > 6 {
			t.Fatalf("the flaky carrier was dialed %d times in 6 h", n)
		}
		if got := e.pipesOf(); got["good:1"] != 2 || got[""] != 1 || got["flaky:1"] != 0 {
			t.Fatalf("pipes %v after 6 h", got)
		}
		sc := e.d.cache.Score(cacheKey(groupLink()[1], "n"), zmux.CarrierRaw, "")
		if sc.ShortDropWeight == 0 {
			t.Fatalf("no short drop recorded: %+v", sc)
		}
	})
}

// A group whose every carrier fails is retried slowly and never given up;
// once a carrier works again the group gets its pipes back.
func TestKeeperAllFailingRetriesSlowlyAndRecovers(t *testing.T) {
	bubbleLog()
	synctest.Test(t, func(t *testing.T) {
		e := startBubble(t, groupLink(), connprofile.PipesMulti, "boot:1", "flaky:1", "good:1")
		flaky, good := e.net.addrs["flaky:1"], e.net.addrs["good:1"]
		flaky.refuse.Store(true)
		good.refuse.Store(true)
		time.Sleep(time.Hour)
		h1 := flaky.dials.Load() + good.dials.Load()
		time.Sleep(5 * time.Hour)
		all := flaky.dials.Load() + good.dials.Load()
		t.Logf("%d dials in the first hour, %d in six", h1, all)
		if all-h1 < 10 {
			t.Fatalf("retries stopped: %d dials in hours 1 to 6", all-h1)
		}
		if all > 60 {
			t.Fatalf("%d dials in 6 h: not slow", all)
		}
		if got := e.pipesOf(); got[""] != 1 {
			t.Fatalf("pipes %v", got)
		}
		good.refuse.Store(false)
		// the longest cooldown is 30 min, plus its jitter
		time.Sleep(40 * time.Minute)
		if got := e.pipesOf(); got["good:1"] != 2 {
			t.Fatalf("pipes %v after the carrier came back", got)
		}
	})
}

// A session without pipes tries at once, whatever its carriers' cooldowns,
// and gets its only pipe back on the same session.
func TestKeeperNoPipesTriesAtOnce(t *testing.T) {
	bubbleLog()
	synctest.Test(t, func(t *testing.T) {
		cands := []connprofile.Candidate{tcpCand("a:1", 0, 1), tcpCand("b:1", 1, 1)}
		e := startBubble(t, cands, "", "a:1", "b:1")
		a, b := e.net.addrs["a:1"], e.net.addrs["b:1"]
		// both carriers cool down long
		for range 6 {
			e.d.report(cands[0], "n", zmux.CacheFailed)
			e.d.report(cands[1], "n", zmux.CacheFailed)
		}
		if e.d.cache.Score(cacheKey(cands[1], "n"), zmux.CarrierRaw, "").CoolingUntil.Before(time.Now().Add(10 * time.Minute)) {
			t.Fatal("not cooling")
		}
		e.managed()
		a.refuse.Store(true)
		before := b.dials.Load()
		a.cut()
		cut := time.Now()
		for e.pipesOf()["b:1"] == 0 && time.Since(cut) < time.Minute {
			time.Sleep(100 * time.Millisecond)
		}
		if took := time.Since(cut); took > 5*time.Second || b.dials.Load() == before {
			t.Fatalf("repaired after %v, %d dials", took, b.dials.Load()-before)
		}
		select {
		case <-e.cs.Done():
			t.Fatal("the session ended")
		default:
		}
	})
}
