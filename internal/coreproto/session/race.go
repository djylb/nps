package session

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/djylb/nps/lib/connprofile"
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

// autoKey is the cache key of an entry (candidate plus network).
func autoKey(raw, network string) string { return raw + "|" + network }

// raceGroups returns the entries of the attempts in the order to dial them,
// the attempts of one entry together, by score on network (rankLocked), in
// rounds: the entries not cooling down, then those cooling down, then the
// standby ones. A later round runs only when the ones before it failed, so a
// carrier cooling down that would win the race by its shorter handshake
// (quic at a long RTT) is still dialed when nothing else connects, and only
// then.
func (d *Dialer) raceGroups(cands []connprofile.Candidate, network string) (first, cooling, standby [][]connprofile.Candidate) {
	byRaw := map[string][]connprofile.Candidate{}
	var heads []connprofile.Candidate
	for _, c := range cands {
		if _, ok := byRaw[c.Raw]; !ok {
			heads = append(heads, c)
		}
		byRaw[c.Raw] = append(byRaw[c.Raw], c)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	for _, h := range d.rankLocked(heads, network) {
		g := byRaw[h.Raw]
		switch {
		case h.Standby:
			standby = append(standby, g)
		case d.peekLocked(autoKey(h.Raw, network), now).coolUntil.After(now):
			cooling = append(cooling, g)
		default:
			first = append(first, g)
		}
	}
	return first, cooling, standby
}

// dialRace dials type=auto: the entries staggered, one winner, each round of
// raceGroups only when those before it failed. A round that fails is one failure of Dial.
func (d *Dialer) dialRace(ctx context.Context, cands []connprofile.Candidate) (*clientSession, error) {
	network := d.network()
	first, cooling, standby := d.raceGroups(cands, network)
	var errs []error
	for _, set := range [][][]connprofile.Candidate{first, cooling, standby} {
		if len(set) == 0 {
			continue
		}
		s, c, err := d.raceSet(ctx, set, network)
		if err == nil {
			d.mu.Lock()
			d.last = c.Key()
			d.mu.Unlock()
			s.mu.Lock()
			s.autoEntry, s.autoStart = autoKey(c.Raw, network), d.now()
			s.mu.Unlock()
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
	err error
	s   *clientSession
	c   connprofile.Candidate
}

// raceSet dials set, one entry and, every raceStagger or at a failure, the
// next. It waits for every attempt it started; the session it returns is the
// only one the server saw committed.
//
// Each entry that connected or failed on its own counts in its record on
// network; one that lost the race does not.
func (d *Dialer) raceSet(ctx context.Context, set [][]connprofile.Candidate, network string) (*clientSession, connprofile.Candidate, error) {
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
			if r.err == nil {
				cancel()
				d.noteTry(autoKey(r.c.Raw, network), true)
				return r.s, r.c, nil
			}
			if !errors.Is(r.err, errRaceLost) && ctx.Err() == nil {
				d.noteTry(autoKey(r.c.Raw, network), false)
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
	return nil, connprofile.Candidate{}, errors.Join(errs...)
}

// dialEntry tries the attempts of one entry in turn, the first that
// establishes wins the race.
func (d *Dialer) dialEntry(ctx context.Context, attempts []connprofile.Candidate, gate *raceGate) raceResult {
	var last error
	var c connprofile.Candidate
	for _, c = range attempts {
		dctx, cancel := context.WithTimeout(ctx, d.attemptTimeout(c))
		s, err := d.attempt(dctx, c)
		cancel()
		d.noteH3(c, err == nil, err)
		if err == nil {
			gate.win()
			return raceResult{s: s, c: c}
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return raceResult{c: c, err: last}
}

// autoEnded records how long the session's race entry lasted. A
// multi-pipe session records its pipes instead (watchPipe).
func (d *Dialer) autoEnded(s *clientSession) {
	s.mu.Lock()
	entry, start := s.autoEntry, s.autoStart
	s.mu.Unlock()
	if entry == "" || d.multi() {
		return
	}
	d.noteEnded(entry, d.now().Sub(start), false)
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
