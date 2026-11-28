package session

import (
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djylb/nps/lib/connprofile"
	"github.com/zmuxio/zmux-go"
)

// linkGroups parses a launch link into its pipe groups.
func linkGroups(t *testing.T, link string) [][]connprofile.Candidate {
	t.Helper()
	l, err := connprofile.ParseLink(link)
	if err != nil {
		t.Fatal(err)
	}
	if l.Common["pipes"] != connprofile.PipesMulti {
		t.Fatalf("pipes %q", l.Common["pipes"])
	}
	c, err := connprofile.Parse(l.Server, "")
	if err != nil {
		t.Fatal(err)
	}
	return connprofile.MultiGroups(c)
}

// checkPlans checks that each group has one pool over one candidate (a group
// of type=auto picks among its own only), Count pipes each.
func checkPlans(t *testing.T, groups [][]connprofile.Candidate, plans []poolPlan, pipes int) {
	t.Helper()
	if len(plans) != len(groups) {
		t.Fatalf("%d pools for %d groups", len(plans), len(groups))
	}
	if n := connprofile.PipeCount(groups); n != pipes {
		t.Fatalf("%d pipes, want %d", n, pipes)
	}
	for i, p := range plans {
		if p.m.Group != groups[i][0].Group || !slices.ContainsFunc(groups[i], func(c connprofile.Candidate) bool { return c.Raw == p.m.Raw }) {
			t.Fatalf("pool %d starts on %s of another group", i, p.m.Raw)
		}
		for _, c := range p.g {
			if c.Group != p.m.Group {
				t.Fatalf("pool %d holds %s of group %d", i, c.Raw, c.Group)
			}
		}
	}
}

func TestPoolsOfHTTPSWithAutoAlts(t *testing.T) {
	groups := linkGroups(t, "npc://k@jp.example:443/pp?type=https&count=3&pipes=multi&alt=auto://127.0.0.1:5556/tun?count=2&alt=auto://h:5555/tun?count=2;dirs=up&alt=auto://h:5555/tun?count=2;dirs=down")
	if len(groups) != 4 {
		t.Fatalf("%d groups", len(groups))
	}
	boot := connprofile.Attempts(groups[0])[0]
	plans := planPools(groups, boot)
	checkPlans(t, groups, plans, 9)
	if plans[0].kind != poolHTTP || !plans[0].booted || plans[0].m.Count != 3 {
		t.Fatalf("%+v", plans[0])
	}
	for _, p := range plans[1:] {
		if p.kind != poolGroup || p.booted || len(p.g) != 4 || p.m.Count != 2 {
			t.Fatalf("%d %v %d", p.kind, p.booted, len(p.g))
		}
	}
	if plans[2].o.ReceiveStandby != zmux.Set(true) || plans[3].o.SendStandby != zmux.Set(true) {
		t.Fatal("dirs of the auto groups lost")
	}
}

func TestPoolsOfAutoWithAutoAlts(t *testing.T) {
	groups := linkGroups(t, "npc://k@h:5555/ws?type=auto&count=2&dirs=up&pipes=multi&alt=auto://h:5555/ws?count=2;dirs=down&alt=auto://h2:5556/ws?count=2")
	if len(groups) != 3 {
		t.Fatalf("%d groups", len(groups))
	}
	boot := groups[0][1] // quic won the race
	plans := planPools(groups, boot)
	checkPlans(t, groups, plans, 6)
	if plans[0].kind != poolGroup || !plans[0].booted || plans[0].m.Carrier != "quic" {
		t.Fatalf("%d %v %s", plans[0].kind, plans[0].booted, plans[0].m.Carrier)
	}
	for _, p := range plans[1:] {
		if p.kind != poolGroup || p.booted {
			t.Fatalf("%d %v", p.kind, p.booted)
		}
	}
	// The same entry in another group is not the boot one.
	same := linkGroups(t, "npc://k@h:5555/ws?type=auto&pipes=multi&alt=auto://h:5555/ws")
	if pl := planPools(same, same[0][0]); !pl[0].booted || pl[1].booted {
		t.Fatal("boot matched by text alone")
	}
}

