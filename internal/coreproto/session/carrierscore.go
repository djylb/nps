package session

import (
	"math"
	"slices"
	"time"

	"github.com/djylb/nps/lib/connprofile"
)

// The record of how the carriers of a profile fared, per network and
// candidate (autoKey). It ranks the entries of a type=auto race and the
// candidates of a group's pipe pool. It lives in the process only.
const (
	// scoreHalfLife is the half-life of every count of a record.
	scoreHalfLife = 6 * time.Hour
	// scoreHorizon is the span stability is judged over: the chance of
	// lasting it is stab, and a score counts it twice.
	scoreHorizon = 30 * time.Minute
	// scorePriorUp is the uptime a record starts with, against which the
	// first drops weigh.
	scorePriorUp = 10 * time.Minute
	// dropWindow is how long a carrier must last for its end not to count as
	// a drop: a path that lets the handshake through and then breaks is not
	// good.
	dropWindow = 60 * time.Second
	// stableReset is how long a carrier must run to clear its run of
	// failures.
	stableReset = 10 * time.Minute
	// coolBase and coolMax bound the cooldown after the n-th failure in a
	// row: coolBase·2^(n−1), at most coolMax, ±coolJitter.
	coolBase   = 30 * time.Second
	coolMax    = 30 * time.Minute
	coolJitter = 0.2
	// flapDrops drops within flapWindow is flapping, cooled for flapCool at
	// least.
	flapDrops  = 3
	flapWindow = 10 * time.Minute
	flapCool   = 10 * time.Minute
	// switchRatio and switchSamples are the hysteresis of a group: the
	// carrier in use gives way to a better one only at this ratio of scores
	// and with this many samples of the better one.
	switchRatio   = 1.25
	switchSamples = 3
	// scoreKeep bounds the records kept; past it, those unused for
	// scoreStale go.
	scoreKeep  = 256
	scoreStale = 8 * scoreHalfLife
)

// carrierStat is the record of one candidate on one network. The counts
// decay with scoreHalfLife, brought up to date lazily (at).
type carrierStat struct {
	at        time.Time     // when the counts were last decayed
	coolUntil time.Time     // the cooldown ends
	drops     []time.Time   // of the last flapWindow, for flapping
	ok        float64       // handshakes or joins that worked
	att       float64       // handshakes or joins tried
	dropped   float64       // ends within dropWindow
	upSec     float64       // seconds of uptime
	cool      time.Duration // the last cooldown before jitter; a run of failures never shortens it
	fails     int           // failures in a row, quick drops included
}

// decay brings the counts of st to now.
func (st *carrierStat) decay(now time.Time) {
	if dt := now.Sub(st.at); dt > 0 && !st.at.IsZero() {
		f := math.Exp2(-float64(dt) / float64(scoreHalfLife))
		st.ok, st.att, st.dropped, st.upSec = st.ok*f, st.att*f, st.dropped*f, st.upSec*f
	}
	if now.After(st.at) {
		st.at = now
	}
}

// score is pSucc·stab²: the chance that a try works times that of lasting
// scoreHorizon twice over.
func (st *carrierStat) score() float64 {
	pSucc := (st.ok + 1) / (st.att + 2)
	lambda := (st.dropped + 0.5) / (st.upSec + scorePriorUp.Seconds())
	stab := math.Exp(-lambda * scoreHorizon.Seconds())
	return pSucc * stab * stab
}

// emptyStat is the record of a candidate never seen.
var emptyStat carrierStat //nolint:gochecknoglobals // read-only zero record

// statLocked is the record of key, made on demand and decayed to now.
func (d *Dialer) statLocked(key string, now time.Time) *carrierStat {
	st := d.scores[key]
	if st == nil {
		if len(d.scores) >= scoreKeep {
			for k, old := range d.scores {
				if now.Sub(old.at) > scoreStale && !old.coolUntil.After(now) {
					delete(d.scores, k)
				}
			}
		}
		st = &carrierStat{at: now}
		d.scores[key] = st
	}
	st.decay(now)
	return st
}

// peekLocked is the record of key as of now, without making one.
func (d *Dialer) peekLocked(key string, now time.Time) carrierStat {
	st := d.scores[key]
	if st == nil {
		return emptyStat
	}
	c := *st
	c.decay(now)
	return c
}

