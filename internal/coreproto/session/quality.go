package session

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"time"

	"github.com/djylb/nps/lib/logevent"
	"github.com/djylb/slogx"
	"github.com/zmuxio/zmux-go"
)

// Quality replacement (D172). zmux switches carriers by itself only when a
// handshake fails or a pipe drops; replacing a pipe that stays up but serves
// clearly worse than its siblings is npc's decision, which it hands zmux as a
// ReplaceIntent. A pipe is judged per direction against the best usable
// sibling of its group on the same evidence: carrier loss, queue delay, the
// delivery rate when both are backlogged, and health. The receive direction
// is judged only on what the server reports of it (zmux.Config.PeerQuality);
// against a server without peer reports only the upload direction is.
//
// The values below keep a replacement rare and certain: a pipe must be
// worse by a wide relative and absolute margin (enter), stay so for
// qualityPersist (leaving only below the exit margin, the hysteresis), be
// old enough to have evidence, and its group must be out of the cooldown of
// its last replacement. What the cooldown cannot keep a replacement from,
// landing on the same bad path again, is ReplaceIntent.Avoid's job.
const (
	qualityTick     = 5 * time.Second  // how often the pipes are judged
	qualityMinAge   = 30 * time.Second // a pipe younger than this is not judged
	qualityPersist  = 30 * time.Second // how long a pipe stays worse before it is replaced
	qualityCooldown = 2 * time.Minute  // a group's pause after a replacement
	// qualityAvoid is how long the replacement of a pipe keeps off the
	// candidate the pipe ran on (ReplaceIntent.Avoid). It must outlast the
	// cooldown: when that ends the group is judged again, and a pipe that
	// came back on the same bad path would be the next one replaced. Five
	// minutes is the cooldown plus the time a new pipe needs to be judged
	// (qualityMinAge + qualityPersist) with a margin; the avoidance is only
	// a preference in time, zmux retries the candidate by itself once it ends.
	qualityAvoid = 5 * time.Minute

	lossEnter, lossExit      = 0.05, 0.03 // carrier loss fraction
	lossRatio, lossMargin    = 2.0, 0.02  // and worse than the sibling by ratio x sibling + margin
	lossExitRatio, lossExitM = 1.5, 0.01
	qdelayEnter              = 300 * time.Millisecond
	qdelayExit               = 200 * time.Millisecond
	qdelayRatio, qdelayM     = 3, 100 * time.Millisecond
	qdelayExitRatio          = 2
	qdelayExitM              = 50 * time.Millisecond
	rateEnter, rateExit      = 3.0, 2.0 // the sibling delivers this many times more, both backlogged
)

// Reasons of a replacement, as logged.
const (
	reasonLoss        = "loss"
	reasonQueueDelay  = "queue_delay"
	reasonDelivery    = "delivery"
	reasonUnavailable = "unavailable"
)

// dirObs is the evidence of one direction of a pipe.
type dirObs struct {
	ref                 zmux.QualityReference
	delivery            float64
	loss                float64
	qdelay              time.Duration
	health              zmux.PipeHealthState
	backlogged          bool // delivery measured while the sender was backlogged
	hasDelivery         bool
	hasLoss, hasQDelay  bool
	present             bool
	usable              bool
	deliveryPeer, lossP bool // delivery or loss reported by the peer
}

// memberObs is one member of a session's target as judged.
type memberObs struct {
	id    zmux.MemberID
	group zmux.GroupID
	label string
	age   time.Duration
	batch int       // MaxReplaceBatch of its group, at least 1
	dirs  [2]dirObs // up (send) and down (receive)
}

const (
	dirUp   = 0
	dirDown = 1
)

func dirName(d int) string {
	if d == dirUp {
		return "up"
	}
	return "down"
}

// verdict is why one direction of a member is worse than a sibling.
type verdict struct {
	reason      string
	value, best float64 // the evidence of the member and the best sibling, in the unit of reason
	peer        bool
}

// decision is a member to replace.
type decision struct {
	id    zmux.MemberID
	group zmux.GroupID
	label string
	dir   int
	why   verdict
	since time.Time
	ref   zmux.QualityReference
}

type badState struct {
	since time.Time
	dir   int
	why   verdict
}

// qualityJudge keeps the state of the decisions of one session: how long
// each member has been worse, and the cooldown of each group. It reads no
// clock: every call is given the time.
type qualityJudge struct {
	bad  map[zmux.MemberID]badState
	cool map[zmux.GroupID]time.Time // when each group last had a pipe replaced
}