func TestPoolsOfMixedGroups(t *testing.T) {
	groups := linkGroups(t, "npc://k@jp.example:443/pp?type=https&pipes=multi&alt=tls://h:1?count=2;dirs=down&alt=tls://h:2?count=3;dirs=up&alt=auto://h:5555/tun?count=2;tier=1")
	plans := planPools(groups, connprofile.Attempts(groups[0])[0])
	checkPlans(t, groups, plans, 8)
	want := []int{poolHTTP, poolGroup, poolGroup, poolGroup}
	for i, p := range plans {
		if p.kind != want[i] {
			t.Fatalf("pool %d kind %d", i, p.kind)
		}
	}
	if plans[1].o.SendStandby != zmux.Set(true) || plans[2].o.ReceiveStandby != zmux.Set(true) {
		t.Fatal("dirs of the tls groups lost")
	}
	if plans[3].o.SendPriority != zmux.Set(uint64(1)) {
		t.Fatal("tier of the auto group lost")
	}
}

// scoreDialer is a Dialer on a clock the test moves.
func scoreDialer(t *testing.T) (*Dialer, *time.Time) {
	d := newAutoDialer(t, "auto://h:1")
	now := time.Unix(1_000_000, 0)
	d.now = func() time.Time { return now }
	d.jitter = func() float64 { return 0.5 }
	d.network = func() string { return "n" }
	return d, &now
}

func (d *Dialer) testScore(key string) float64 {
	st := d.testStat(key)
	return st.score()
}

func (d *Dialer) testStat(key string) carrierStat {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.peekLocked(key, d.now())
}

func TestScoreFlakyQUICBelowStableTLS(t *testing.T) {
	d, now := scoreDialer(t)
	tls, quic := autoKey("tls://h:1", "n"), autoKey("quic://h:1", "n")
	d.noteTry(tls, true)
	for range 6 {
		d.noteTry(quic, true)
		*now = now.Add(40 * time.Second)
		d.noteEnded(quic, 40*time.Second, false)
	}
	d.noteEnded(tls, 20*time.Minute, false)
	ts, qs := d.testStat(tls), d.testStat(quic)
	if qs.score() >= ts.score() {
		t.Fatalf("quic %v tls %v", qs.score(), ts.score())
	}
	if !qs.coolUntil.After(*now) || ts.coolUntil.After(*now) {
		t.Fatal("cooling")
	}
	d.mu.Lock()
	r := d.rankLocked(d.cfg.Candidates[:2], "n")
	d.mu.Unlock()
	if r[0].Carrier != "tls" {
		t.Fatal(r[0].Carrier)
	}
}

func TestScoreSurvivingTheWindowKeepsTheRecord(t *testing.T) {
	d, now := scoreDialer(t)
	key := autoKey("quic://h:1", "n")
	for range 3 {
		d.noteTry(key, true)
		d.noteEnded(key, 10*time.Second, false)
	}
	before := d.testStat(key)
	*now = now.Add(5 * time.Minute)
	d.noteTry(key, true)
	d.noteEnded(key, 5*time.Minute, false)
	after := d.testStat(key)
	if after.dropped < 2.9 || after.fails != before.fails {
		t.Fatalf("record cleared: %+v", after)
	}
	// A run of stableReset clears the run of failures, not the counts.
	d.noteEnded(key, stableReset, false)
	if st := d.testStat(key); st.fails != 0 || st.dropped < 2.9 {
		t.Fatalf("%+v", st)
	}
	// Counts halve each half-life.
	*now = now.Add(scoreHalfLife)
	if st := d.testStat(key); st.dropped > 1.6 || st.dropped < 1.4 {
		t.Fatalf("decayed to %v", st.dropped)
	}
}

