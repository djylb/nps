package session

import (
	"reflect"
	"testing"
	"time"

	"github.com/djylb/nps/lib/connprofile"
	"github.com/zmuxio/zmux-go"
)

var qualityT0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// good is the evidence of a sound direction.
func good() dirObs {
	return dirObs{present: true, usable: true, health: zmux.PipeHealthUsable, hasLoss: true, loss: 0.001,
		hasQDelay: true, qdelay: 10 * time.Millisecond, hasDelivery: true, backlogged: true, delivery: 10e6}
}

func member(id zmux.MemberID, group string, up, down dirObs) memberObs {
	return memberObs{id: id, group: zmux.GroupID(group), label: "c" + string(rune('0'+id)), age: time.Hour, batch: 1, dirs: [2]dirObs{up, down}}
}

func lossy(f float64) dirObs { o := good(); o.loss = f; return o }

// run feeds the judge the same members every qualityTick from t0 for d and
// returns the decisions and when they came.
func run(j *qualityJudge, t0 time.Time, d time.Duration, ms func(time.Time) []memberObs) (out []decision, at []time.Time) {
	for now := t0; !now.After(t0.Add(d)); now = now.Add(qualityTick) {
		ds := j.decide(now, ms(now))
		if len(ds) > 0 {
			j.replaced(now, ds)
			out = append(out, ds...)
			for range ds {
				at = append(at, now)
			}
		}
	}
	return out, at
}

func TestQualityReplacesAfterPersist(t *testing.T) {
	j := newQualityJudge()
	ms := []memberObs{member(1, "g1", good(), good()), member(2, "g1", lossy(0.2), good())}
	out, at := run(j, qualityT0, qualityPersist, func(time.Time) []memberObs { return ms })
	if len(out) != 1 || out[0].id != 2 || out[0].why.reason != reasonLoss || out[0].dir != dirUp {
		t.Fatalf("decisions %+v", out)
	}
	if got := at[0].Sub(qualityT0); got != qualityPersist {
		t.Fatalf("replaced after %v, want %v", got, qualityPersist)
	}
}

func TestQualityBelowThresholdKeeps(t *testing.T) {
	j := newQualityJudge()
	// 4% loss is under lossEnter; 250 ms under qdelayEnter; half the rate
	// is not a third.
	slow := good()
	slow.qdelay, slow.delivery = 250*time.Millisecond, 5e6
	ms := []memberObs{member(1, "g1", good(), good()), member(2, "g1", lossy(0.04), good()), member(3, "g1", slow, good())}
	if out, _ := run(j, qualityT0, time.Hour, func(time.Time) []memberObs { return ms }); len(out) != 0 {
		t.Fatalf("decisions %+v", out)
	}
}

func TestQualityRelativeMargin(t *testing.T) {
	// every pipe loses about the same: the network is lossy, not the pipe
	j := newQualityJudge()
	ms := []memberObs{member(1, "g1", lossy(0.08), good()), member(2, "g1", lossy(0.10), good())}
	if out, _ := run(j, qualityT0, time.Hour, func(time.Time) []memberObs { return ms }); len(out) != 0 {
		t.Fatalf("decisions %+v", out)
	}
}

func TestQualityPersistenceResets(t *testing.T) {
	// worse for less than qualityPersist at a time, clean in between
	j := newQualityJudge()
	ms := func(now time.Time) []memberObs {
		b := lossy(0.2)
		if now.Sub(qualityT0)%(qualityPersist) >= qualityPersist-2*qualityTick {
			b = good()
		}
		return []memberObs{member(1, "g1", good(), good()), member(2, "g1", b, good())}
	}
	if out, _ := run(j, qualityT0, time.Hour, ms); len(out) != 0 {
		t.Fatalf("decisions %+v", out)
	}
}

func TestQualityHysteresis(t *testing.T) {
	// entered at 20%, then 4%: under lossEnter but over lossExit, it stays
	// worse and is replaced; at 2% it would have started over.
	for _, c := range []struct {
		after float64
		want  int
	}{{0.04, 1}, {0.02, 0}} {
		j := newQualityJudge()
		ms := func(now time.Time) []memberObs {
			b := lossy(0.2)
			if now.After(qualityT0) {
				b = lossy(c.after)
			}
			return []memberObs{member(1, "g1", good(), good()), member(2, "g1", b, good())}
		}
		if out, _ := run(j, qualityT0, qualityPersist, ms); len(out) != c.want {
			t.Fatalf("after %v: decisions %+v, want %d", c.after, out, c.want)
		}
	}
}

func TestQualityCooldownIsFixed(t *testing.T) {
	// b stays bad for good (a replacement on the same bad path): the group
	// pauses qualityCooldown after each replacement, never longer.
	j := newQualityJudge()
	ms := []memberObs{member(1, "g1", good(), good()), member(2, "g1", lossy(0.2), good())}
	_, at := run(j, qualityT0, 20*time.Minute, func(time.Time) []memberObs { return ms })
	if len(at) < 4 {
		t.Fatalf("replaced at %v", at)
	}
	for i := 1; i < len(at); i++ {
		if gap := at[i].Sub(at[i-1]); gap != qualityCooldown {
			t.Fatalf("replacement %d after %v, want %v", i, gap, qualityCooldown)
		}
	}
}