func newQualityJudge() *qualityJudge {
	return &qualityJudge{bad: map[zmux.MemberID]badState{}, cool: map[zmux.GroupID]time.Time{}}
}

// best is the best evidence of the usable siblings of m in direction d.
type best struct {
	loss, delivery     float64
	qdelay             time.Duration
	hasLoss, hasQDelay bool
	hasDelivery        bool
	usable             bool
}

func siblingsBest(all []memberObs, m memberObs, d int) best {
	var b best
	for _, s := range all {
		if s.id == m.id || s.group != m.group {
			continue
		}
		o := s.dirs[d]
		if !o.present || !o.usable {
			continue
		}
		b.usable = true
		if o.hasLoss && (!b.hasLoss || o.loss < b.loss) {
			b.loss, b.hasLoss = o.loss, true
		}
		if o.hasQDelay && (!b.hasQDelay || o.qdelay < b.qdelay) {
			b.qdelay, b.hasQDelay = o.qdelay, true
		}
		if o.hasDelivery && o.backlogged && o.delivery > b.delivery {
			b.delivery, b.hasDelivery = o.delivery, true
		}
	}
	return b
}

// judge says whether direction o is worse than b: enter by the wide margins,
// hold by the narrow ones (hysteresis). ok false: not worse.
func judge(o dirObs, b best, hold bool) (verdict, bool) {
	if !o.present || !b.usable {
		return verdict{}, false
	}
	if o.health == zmux.PipeHealthUnavailable {
		return verdict{reason: reasonUnavailable}, true
	}
	if !o.usable {
		return verdict{}, false
	}
	if o.hasLoss && b.hasLoss {
		enter := o.loss >= lossEnter && o.loss >= lossRatio*b.loss+lossMargin
		stay := o.loss >= lossExit && o.loss >= lossExitRatio*b.loss+lossExitM
		if enter || hold && stay {
			return verdict{reason: reasonLoss, value: o.loss, best: b.loss, peer: o.lossP}, true
		}
	}
	if o.hasQDelay && b.hasQDelay {
		enter := o.qdelay >= qdelayEnter && o.qdelay >= qdelayRatio*b.qdelay+qdelayM
		stay := o.qdelay >= qdelayExit && o.qdelay >= qdelayExitRatio*b.qdelay+qdelayExitM
		if enter || hold && stay {
			return verdict{reason: reasonQueueDelay, value: float64(o.qdelay.Milliseconds()), best: float64(b.qdelay.Milliseconds())}, true
		}
	}
	if o.hasDelivery && o.backlogged && b.hasDelivery {
		enter := o.delivery*rateEnter <= b.delivery
		stay := o.delivery*rateExit <= b.delivery
		if enter || hold && stay {
			return verdict{reason: reasonDelivery, value: o.delivery, best: b.delivery, peer: o.deliveryPeer}, true
		}
	}
	return verdict{}, false
}

// decide judges the members at now and returns those to replace: worse than
// a sibling for qualityPersist, at most the batch of their group and never
// all of it, outside the group's cooldown. A member that is not worse, or
// has no sibling to compare with, starts over.
func (j *qualityJudge) decide(now time.Time, all []memberObs) []decision {
	seen := map[zmux.MemberID]bool{}
	var due []decision
	for _, m := range all {
		seen[m.id] = true
		prev, held := j.bad[m.id]
		if m.age < qualityMinAge {
			delete(j.bad, m.id)
			continue
		}
		worse := false
		for d := range m.dirs {
			v, ok := judge(m.dirs[d], siblingsBest(all, m, d), held && prev.dir == d)
			if !ok {
				continue
			}
			worse = true
			if !held || prev.dir != d {
				prev = badState{since: now, dir: d, why: v}
			} else {
				prev.why = v
			}
			break
		}
		if !worse {
			delete(j.bad, m.id)
			continue
		}
		j.bad[m.id] = prev
		if now.Sub(prev.since) >= qualityPersist {
			due = append(due, decision{id: m.id, group: m.group, label: m.label, dir: prev.dir, why: prev.why, since: prev.since, ref: m.dirs[prev.dir].ref})
		}
	}
	for id := range j.bad {
		if !seen[id] {
			delete(j.bad, id)
		}
	}
	slices.SortStableFunc(due, func(a, b decision) int { return a.since.Compare(b.since) })
	var out []decision
	taken := map[zmux.GroupID]int{}
	for _, d := range due {
		if last, ok := j.cool[d.group]; ok && now.Sub(last) < qualityCooldown {
			continue
		}
		size, batch := 0, 1
		for _, m := range all {
			if m.group == d.group {
				size++
				batch = max(batch, m.batch)
			}
		}
		if taken[d.group] >= min(batch, size-1) {
			continue
		}
		taken[d.group]++
		out = append(out, d)
	}
	return out
}

