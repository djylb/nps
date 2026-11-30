package session

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/djylb/nps/lib/connprofile"
	"github.com/zmuxio/zmux-go"
)

func parseAuto(t *testing.T, s string) []connprofile.Candidate {
	t.Helper()
	c, err := connprofile.Parse(s, "")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newAutoDialer(t *testing.T, s string) *Dialer {
	return NewDialer(DialConfig{Candidates: parseAuto(t, s), VKey: "k", Timeout: 2 * time.Second})
}

func TestAutoExpansion(t *testing.T) {
	carriers := func(s string) (out []string) {
		for _, c := range parseAuto(t, s) {
			out = append(out, c.Carrier)
		}
		return out
	}
	if got := carriers("auto://h:1/p"); !slices.Equal(got, []string{"tls", "quic", "wss", "https"}) {
		t.Fatal(got)
	}
	if got := carriers("auto://h:1"); !slices.Equal(got, []string{"tls", "quic"}) {
		t.Fatal(got)
	}
	if _, err := connprofile.Parse("auto://h/p", ""); err == nil {
		t.Fatal("auto without a port")
	}
}

// succeed is what the first attempt to get the gate does.
func succeed(ctx context.Context) (*clientSession, error) {
	if err := raceGateOf(ctx).acquire(ctx); err != nil {
		return nil, err
	}
	return &clientSession{}, nil
}

func TestRaceBlackholedFirstThenSecondAfterStagger(t *testing.T) {
	d := newAutoDialer(t, "auto://h:1")
	start := time.Now()
	var second time.Duration
	d.attempt = func(ctx context.Context, c connprofile.Candidate) (*clientSession, error) {
		if c.Carrier == "tls" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		second = time.Since(start)
		return succeed(ctx)
	}
	s, c, _, err := d.raceSet(context.Background(), splitGroups(d))
	if err != nil {
		t.Fatal(err)
	} else if s == nil || c.Carrier != "quic" {
		t.Fatal(c.Carrier, err)
	}
	if second < raceStagger-10*time.Millisecond {
		t.Fatalf("second started after %v", second)
	}
}

func splitGroups(d *Dialer) [][]connprofile.Candidate {
	first, _, _ := d.raceGroups(d.attempts(d.cfg.Candidates), "n")
	return first
}

func TestRaceOneWinnerWhenSimultaneous(t *testing.T) {
	d := newAutoDialer(t, "auto://h:1/p?http=http/1.1&kinds=streaming")
	var commits atomic.Int32
	release := make(chan struct{})
	d.attempt = func(ctx context.Context, _ connprofile.Candidate) (*clientSession, error) {
		time.Sleep(time.Millisecond)
		<-release
		s, err := succeed(ctx)
		if err == nil {
			commits.Add(1)
		}
		return s, err
	}
	go func() { time.Sleep(3 * raceStagger); close(release) }()
	if _, _, _, err := d.raceSet(context.Background(), splitGroups(d)); err != nil {
		t.Fatal(err)
	}
	if n := commits.Load(); n != 1 {
		t.Fatalf("%d committed", n)
	}
}

func TestRaceHolderFailureLetsTheNextGo(t *testing.T) {
	d := newAutoDialer(t, "auto://h:1")
	holder := make(chan struct{})
	d.attempt = func(ctx context.Context, c connprofile.Candidate) (*clientSession, error) {
		g := raceGateOf(ctx)
		if c.Carrier == "tls" {
			if err := g.acquire(ctx); err != nil {
				return nil, err
			}
			defer g.release()
			<-holder
			return nil, errors.New("rejected")
		}
		return succeed(ctx)
	}
	go func() { time.Sleep(2 * raceStagger); close(holder) }()
	_, c, _, err := d.raceSet(context.Background(), splitGroups(d))
	if err != nil {
		t.Fatal(err)
	} else if c.Carrier != "quic" {
		t.Fatal(c.Carrier, err)
	}
}

func TestAutoCacheAndStandbyOrder(t *testing.T) {
	d := newAutoDialer(t, "auto://h:1/p?http=http/1.1&kinds=streaming")
	cands := d.attempts(d.cfg.Candidates)
	raw := func(g [][]connprofile.Candidate) (out []string) {
		for _, x := range g {
			out = append(out, x[0].Carrier)
		}
		return out
	}
	g, _, _ := d.raceGroups(cands, "n")
	if !slices.Equal(raw(g), []string{"tls", "quic", "wss", "https"}) {
		t.Fatal(raw(g))
	}
	d.report(g[2][0], "n", zmux.CacheUsable) // wss
	if g, _, _ = d.raceGroups(cands, "n"); raw(g)[0] != "wss" {
		t.Fatal(raw(g))
	}
	// Another network has no memory.
	if g, _, _ = d.raceGroups(cands, "m"); raw(g)[0] != "tls" {
		t.Fatal(raw(g))
	}
	withStandby := parseAuto(t, "auto://h:1?standby=true|tls://b:2")
	first, _, standby := newAutoDialer(t, "tls://x:1").raceGroups(connprofile.Attempts(withStandby), "n")
	if len(first) != 1 || first[0][0].Addr != "b:2" || len(standby) != 2 {
		t.Fatal(raw(first), raw(standby))
	}
}

// An entry whose attempts all cool down goes to the later round, by the end
// of its cooldown; one attempt of an entry that does not cool keeps it in the
// first.
func TestAutoCoolingIsNotPreferred(t *testing.T) {
	d := newAutoDialer(t, "auto://h:1/p?http=http/1.1&kinds=streaming,split")
	cands := d.attempts(d.cfg.Candidates)
	byCarrier := func(carrier string) (out []connprofile.Candidate) {
		for _, c := range cands {
			if c.Carrier == carrier {
				out = append(out, c)
			}
		}
		return out
	}
	quic, https := byCarrier("quic"), byCarrier("https")
	d.report(quic[0], "n", zmux.CacheFailed)
	d.report(https[0], "n", zmux.CacheFailed)
	first, cooling, _ := d.raceGroups(cands, "n")
	if len(first) != 3 || len(cooling) != 1 || cooling[0][0].Raw != quic[0].Raw {
		t.Fatal("cooling entry not in the later round")
	}
	d.report(https[1], "n", zmux.CacheFailed)
	if first, cooling, _ = d.raceGroups(cands, "n"); len(first) != 2 || len(cooling) != 2 {
		t.Fatal("an entry whose attempts all cool stays in the first round")
	}
}

// A Dial that fails as a whole cools nothing (the network may be down); the
// attempts that failed before one got through count against their carriers.
func TestRaceFailuresCountOnlyBesideASuccess(t *testing.T) {
	d := newAutoDialer(t, "auto://h:1")
	d.network = func() string { return "n" }
	cands := d.attempts(d.cfg.Candidates)
	cooling := func(c connprofile.Candidate) bool {
		return !d.cache.Score(cacheKey(c, "n"), carrierKind(c), "").CoolingUntil.IsZero()
	}
	d.attempt = func(context.Context, connprofile.Candidate) (*clientSession, error) { return nil, errors.New("down") }
	if _, err := d.dialRace(context.Background(), cands); err == nil {
		t.Fatal("no error")
	}
	if cooling(cands[0]) || cooling(cands[1]) {
		t.Fatal("a failed Dial cooled a carrier")
	}
	d.attempt = func(ctx context.Context, c connprofile.Candidate) (*clientSession, error) {
		if c.Carrier == "tls" {
			return nil, errors.New("refused")
		}
		return succeed(ctx)
	}
	if _, err := d.dialRace(context.Background(), cands); err != nil {
		t.Fatal(err)
	}
	if !cooling(cands[0]) || cooling(cands[1]) {
		t.Fatal("the failure beside a success did not cool tls")
	}
	if sc := d.cache.Score(cacheKey(cands[1], "n"), carrierKind(cands[1]), ""); sc.Attempts != 1 || sc.SuccessWeight == 0 {
		t.Fatalf("the start over quic not recorded: %+v", sc)
	}
}

func TestRaceAllFailIsOneError(t *testing.T) {
	d := newAutoDialer(t, "auto://h:1")
	d.attempt = func(context.Context, connprofile.Candidate) (*clientSession, error) {
		return nil, errors.New("no")
	}
	if _, err := d.dialRace(context.Background(), d.attempts(d.cfg.Candidates)); err == nil {
		t.Fatal("no error")
	}
}