func TestQualityReplaceAvoidsCandidate(t *testing.T) {
	// group 1 has two candidates, group 2 only one
	k := &pipeKeeper{byID: map[zmux.CandidateID]connprofile.Candidate{
		"a": {Raw: "a", Group: 1}, "b": {Raw: "b", Group: 1}, "c": {Raw: "c", Group: 2},
	}}
	ds := []decision{
		{id: 2, group: "g1", label: "b", ref: zmux.QualityReference{}},
		{id: 3, group: "g2", label: "c"},
	}
	intent := k.replaceIntent("quality-1", ds, qualityT0)
	if intent.ID != "quality-1" || len(intent.Members) != 2 || intent.Members[0] != 2 || intent.Members[1] != 3 {
		t.Fatalf("intent %+v", intent)
	}
	want := []zmux.CandidateAvoidance{{Candidate: "b", Until: qualityT0.Add(max(qualityCooldown, qualityAvoid))}}
	if !reflect.DeepEqual(intent.Avoid, want) {
		t.Fatalf("avoid %+v, want %+v (the only candidate of a group is not avoided)", intent.Avoid, want)
	}
}

func TestQualityNoBetterCandidate(t *testing.T) {
	j := newQualityJudge()
	unusable := good()
	unusable.usable, unusable.health = false, zmux.PipeHealthUnknown
	cases := map[string][]memberObs{
		"alone":            {member(2, "g1", lossy(0.3), good())},
		"other group":      {member(1, "g2", good(), good()), member(2, "g1", lossy(0.3), good())},
		"sibling unusable": {member(1, "g1", unusable, unusable), member(2, "g1", lossy(0.3), good())},
	}
	for name, ms := range cases {
		if out, _ := run(j, qualityT0, time.Hour, func(time.Time) []memberObs { return ms }); len(out) != 0 {
			t.Fatalf("%s: decisions %+v", name, out)
		}
	}
}

func TestQualityYoungPipeNotJudged(t *testing.T) {
	j := newQualityJudge()
	b := member(2, "g1", lossy(0.3), good())
	b.age = qualityMinAge - time.Second
	ms := []memberObs{member(1, "g1", good(), good()), b}
	if out, _ := run(j, qualityT0, time.Hour, func(time.Time) []memberObs { return ms }); len(out) != 0 {
		t.Fatalf("decisions %+v", out)
	}
}

func TestQualityBatchAndKeepsOne(t *testing.T) {
	j := newQualityJudge()
	ms := []memberObs{member(1, "g1", good(), good()), member(2, "g1", lossy(0.3), good()), member(3, "g1", lossy(0.3), good())}
	if ds := decideAt(j, ms, qualityPersist); len(ds) != 1 {
		t.Fatalf("batch 1: %+v", ds)
	}
	j = newQualityJudge()
	for i := range ms {
		ms[i].batch = 4
	}
	if ds := decideAt(j, ms, qualityPersist); len(ds) != 2 {
		t.Fatalf("batch 4: %+v", ds)
	}
	// of two pipes, one is always kept, whatever the batch
	j = newQualityJudge()
	two := []memberObs{member(2, "g1", lossy(0.3), good()), member(1, "g1", good(), good())}
	two[0].batch, two[1].batch = 4, 4
	if ds := decideAt(j, two, qualityPersist); len(ds) != 1 || ds[0].id != 2 {
		t.Fatalf("two: %+v", ds)
	}
}

// decideAt judges ms from qualityT0 every tick and returns the decisions at
// qualityT0+d.
func decideAt(j *qualityJudge, ms []memberObs, d time.Duration) []decision {
	var ds []decision
	for now := qualityT0; !now.After(qualityT0.Add(d)); now = now.Add(qualityTick) {
		ds = j.decide(now, ms)
	}
	return ds
}

func TestQualityStaleStartsOver(t *testing.T) {
	j := newQualityJudge()
	ms := []memberObs{member(1, "g1", good(), good()), member(2, "g1", lossy(0.3), good())}
	ds := decideAt(j, ms, qualityPersist)
	if len(ds) != 1 {
		t.Fatalf("decisions %+v", ds)
	}
	j.stale(ds)
	// fresh evidence is needed again for qualityPersist, and no cooldown
	now := qualityT0.Add(qualityPersist + qualityTick)
	if again := j.decide(now, ms); len(again) != 0 {
		t.Fatalf("right after stale: %+v", again)
	}
	if again := j.decide(now.Add(qualityPersist), ms); len(again) != 1 {
		t.Fatalf("after fresh persist: %+v", again)
	}
}