// replaced starts the cooldown of the groups of ds at now.
func (j *qualityJudge) replaced(now time.Time, ds []decision) {
	for _, d := range ds {
		delete(j.bad, d.id)
		j.cool[d.group] = now
	}
}

// stale forgets the evidence of ds, which zmux no longer takes: they are
// judged again from fresh evidence.
func (j *qualityJudge) stale(ds []decision) {
	for _, d := range ds {
		delete(j.bad, d.id)
	}
}

// observe turns the members of v into the judge's evidence: one attachment in
// both directions per member, the receive direction only from peer reports.
func (k *pipeKeeper) observe(v zmux.CapacitySnapshot, t zmux.SessionTarget, now time.Time) []memberObs {
	batch := map[zmux.GroupID]int{}
	for _, g := range t.Groups {
		batch[g.ID] = max(g.MaxReplaceBatch, 1)
	}
	out := make([]memberObs, 0, len(v.Members))
	for _, m := range v.Members {
		c, ok := k.byID[m.Candidate]
		if !ok || m.Draining || !m.Complete || len(m.Paths) == 0 {
			continue
		}
		g := zmux.GroupID("g" + strconv.Itoa(c.Group))
		o := memberObs{id: m.ID, group: g, label: c.Key(), age: now.Sub(m.JoinedAt), batch: batch[g]}
		p := m.Paths[0]
		if p.Send != nil {
			o.dirs[dirUp] = dirOf(p.Send, false)
		}
		if p.Receive != nil {
			o.dirs[dirDown] = dirOf(p.Receive, true)
		}
		out = append(out, o)
	}
	return out
}

// dirOf is the evidence of q; receive keeps only the delivery and loss the
// peer reported, the receive side observing neither itself.
func dirOf(q *zmux.DirectionQuality, receive bool) dirObs {
	o := dirObs{ref: q.Reference, present: true, health: q.Health.State, usable: q.Health.State == zmux.PipeHealthUsable}
	if m := q.Delivery; m != nil && (!receive || m.Source == zmux.QualityPeer) {
		o.delivery, o.hasDelivery, o.deliveryPeer = m.Value, true, m.Source == zmux.QualityPeer
		load := q.Load
		if q.LoadMeasurement != nil {
			load = q.LoadMeasurement.Value
		}
		o.backlogged = load == zmux.LoadBacklogged
	}
	if l := q.PhysicalLoss; l != nil && (!receive || l.EvidenceSource == zmux.QualityPeer) {
		if r, ok := l.Rate(); ok {
			o.loss, o.hasLoss, o.lossP = r, true, l.EvidenceSource == zmux.QualityPeer
		}
	}
	if m := q.QueueDelay; m != nil {
		o.qdelay, o.hasQDelay = m.Value, true
	}
	return o
}

// replaceIntent is the ReplaceIntent that replaces the members of ds, issued
// at now (the controller's time). Each member's candidate is avoided for
// qualityAvoid, so the replacement does not land on the path that was bad,
// unless it is the only candidate of its group: then the replacement can
// only go there, and avoiding it would just postpone the replacement.
func (k *pipeKeeper) replaceIntent(id string, ds []decision, now time.Time) zmux.ReplaceIntent {
	intent := zmux.ReplaceIntent{ID: id}
	until := now.Add(max(qualityCooldown, qualityAvoid))
	for _, d := range ds {
		intent.Members = append(intent.Members, d.id)
		intent.Observations = append(intent.Observations, d.ref)
		if k.groupCandidates(d.group) > 1 {
			intent.Avoid = append(intent.Avoid, zmux.CandidateAvoidance{Candidate: zmux.CandidateID(d.label), Until: until})
		}
	}
	return intent
}

// groupCandidates counts the candidates the controller starts pipes on in g.
func (k *pipeKeeper) groupCandidates(g zmux.GroupID) int {
	n := 0
	for _, c := range k.byID {
		if zmux.GroupID("g"+strconv.Itoa(c.Group)) == g {
			n++
		}
	}
	return n
}