func TestCooldownBoundsAndJitter(t *testing.T) {
	for _, j := range []float64{0, 0.999} {
		d, now := scoreDialer(t)
		d.jitter = func() float64 { return j }
		key := autoKey("tls://h:1", "n")
		for n := 1; n <= 10; n++ {
			d.noteTry(key, false)
			base := min(coolBase<<(n-1), coolMax)
			got := d.testStat(key).coolUntil.Sub(*now)
			lo, hi := time.Duration(float64(base)*(1-coolJitter)), time.Duration(float64(base)*(1+coolJitter))
			if got < lo || got > hi {
				t.Fatalf("jitter %v failure %d: %v not in [%v, %v]", j, n, got, lo, hi)
			}
		}
	}
	// Three drops within flapWindow cool for flapCool at least.
	d, now := scoreDialer(t)
	d.jitter = func() float64 { return 0 }
	key := autoKey("quic://h:1", "n")
	for range flapDrops {
		d.noteEnded(key, time.Second, false)
		*now = now.Add(time.Minute)
	}
	if got := d.testStat(key).coolUntil.Sub(*now); got < flapCool-flapDrops*time.Minute {
		t.Fatalf("flapping cooled %v", got)
	}
}

func TestPickHysteresis(t *testing.T) {
	d, _ := scoreDialer(t)
	g := d.cfg.Candidates[:2] // tls, quic
	tls, quic := autoKey(g[0].Raw, "n"), autoKey(g[1].Raw, "n")
	pick := func(cur string) string {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.pickLocked(g, cur, "n")[0].Carrier
	}
	d.noteTry(tls, true)
	d.noteEnded(tls, 5*time.Minute, true)
	d.noteTry(quic, true)
	d.noteEnded(quic, 6*time.Minute, true)
	if s, c := d.testScore(quic), d.testScore(tls); s <= c || s >= switchRatio*c {
		t.Fatalf("not close: %v %v", s, c)
	}
	if got := pick(g[0].Raw); got != "tls" {
		t.Fatal("switched on a close score")
	}
	if got := pick(""); got != "quic" {
		t.Fatal("no current: not by rank")
	}
	for range 3 {
		d.noteTry(quic, true)
	}
	d.noteEnded(quic, time.Hour, true)
	if got := pick(g[0].Raw); got != "quic" {
		t.Fatal("kept a much worse carrier")
	}
	// A current carrier that fails gives way at once.
	d.noteEnded(quic, time.Second, false)
	if got := pick(g[1].Raw); got != "tls" {
		t.Fatal("kept a cooling carrier")
	}
}

// A group of type=auto whose first carrier cannot join goes on to the next;
// the pipes of the other groups stay.
func TestGroupJoinFallsBack(t *testing.T) {
	e := start(t, "tcp", rec(1, "key", true))
	qaddr := quicServer(t, e)
	d := e.multi("key", "tcp://"+e.addr+"|auto://"+qaddr+"?count=2")
	d.network = func() string { return "n" }
	cs := e.dial(d)
	s := e.waitOnline()
	waitUntil(t, "1 tcp + 2 quic pipes", func() bool { return len(cs.zc.Pipes()) == 3 && sumPipes(s) == 3 })
	quic := 0
	for _, p := range cs.zc.Pipes() {
		if st, ok := p.Stats(); ok && st.Label == "quic://"+qaddr+"?count=2" {
			quic++
		}
	}
	if quic != 2 {
		t.Fatalf("%d quic pipes", quic)
	}
	if st := d.testStat(autoKey("tls://"+qaddr+"?count=2", "n")); st.att == 0 || st.ok != 0 {
		t.Fatalf("tls record %+v", st)
	}
}