func TestQualityDownOnlyFromPeer(t *testing.T) {
	// An old server reports nothing: the receive side has health and queue
	// delay only, and a bad download is not judged on local guesses.
	lossyDown := &zmux.DirectionQuality{Health: zmux.DirectionHealth{State: zmux.PipeHealthUsable},
		Delivery: &zmux.QualityMeasurement[float64]{Value: 1e3, Source: zmux.QualityLocal}, PhysicalLoss: &zmux.CarrierLoss{Sent: 100, Lost: 40, EvidenceSource: zmux.QualityLocal}}
	o := dirOf(lossyDown, true)
	if o.hasDelivery || o.hasLoss {
		t.Fatalf("local receive evidence kept: %+v", o)
	}
	peer := &zmux.DirectionQuality{Health: zmux.DirectionHealth{State: zmux.PipeHealthUsable},
		Delivery:        &zmux.QualityMeasurement[float64]{Value: 1e3, Source: zmux.QualityPeer},
		LoadMeasurement: &zmux.QualityMeasurement[zmux.LoadEvidence]{Value: zmux.LoadBacklogged, Source: zmux.QualityPeer},
		PhysicalLoss:    &zmux.CarrierLoss{Sent: 100, Lost: 40, EvidenceSource: zmux.QualityPeer}}
	o = dirOf(peer, true)
	if !o.hasDelivery || !o.deliveryPeer || !o.backlogged || !o.hasLoss || !o.lossP || o.loss != 0.4 {
		t.Fatalf("peer receive evidence: %+v", o)
	}
	// the upload of an old peer's session is still judged
	j := newQualityJudge()
	old := dirObs{present: true, usable: true, health: zmux.PipeHealthUsable}
	ms := []memberObs{member(1, "g1", good(), old), member(2, "g1", lossy(0.3), old)}
	if ds := decideAt(j, ms, qualityPersist); len(ds) != 1 || ds[0].dir != dirUp {
		t.Fatalf("old peer: %+v", ds)
	}
	// and a download reported bad by the peer is replaced
	j = newQualityJudge()
	ms = []memberObs{member(1, "g1", good(), good()), member(2, "g1", good(), lossy(0.3))}
	ms[1].dirs[dirDown].lossP = true
	if ds := decideAt(j, ms, qualityPersist); len(ds) != 1 || ds[0].dir != dirDown || !ds[0].why.peer {
		t.Fatalf("peer down: %+v", ds)
	}
}

func TestQualityDeliveryNeedsBacklog(t *testing.T) {
	j := newQualityJudge()
	idle := good()
	idle.delivery, idle.backlogged = 1e3, false // application limited: says nothing
	ms := []memberObs{member(1, "g1", good(), good()), member(2, "g1", idle, good())}
	if ds := decideAt(j, ms, qualityPersist); len(ds) != 0 {
		t.Fatalf("app limited: %+v", ds)
	}
	slow := good()
	slow.delivery = 1e6
	ms[1].dirs[dirUp] = slow
	if ds := decideAt(newQualityJudge(), ms, qualityPersist); len(ds) != 1 || ds[0].why.reason != reasonDelivery {
		t.Fatalf("backlogged: %+v", ds)
	}
}

func TestQualityUnavailable(t *testing.T) {
	bad := good()
	bad.usable, bad.health = false, zmux.PipeHealthUnavailable
	ms := []memberObs{member(1, "g1", good(), good()), member(2, "g1", bad, good())}
	if ds := decideAt(newQualityJudge(), ms, qualityPersist); len(ds) != 1 || ds[0].why.reason != reasonUnavailable {
		t.Fatalf("decisions %+v", ds)
	}
}

// The avoidance must outlast the cooldown (see qualityAvoid): a compile-time
// check, which fails to build when the constants are reordered.
const _ = uint(qualityAvoid - qualityCooldown - 1)

// A block is logged when its reason changes and once when it lasts
// blockedLong; a new reason starts the wait again.
func TestBlockWatch(t *testing.T) {
	var w blockWatch
	t0 := time.Unix(0, 0)
	w.see(t0, zmux.BlockCooling, nil)
	if w.reason != zmux.BlockCooling || !w.since.Equal(t0) || w.told {
		t.Fatalf("after a block: %+v", w)
	}
	w.see(t0.Add(blockedLong-time.Second), zmux.BlockCooling, nil)
	if w.told {
		t.Fatal("told before blockedLong")
	}
	w.see(t0.Add(blockedLong), zmux.BlockCooling, nil)
	if !w.told {
		t.Fatal("not told at blockedLong")
	}
	t1 := t0.Add(2 * blockedLong)
	w.see(t1, zmux.BlockQueueFull, nil)
	if w.reason != zmux.BlockQueueFull || !w.since.Equal(t1) || w.told {
		t.Fatalf("after a new reason: %+v", w)
	}
	w.see(t1.Add(time.Second), zmux.BlockNone, nil)
	if w.reason != zmux.BlockNone {
		t.Fatalf("after unblocking: %+v", w)
	}
}