// watchQuality judges the pipes of a multi-pipe session every qualityTick
// until ctx ends, and replaces those that are clearly and lastingly worse
// than a sibling. t is the target installed last. One intent is in flight at
// a time: while a member of it is pending nothing new is decided, and zmux
// settles it (done or abandoned, ControllerSnapshot.Replacements) and stops
// counting it by itself.
func (k *pipeKeeper) watchQuality(ctx context.Context, sc *zmux.SessionControl, t zmux.SessionTarget) {
	j := newQualityJudge()
	tick := time.NewTicker(qualityTick)
	defer tick.Stop()
	open := map[zmux.MemberID]string{} // the members of the last intent not yet reported, by label
	seq := 0
	var blocked blockWatch
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		now := k.s.d.clock.Now()
		v, err := sc.Snapshot()
		if err != nil {
			return
		}
		blocked.see(now, v.Reason, v.Block)
		pending := false
		for _, r := range v.Replacements {
			if r.State == zmux.ReplacementPending {
				pending = true
				continue
			}
			if name, ok := open[r.Member]; ok {
				delete(open, r.Member)
				log.Debug("pipe replacement settled", "intent", r.Intent, "name", name, "state", r.State.String(), "reason", r.Reason)
			}
		}
		if pending {
			continue
		}
		ds := j.decide(now, k.observe(v.Capacity, t, now))
		if len(ds) == 0 {
			continue
		}
		seq++
		intent := k.replaceIntent("quality-"+strconv.Itoa(seq), ds, now)
		next := t
		next.Replace, next.Revision = []zmux.ReplaceIntent{intent}, t.Revision+1
		switch err := sc.SetTarget(next); {
		case err == nil:
			t = next
			clear(open)
			j.replaced(now, ds)
			for _, d := range ds {
				open[d.id] = d.label
				k.logReplace(d, now)
			}
		case errors.Is(err, zmux.ErrStaleDecision):
			j.stale(ds)
		case errors.Is(err, net.ErrClosed), errors.Is(err, zmux.ErrStaleBinding):
			return
		default:
			log.Debug("pipe replacement not submitted", "err", err)
		}
	}
}

func (k *pipeKeeper) logReplace(d decision, now time.Time) {
	src := "local"
	if d.why.peer {
		src = "peer"
	}
	fields := []any{"server", k.s.d.Server(), "carrier", k.byID[zmux.CandidateID(d.label)].Carrier, "name", d.label, "role", dirName(d.dir),
		"reason", d.why.reason, "source", src, "dur_ms", now.Sub(d.since).Milliseconds()}
	switch d.why.reason {
	case reasonLoss:
		fields = append(fields, "loss_pct", pct(d.why.value), "best_loss_pct", pct(d.why.best))
	case reasonQueueDelay:
		fields = append(fields, "qdelay_ms", int64(d.why.value), "best_qdelay_ms", int64(d.why.best))
	case reasonDelivery:
		fields = append(fields, "rate", int64(d.why.value), "best_rate", int64(d.why.best))
	}
	slogx.Emit(k.s.ctx, log, &logevent.PipeReplaced, fields...)
}

func pct(f float64) float64 { return float64(int64(f*1000+0.5)) / 10 }

// blockedLong is how long the controller stays blocked for the same reason
// before it is logged above debug: brief blocks, such as a pipe in flight or
// being confirmed, are part of its work.
const blockedLong = time.Minute

// blockWatch logs why the pipe controller cannot move the session towards
// its target (ControllerSnapshot.Reason), when that changes and once when a
// block lasts blockedLong.
type blockWatch struct {
	reason zmux.BlockReason
	since  time.Time
	told   bool
}

func (w *blockWatch) see(now time.Time, reason zmux.BlockReason, cause error) {
	if reason != w.reason {
		if reason == zmux.BlockNone {
			log.Debug("pipe controller unblocked", "was", w.reason.String(), "after", now.Sub(w.since))
		} else {
			log.Debug("pipe controller blocked", "reason", reason.String(), "err", cause)
		}
		w.reason, w.since, w.told = reason, now, false
		return
	}
	if reason != zmux.BlockNone && !w.told && now.Sub(w.since) >= blockedLong {
		w.told = true
		log.Info("pipe controller blocked for long", "reason", reason.String(), "for", now.Sub(w.since).Round(time.Second), "err", cause)
	}
}
