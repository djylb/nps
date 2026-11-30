package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/djylb/nps/lib/connprofile"
	"github.com/zmuxio/zmux-go"
)

// raceStagger is how long an attempt of a type=auto race has before the next
// one starts beside it.
const raceStagger = 250 * time.Millisecond

var errRaceLost = errors.New("another carrier won")

// raceGate lets one attempt of a race send its Hello at a time. Another that
// gets there meanwhile waits for the outcome: the holder's failure is its
// turn, the holder's success the end of it, before it has told the server
// anything.
type raceGate struct {
	tok  chan struct{}
	won  chan struct{}
	once sync.Once
}

func newRaceGate() *raceGate {
	return &raceGate{tok: make(chan struct{}, 1), won: make(chan struct{})}
}

func (g *raceGate) acquire(ctx context.Context) error {
	select {
	case g.tok <- struct{}{}:
		return nil
	case <-g.won:
		return errRaceLost
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *raceGate) release() { <-g.tok }

func (g *raceGate) win() { g.once.Do(func() { close(g.won) }) }

type raceGateKey struct{}

func raceGateOf(ctx context.Context) *raceGate {
	g, _ := ctx.Value(raceGateKey{}).(*raceGate)
	return g
}

// entryOrder ranks an entry of a race (the attempts of one candidate) by the
// cache on network: its stage (0, 1 cooling down: every attempt cools, 2
// standby), when its cooldown ends, its tier and its best score.
type entryOrder struct {
	until time.Time
	score float64
	stage int
	tier  int
}

func (d *Dialer) entryOrder(g []connprofile.Candidate, network string) entryOrder {
	o := entryOrder{stage: 1, tier: g[0].Tier}
	for _, a := range g {
		sc := d.cache.Score(cacheKey(a, network), carrierKind(a), "")
		o.score = max(o.score, sc.Score)
		switch {
		case sc.CoolingUntil.IsZero():
			o.stage = 0
		case o.until.IsZero() || sc.CoolingUntil.Before(o.until):
			o.until = sc.CoolingUntil
		}
	}
	if g[0].Standby {
		o.stage = 2
	}
	return o
}

// raceGroups returns the entries of the attempts in the order to dial them,
// the attempts of one entry together, in rounds: the entries not cooling
// down by tier and score, then those cooling down by the end of their
// cooldowns, then the standby ones. A later round runs only when the ones
// before it failed: a session without pipes tries every carrier at once
// (connectivity first), yet a carrier cooling down that would win by its
// shorter handshake (quic at a long RTT) is dialed only when nothing else
// connects.
func (d *Dialer) raceGroups(cands []connprofile.Candidate, network string) (first, cooling, standby [][]connprofile.Candidate) {
	byRaw := map[string][]connprofile.Candidate{}
	var raws []string
	for _, c := range cands {
		if _, ok := byRaw[c.Raw]; !ok {
			raws = append(raws, c.Raw)
		}
		byRaw[c.Raw] = append(byRaw[c.Raw], c)
	}
	orders := map[string]entryOrder{}
	for _, r := range raws {
		orders[r] = d.entryOrder(byRaw[r], network)
	}
	slices.SortStableFunc(raws, func(a, b string) int {
		oa, ob := orders[a], orders[b]
		if n := cmp.Compare(oa.stage, ob.stage); n != 0 {
			return n
		}
		if oa.stage == 1 {
			if n := oa.until.Compare(ob.until); n != 0 {
				return n
			}
		}
		return cmp.Or(cmp.Compare(oa.tier, ob.tier), cmp.Compare(ob.score, oa.score))
	})
	for _, r := range raws {
		switch orders[r].stage {
		case 0:
			first = append(first, byRaw[r])
		case 1:
			cooling = append(cooling, byRaw[r])
		default:
			standby = append(standby, byRaw[r])
		}
	}
	return first, cooling, standby
}

// reportStart records a session start over c in the cache, and the attempts
// that failed before it in the same Dial: those count against their carriers
// only when another got through, so that a Dial that fails as a whole, as
// with the network down, cools nothing (connectivity first).
func (d *Dialer) reportStart(c connprofile.Candidate, failed []connprofile.Candidate, network string) {
	d.report(c, network, zmux.CacheUsable)
	for _, f := range failed {
		d.report(f, network, zmux.CacheFailed)
	}
}

// dialRace dials type=auto: the entries staggered, one winner, each round of
// raceGroups only when those before it failed. A round that fails is one failure of Dial.
func (d *Dialer) dialRace(ctx context.Context, cands []connprofile.Candidate) (*clientSession, error) {
	network := d.network()
	first, cooling, standby := d.raceGroups(cands, network)
	var errs []error
	var failed []connprofile.Candidate
	for _, set := range [][][]connprofile.Candidate{first, cooling, standby} {
		if len(set) == 0 {
			continue
		}
		s, c, lost, err := d.raceSet(ctx, set)
		failed = append(failed, lost...)
		if err == nil {
			d.mu.Lock()
			d.last = c.Key()
			d.mu.Unlock()
			d.reportStart(c, failed, network)
			return s, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	if len(errs) == 0 {
		return nil, errors.New("no candidate can start a session")
	}
	return nil, errors.Join(errs...)
}

// raceResult is the outcome of one entry of a race.
type raceResult struct {
	err    error
	s      *clientSession
	failed []connprofile.Candidate // attempts that failed on their own
	c      connprofile.Candidate
}

// raceSet dials set, one entry and, every raceStagger or at a failure, the
// next. It waits for every attempt it started; the session it returns is the
// only one the server saw committed. failed is the attempts that failed on
// their own, not by losing the race.
func (d *Dialer) raceSet(ctx context.Context, set [][]connprofile.Candidate) (s *clientSession, c connprofile.Candidate, failed []connprofile.Candidate, err error) {
	gate := newRaceGate()
	rctx, cancel := context.WithCancel(context.WithValue(ctx, raceGateKey{}, gate))
	defer cancel()
	results := make(chan raceResult, len(set))
	var wg sync.WaitGroup
	defer wg.Wait()
	start := func(g []connprofile.Candidate) {
		wg.Go(func() { results <- d.dialEntry(rctx, g, gate) })
	}
	start(set[0])
	next, pending := 1, 1
	t := time.NewTimer(raceStagger)
	defer t.Stop()
	var errs []error
	for pending > 0 {
		select {
		case r := <-results:
			pending--
			failed = append(failed, r.failed...)
			if r.err == nil {
				cancel()
				return r.s, r.c, failed, nil
			}
			if !errors.Is(r.err, errRaceLost) {
				errs = append(errs, fmt.Errorf("%s: %w", r.c.Raw, r.err))
			}
			if next < len(set) {
				start(set[next])
				next++
				pending++
				t.Reset(raceStagger)
			}
		case <-t.C:
			if next < len(set) {
				start(set[next])
				next++
				pending++
				t.Reset(raceStagger)
			}
		}
	}
	return nil, connprofile.Candidate{}, failed, errors.Join(errs...)
}

// dialEntry tries the attempts of one entry in turn, the first that
// establishes wins the race.
func (d *Dialer) dialEntry(ctx context.Context, attempts []connprofile.Candidate, gate *raceGate) raceResult {
	var r raceResult
	for _, r.c = range attempts {
		dctx, cancel := context.WithTimeout(ctx, d.attemptTimeout(r.c))
		s, err := d.attempt(dctx, r.c)
		cancel()
		d.noteH3(r.c, err == nil, err)
		if err == nil {
			gate.win()
			r.s, r.err = s, nil
			return r
		}
		r.err = err
		if ctx.Err() != nil || errors.Is(err, errRaceLost) {
			break
		}
		r.failed = append(r.failed, r.c)
	}
	return r
}

// currentNetwork names the addresses the host has now, what the cache of a
// race is per network.
func currentNetwork() string {
	ifaces, _ := net.Interfaces()
	var out []string
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			out = append(out, ifc.Name+"="+a.String())
		}
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}