// dropLocked counts a drop of st: a failure, and one towards flapping.
func (d *Dialer) dropLocked(st *carrierStat, now time.Time) {
	st.dropped++
	st.drops = append(slices.DeleteFunc(st.drops, func(t time.Time) bool { return now.Sub(t) >= flapWindow }), now)
	if len(st.drops) > flapDrops {
		st.drops = st.drops[len(st.drops)-flapDrops:]
	}
	d.failLocked(st, now)
}

// failLocked counts a failure of st in a row and cools it.
func (d *Dialer) failLocked(st *carrierStat, now time.Time) {
	st.fails++
	cool := coolMax
	if st.fails <= 16 {
		cool = min(coolBase<<(st.fails-1), coolMax)
	}
	recent := 0
	for _, t := range st.drops {
		if now.Sub(t) < flapWindow {
			recent++
		}
	}
	if recent >= flapDrops {
		cool = max(cool, flapCool)
	}
	cool = max(cool, st.cool)
	st.cool = cool
	cool = time.Duration(float64(cool) * (1 - coolJitter + 2*coolJitter*d.jitter()))
	st.coolUntil = now.Add(cool)
}

// noteTry records a handshake or join of key and how it went.
func (d *Dialer) noteTry(key string, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	st := d.statLocked(key, now)
	st.att++
	if ok {
		st.ok++
		return
	}
	d.failLocked(st, now)
}

// noteEnded records a carrier of key that ended after life; ended by the
// session itself (closing) it is uptime only.
func (d *Dialer) noteEnded(key string, life time.Duration, closing bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	st := d.statLocked(key, now)
	st.upSec += max(life, 0).Seconds()
	switch {
	case closing:
	case life < dropWindow:
		d.dropLocked(st, now)
		return
	}
	if life >= stableReset {
		st.fails, st.cool = 0, 0
	}
}

// noteQuickFail records a carrier of key that turned unusable soon after
// joining: a drop, as noteEnded counts one.
func (d *Dialer) noteQuickFail(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	d.dropLocked(d.statLocked(key, now), now)
}

// noteStable clears the run of failures of key: a carrier of it has run
// for stableReset.
func (d *Dialer) noteStable(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	st := d.statLocked(key, d.now())
	st.fails, st.cool = 0, 0
}

// rankLocked orders cands for network: those cooling down last, the others
// by score, best first; equal ones by tier, then as given.
func (d *Dialer) rankLocked(cands []connprofile.Candidate, network string) []connprofile.Candidate {
	now := d.now()
	type ranked struct {
		c       connprofile.Candidate
		score   float64
		cooling bool
	}
	rs := make([]ranked, len(cands))
	for i, c := range cands {
		st := d.peekLocked(autoKey(c.Raw, network), now)
		rs[i] = ranked{c: c, score: st.score(), cooling: st.coolUntil.After(now)}
	}
	slices.SortStableFunc(rs, func(a, b ranked) int {
		switch {
		case a.cooling != b.cooling:
			if a.cooling {
				return 1
			}
			return -1
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		}
		return a.c.Tier - b.c.Tier
	})
	out := make([]connprofile.Candidate, len(rs))
	for i, r := range rs {
		out[i] = r.c
	}
	return out
}

// pickLocked orders the candidates of a group for its next pipe: by rank,
// except that cur, the candidate in use, stays first unless it is cooling
// down or the best one beats it by switchRatio with switchSamples tries.
func (d *Dialer) pickLocked(cands []connprofile.Candidate, cur, network string) []connprofile.Candidate {
	out := d.rankLocked(cands, network)
	i := slices.IndexFunc(out, func(c connprofile.Candidate) bool { return c.Raw == cur })
	if i <= 0 {
		return out
	}
	now := d.now()
	cs, bs := d.peekLocked(autoKey(cur, network), now), d.peekLocked(autoKey(out[0].Raw, network), now)
	if cs.coolUntil.After(now) || bs.score() >= switchRatio*cs.score() && bs.att >= switchSamples {
		return out
	}
	c := out[i]
	out = slices.Delete(out, i, i+1)
	return slices.Insert(out, 0, c)
}