// A quic that joins and drops every 40 s is retried ever more slowly, a
// bounded number of times, until it cools down for long; a stable tls next
// to it is not touched.
func TestFlakyQUICRetriesBackOff(t *testing.T) {
	d, now := scoreDialer(t)
	g := d.cfg.Candidates[:2] // tls, quic
	quic, tls := autoKey(g[1].Raw, "n"), autoKey(g[0].Raw, "n")
	d.noteTry(tls, true)
	end := now.Add(6 * time.Hour)
	var joins []time.Time
	for now.Before(end) {
		// the quic pool alone: it waits for its cooldown, joins, drops.
		next, wait := d.nextTry(g[1:], g[1].Raw, "n", true)
		*now = now.Add(wait)
		joins = append(joins, *now)
		d.noteTry(autoKey(next[0].Raw, "n"), true)
		*now = now.Add(40 * time.Second)
		d.noteEnded(quic, 40*time.Second, false)
	}
	if len(joins) > 30 {
		t.Fatalf("%d joins in 6 h", len(joins))
	}
	for i := 2; i < len(joins); i++ {
		if gap, prev := joins[i].Sub(joins[i-1]), joins[i-1].Sub(joins[i-2]); gap+time.Minute < prev*8/10 {
			t.Fatalf("join %d: gap %v after %v", i, gap, prev)
		}
	}
	if last := joins[len(joins)-1].Sub(joins[len(joins)-2]); last < coolMax*8/10 {
		t.Fatalf("not in long cooldown: %v", last)
	}
	// The group of both picks tls, whose record is untouched.
	if next, wait := d.nextTry(g, g[1].Raw, "n", true); next[0].Carrier != "tls" || wait != 0 {
		t.Fatal(next[0].Carrier, wait)
	}
	if st := d.testStat(tls); st.fails != 0 || st.coolUntil.After(*now) {
		t.Fatalf("%+v", st)
	}
}

// With every candidate failing the group retries slowly but never stops;
// a session without pipes retries at once; a candidate that works again is
// used again.
func TestAllCoolingRetriesSlowlyAndRecovers(t *testing.T) {
	d, now := scoreDialer(t)
	g := d.cfg.Candidates[:2]
	for range 4 {
		for _, c := range g {
			d.noteTry(autoKey(c.Raw, "n"), false)
		}
	}
	next, wait := d.nextTry(g, "", "n", true)
	if len(next) != 1 || wait < coolBase || wait > coolMax*12/10 {
		t.Fatal(len(next), wait)
	}
	if all, w := d.nextTry(g, "", "n", false); len(all) != 2 || w != 0 {
		t.Fatal("a session without pipes waited", len(all), w)
	}
	*now = now.Add(wait)
	d.noteTry(autoKey(next[0].Raw, "n"), true)
	if again, w := d.nextTry(g, next[0].Raw, "n", true); again[0].Raw != next[0].Raw || w != 0 {
		t.Fatal("recovered carrier not used", w)
	}
}

// fakePipe is a pipe whose state the test sets.
type fakePipe struct {
	done   chan struct{}
	usable atomic.Bool
}

func newFakePipe() *fakePipe {
	p := &fakePipe{done: make(chan struct{})}
	p.usable.Store(true)
	return p
}

func (p *fakePipe) Done() <-chan struct{} { return p.done }

func (p *fakePipe) Stats() (zmux.PipeStats, bool) {
	st := zmux.PipeStats{PeerAttached: true, Outbound: zmux.OutboundActive}
	if !p.usable.Load() {
		st.Outbound = zmux.OutboundSuspect
	}
	return st, true
}

// poolSim plays a pool of one group that keeps count usable pipes: a pipe
// that turns unusable stays (zmux keeps alive members) and another is
// joined beside it, after the pool's backoff of a second.
type poolSim struct {
	d      *Dialer
	now    *time.Time
	fakes  map[*livePipe]*fakePipe
	broken func(carrier string) bool // pipes of it turn unusable 6 s after joining
	failed func(carrier string) bool // joins of it fail
	joins  map[string]int
	cur    string
	g      []connprofile.Candidate
	live   []*livePipe
}

