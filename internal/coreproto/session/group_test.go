package session

import (
	"slices"
	"strconv"
	"testing"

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

// linkKeeper is the keeper of a session of link started on its first
// attempt (boot), without a session.
func linkKeeper(t *testing.T, link string, boot func([][]connprofile.Candidate) connprofile.Candidate) (*pipeKeeper, [][]connprofile.Candidate) {
	t.Helper()
	groups := linkGroups(t, link)
	var cands []connprofile.Candidate
	for _, g := range groups {
		cands = append(cands, g...)
	}
	d := NewDialer(DialConfig{Candidates: cands, VKey: "k", Pipes: connprofile.PipesMulti})
	k, err := newKeeper(&clientSession{d: d}, boot(groups))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k.close)
	return k, groups
}

// checkTarget checks the group target: one group per address, Count pipes
// each whatever its kinds (an auto group is not counted per carrier), the
// attempts of its own candidates only, and the preferences of the address.
// It returns the target's groups by group number.
func checkTarget(t *testing.T, k *pipeKeeper, groups [][]connprofile.Candidate, pipes int) map[int]zmux.GroupTarget {
	t.Helper()
	k.mu.Lock()
	target := k.groupTarget()
	k.mu.Unlock()
	if len(target.Groups) != len(groups) {
		t.Fatalf("%d groups in the target for %d", len(target.Groups), len(groups))
	}
	out := map[int]zmux.GroupTarget{}
	n := 0
	for _, g := range groups {
		gt := target.Groups[slices.IndexFunc(target.Groups, func(x zmux.GroupTarget) bool { return x.ID == zmux.GroupID("g"+strconv.Itoa(g[0].Group)) })]
		out[g[0].Group] = gt
		q := gt.Quotas[0]
		n += q.Count
		if q.Count != g[0].Count || q.Directions != zmux.Both {
			t.Fatalf("group %d: %+v", g[0].Group, q)
		}
		for _, tc := range q.Candidates {
			c := k.byID[tc.ID]
			if c.Group != g[0].Group {
				t.Fatalf("group %d holds %s of group %d", g[0].Group, c.Key(), c.Group)
			}
		}
	}
	if n != pipes || connprofile.PipeCount(groups) != pipes {
		t.Fatalf("%d pipes, want %d", n, pipes)
	}
	return out
}

// carriersOf names the carriers (Raw) a group target may grow on.
func carriersOf(k *pipeKeeper, g zmux.GroupTarget) []string {
	var out []string
	for _, tc := range g.Quotas[0].Candidates {
		if raw := k.byID[tc.ID].Raw; !slices.Contains(out, raw) {
			out = append(out, raw)
		}
	}
	return out
}

// The jp link: an https address and three auto ones.
func TestTargetOfHTTPSWithAutoAlts(t *testing.T) {
	k, groups := linkKeeper(t, "npc://k@jp.example:443/pp?type=https&count=3&pipes=multi&alt=auto://127.0.0.1:5556/tun?count=2&alt=auto://h:5555/tun?count=2;dirs=up&alt=auto://h:5555/tun?count=2;dirs=down",
		func(g [][]connprofile.Candidate) connprofile.Candidate { return connprofile.Attempts(g[0])[0] })
	if len(groups) != 4 {
		t.Fatalf("%d groups", len(groups))
	}
	gs := checkTarget(t, k, groups, 9)
	if n := len(gs[groups[0][0].Group].Quotas[0].Candidates); n != len(connprofile.Attempts(groups[0])) {
		t.Fatalf("the https group has %d attempts", n)
	}
	for _, g := range groups[1:] {
		if got := carriersOf(k, gs[g[0].Group]); len(got) != 4 {
			t.Fatalf("auto group %d grows on %v", g[0].Group, got)
		}
	}
	up, down := gs[groups[2][0].Group].Quotas[0].Candidates[0], gs[groups[3][0].Group].Quotas[0].Candidates[0]
	if !up.Receive.Standby || up.Send.Standby || !down.Send.Standby || down.Receive.Standby {
		t.Fatal("dirs of the auto groups lost")
	}
}

// The 1.1 link: auto addresses only; quic won the race. The pre-CONFIG
// target holds the boot group only, one pipe.
func TestTargetOfAutoWithAutoAlts(t *testing.T) {
	k, groups := linkKeeper(t, "npc://k@h:5555/ws?type=auto&count=2&dirs=up&pipes=multi&alt=auto://h:5555/ws?count=2;dirs=down&alt=auto://h2:5556/ws?count=2",
		func(g [][]connprofile.Candidate) connprofile.Candidate { return g[0][1] })
	if len(groups) != 3 {
		t.Fatalf("%d groups", len(groups))
	}
	gs := checkTarget(t, k, groups, 6)
	one := k.onePipe(groups[0][1]).Groups[0].Quotas[0]
	if one.Count != 1 || len(one.Candidates) != len(connprofile.Attempts(groups[0])) {
		t.Fatalf("pre-CONFIG target %+v", one)
	}
	for _, g := range groups {
		if got := carriersOf(k, gs[g[0].Group]); len(got) != 4 {
			t.Fatalf("group %d grows on %v", g[0].Group, got)
		}
	}
}

// The mixed link: https, two tls groups with dirs, an auto group with a tier.
func TestTargetOfMixedGroups(t *testing.T) {
	k, groups := linkKeeper(t, "npc://k@jp.example:443/pp?type=https&pipes=multi&alt=tls://h:1?count=2;dirs=down&alt=tls://h:2?count=3;dirs=up&alt=auto://h:5555/tun?count=2;tier=1",
		func(g [][]connprofile.Candidate) connprofile.Candidate { return connprofile.Attempts(g[0])[0] })
	gs := checkTarget(t, k, groups, 8)
	down, up := gs[groups[1][0].Group].Quotas[0].Candidates[0], gs[groups[2][0].Group].Quotas[0].Candidates[0]
	if !down.Send.Standby || down.Receive.Standby || !up.Receive.Standby || up.Send.Standby {
		t.Fatal("dirs of the tls groups lost")
	}
	if tc := gs[groups[3][0].Group].Quotas[0].Candidates[0]; tc.Send.Tier != 1 || tc.Receive.Tier != 1 {
		t.Fatal("tier of the auto group lost")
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
	tls := connprofile.Candidate{Raw: "tls://" + qaddr + "?count=2", Carrier: "tls"}
	if sc := d.cache.Score(cacheKey(tls, "n"), zmux.CarrierRaw, ""); sc.CoolingUntil.IsZero() || sc.SuccessWeight != 0 {
		t.Fatalf("tls record %+v", sc)
	}
}