func (p *poolSim) run(t *testing.T, span time.Duration, count int) {
	t.Helper()
	end := p.now.Add(span)
	for p.now.Before(end) {
		usable := 0
		p.live = slices.DeleteFunc(p.live, func(l *livePipe) bool {
			if l.check(p.d, false) {
				return true
			}
			if st, _ := l.p.Stats(); st.Outbound == zmux.OutboundActive {
				usable++
			}
			return false
		})
		if usable >= count {
			*p.now = p.now.Add(pipeCheck)
			for l, f := range p.fakes {
				if p.broken(l.key) && p.now.Sub(l.start) >= 6*time.Second {
					f.usable.Store(false)
				}
			}
			continue
		}
		next, wait := p.d.nextTry(p.g, p.cur, "n", true)
		*p.now = p.now.Add(wait + time.Second)
		c := next[0]
		key := autoKey(c.Raw, "n")
		p.joins[c.Carrier]++
		if p.failed(c.Carrier) {
			p.d.noteTry(key, false)
			continue
		}
		p.d.noteTry(key, true)
		p.cur = c.Raw
		f := newFakePipe()
		l := &livePipe{start: *p.now, p: f, key: key}
		p.fakes[l] = f
		p.live = append(p.live, l)
		*p.now = p.now.Add(6 * time.Second)
		if p.broken(c.Carrier) {
			f.usable.Store(false)
		}
	}
}

// A quic pipe that stays alive but turns unusable seconds after joining,
// while the pool joins others beside it, cools quic down: the group goes to
// tls, and quic is retried a bounded number of times.
func TestUnusablePipeCoolsCarrier(t *testing.T) {
	d, now := scoreDialer(t)
	g := []connprofile.Candidate{d.cfg.Candidates[1], d.cfg.Candidates[0]} // quic first, as after a won race
	sim := &poolSim{d: d, now: now, g: g, cur: g[0].Raw, fakes: map[*livePipe]*fakePipe{}, joins: map[string]int{},
		broken: func(c string) bool { return strings.HasPrefix(c, "quic") },
		failed: func(string) bool { return false }}
	sim.run(t, 6*time.Hour, 2)
	t.Log(sim.joins)
	if sim.joins["quic"] > 3 || sim.joins["tls"] != 2 {
		t.Fatalf("joins %v", sim.joins)
	}
	if !d.testStat(autoKey(g[0].Raw, "n")).coolUntil.After(*now) && d.testStat(autoKey(g[0].Raw, "n")).dropped < 0.5 {
		t.Fatal("quic not counted")
	}
}

// With tls unavailable as well, quic keeps being retried, slowly: a bounded
// number of joins in 6 h, never none.
func TestUnusablePipeOnlyCarrierBounded(t *testing.T) {
	d, now := scoreDialer(t)
	g := []connprofile.Candidate{d.cfg.Candidates[1], d.cfg.Candidates[0]}
	sim := &poolSim{d: d, now: now, g: g, cur: g[0].Raw, fakes: map[*livePipe]*fakePipe{}, joins: map[string]int{},
		broken: func(c string) bool { return strings.HasPrefix(c, "quic") },
		failed: func(c string) bool { return c == "tls" }}
	sim.run(t, 6*time.Hour, 2)
	t.Log(sim.joins)
	if n := sim.joins["quic"]; n < 5 || n > 40 {
		t.Fatalf("quic joined %d times in 6 h", n)
	}
	if n := sim.joins["tls"]; n > 40 {
		t.Fatalf("tls tried %d times", n)
	}
}

// A new pipe not yet usable is not a failure within unusableGrace.
func TestNewPipeGrace(t *testing.T) {
	d, now := scoreDialer(t)
	key := autoKey("quic://h:1", "n")
	f := newFakePipe()
	f.usable.Store(false)
	l := &livePipe{start: *now, p: f, key: key}
	*now = now.Add(unusableGrace / 2)
	l.check(d, false)
	if st := d.testStat(key); st.fails != 0 {
		t.Fatal("failed within the grace")
	}
	*now = now.Add(unusableGrace)
	l.check(d, false)
	l.check(d, false)
	close(f.done)
	l.check(d, false)
	if st := d.testStat(key); st.fails != 1 || st.dropped < 0.99 || st.dropped > 1.01 || st.upSec != 0 {
		t.Fatalf("%+v", st)
	}
}
