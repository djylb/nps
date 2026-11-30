package file

import (
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/djylb/nps/lib/model"
)

func routeDb(t *testing.T) (*DbUtils, *model.Client) {
	t.Helper()
	db := newTestDb(t)
	db.JsonDb.HostFilePath = filepath.Join(t.TempDir(), "hosts.json")
	c := &model.Client{Id: 1, Cnf: new(model.Config), Flow: new(model.Flow)}
	db.JsonDb.Clients.Store(c.Id, c)
	return db, c
}

func addRoute(t *testing.T, db *DbUtils, c *model.Client, id int, host, loc, scheme string, edit ...func(*model.Host)) error {
	t.Helper()
	h := &model.Host{Id: id, Host: host, Location: loc, Scheme: scheme, Client: c, Flow: new(model.Flow), Target: new(model.Target)}
	for _, e := range edit {
		e(h)
	}
	return db.NewHost(h)
}

// oldGetInfoByHost is the selection of 0.35 before host-first routing and
// location kinds, kept to compare with: the longest location wins, then the
// longer host pattern, then the exact name; other ties go to the order of
// hosts.
func oldGetInfoByHost(hosts []*model.Host, host, scheme, requestPath string) *model.Host {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	var best *model.Host
	var bestDomain, bestLoc int
	for _, v := range hosts {
		if v.IsClose || (v.Scheme != "all" && v.Scheme != scheme) {
			continue
		}
		dl := len(strings.TrimPrefix(v.Host, "*"))
		if len(host) < dl {
			continue
		}
		name := strings.ToLower(v.Host)
		equaled := name == host
		if !equaled && (!strings.HasPrefix(name, "*") || !strings.HasSuffix(host, name[1:])) {
			continue
		}
		loc := v.Location
		if loc == "" {
			loc = "/"
		}
		if !strings.HasPrefix(requestPath, loc) {
			continue
		}
		ll := len(loc)
		switch {
		case best == nil, ll > bestLoc, ll == bestLoc && (dl > bestDomain || equaled):
			best, bestDomain, bestLoc = v, dl, ll
		}
	}
	return best
}

// TestPurePrefixDifferential: after the migration every stored wildcard
// entry is a subtree entry, and for pure-prefix configurations the new
// selection picks what the old one did, except where the old one depended
// on traversal order.
func TestPurePrefixDifferential(t *testing.T) {
	patterns := []string{"a.com", "x.a.com", "y.x.a.com", "*.a.com", "*.x.a.com", "*.com", "*"}
	locs := []string{"", "/", "/a", "/a/", "/ab", "/b", "/a/b"}
	schemes := []string{"all", "http", "https"}
	hostsReq := []string{"a.com", "x.a.com", "y.x.a.com", "z.y.x.a.com", "q.a.com", "b.com", "other.org", "X.A.COM."}
	paths := []string{"/", "/a", "/a/", "/ab", "/abc", "/a/b", "/a/bc", "/b", "/c"}
	rng := rand.New(rand.NewPCG(7, 35))
	compared, ties := 0, 0
	for round := 0; round < 60; round++ {
		db, c := routeDb(t)
		var hosts []*model.Host
		for id := 1; id <= 2+rng.IntN(10); id++ {
			p := patterns[rng.IntN(len(patterns))]
			h := &model.Host{Id: id, Host: p, Location: locs[rng.IntN(len(locs))], Scheme: schemes[rng.IntN(len(schemes))],
				Client: c, Flow: new(model.Flow), Target: new(model.Target), Subtree: strings.HasPrefix(p, "*"), IsClose: rng.IntN(8) == 0}
			if db.NewHost(h) == nil {
				hosts = append(hosts, h)
			} else if rng.IntN(2) == 0 {
				// a duplicate stored before the check existed
				h.Location = model.CompileHostRoute(h.Location, "").Loc.String()
				db.JsonDb.Hosts.Store(h.Id, h)
				db.JsonDb.hostIndex.Add(h.Host, h.Id)
				hosts = append(hosts, h)
			}
		}
		rev := slices.Clone(hosts)
		slices.Reverse(rev)
		for _, rh := range hostsReq {
			for _, sc := range []string{"http", "https"} {
				for _, p := range paths {
					old, oldRev := oldGetInfoByHost(hosts, rh, sc, p), oldGetInfoByHost(rev, rh, sc, p)
					r := &http.Request{URL: mustURL(sc, p)}
					m, err := db.MatchRequest(rh, r)
					var got *model.Host
					if err == nil {
						got = m.Host
					}
					if old != oldRev {
						// the old choice depended on map order; the new one is one of them
						ties++
						if got == nil || got != old && got != oldRev {
							t.Fatalf("round %d %s %s%s: tie %d/%d, new %v", round, sc, rh, p, hostID(old), hostID(oldRev), hostID(got))
						}
						continue
					}
					if got != old {
						t.Fatalf("round %d %s %s%s: old %v, new %v %v", round, sc, rh, p, hostID(old), hostID(got), err)
					}
					compared++
				}
			}
		}
	}
	if compared == 0 || ties == 0 {
		t.Fatalf("compared %d, ties %d: the generator covers too little", compared, ties)
	}
}

func hostID(h *model.Host) int {
	if h == nil {
		return 0
	}
	return h.Id
}

func mustURL(scheme, p string) *url.URL { return &url.URL{Scheme: scheme, Path: p} }

func TestIsHostExist(t *testing.T) {
	db, c := routeDb(t)
	if err := addRoute(t, db, c, 1, "A.com.", "/a", "http"); err != nil {
		t.Fatal(err)
	}
	if err := addRoute(t, db, c, 2, "a.com", "~* x", "https"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		host, loc, scheme string
		dup               bool
	}{
		{"a.com", "/a", "all", true},     // all overlaps http, either way round
		{"a.com", "^~ /a", "http", true}, // one prefix key
		{"a.com", "/a", "https", false},
		{"a.com", "= /a", "http", false},
		{"a.com", "~ (?i)x", "all", true},
		{"a.com", "~ x", "https", false},
		{"b.com", "/a", "http", false},
	} {
		h := &model.Host{Id: 9, Host: tc.host, Location: tc.loc, Scheme: tc.scheme}
		if got := db.IsHostExist(h); got != tc.dup {
			t.Errorf("%+v: got %v", tc, got)
		}
	}
	if err := addRoute(t, db, c, 3, "a.com", "/x", "all", func(h *model.Host) { h.Priority = 1 }); err == nil {
		t.Error("priority on a prefix accepted")
	}
	if err := addRoute(t, db, c, 3, "a.com", "/x", "all", func(h *model.Host) { h.Subtree = true }); err == nil {
		t.Error("subtree on an exact name accepted")
	}
	if err := addRoute(t, db, c, 3, "a.com", "  =/x ", "all"); err != nil {
		t.Fatal(err)
	}
	if h, _ := db.GetHostById(3); h.Location != "= /x" {
		t.Errorf("stored %q", h.Location)
	}
}

func TestSubtreeMigration(t *testing.T) {
	db, c := routeDb(t)
	content := `[{"Id":1,"Host":"*.a.com","Location":"/s","Client":{"Id":1}},` +
		`{"Id":2,"Host":"*.b.com","Location":"/","Subtree":false,"Client":{"Id":1}},` +
		`{"Id":3,"Host":"x.a.com","Location":"/","Client":{"Id":1}},` +
		`{"Id":4,"Host":"*","Location":"~ (","Client":{"Id":1}}]`
	if err := os.WriteFile(db.JsonDb.HostFilePath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = c
	if err := db.JsonDb.LoadHostFromJsonFile(); err != nil {
		t.Fatal(err)
	}
	want := map[int]bool{1: true, 2: false, 3: false, 4: true}
	for id, sub := range want {
		h, err := db.GetHostById(id)
		if err != nil {
			t.Errorf("host %d: %v", id, err)
			continue
		}
		if h.Subtree != sub {
			t.Errorf("host %d: subtree %v, want %v", id, h.Subtree, sub)
		}
	}
	// the inherited /s still reaches x.a.com; the invalid entry never matches
	if m, err := db.MatchRequest("x.a.com", &http.Request{URL: mustURL("http", "/s/1")}); err != nil {
		t.Errorf("inherited: %v", err)
	} else if m.Host.Id != 1 {
		t.Errorf("inherited: %v", hostID(m.Host))
	}
	if _, err := db.MatchRequest("q.org", &http.Request{URL: mustURL("http", "/(")}); err == nil {
		t.Error("invalid entry matched")
	}
	if err := db.JsonDb.StoreHostToJsonFile(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(db.JsonDb.HostFilePath)
	if strings.Count(string(b), `"Subtree":`) != 4 {
		t.Errorf("subtree not written back: %s", b)
	}
}

func TestMatchNormalizedPath(t *testing.T) {
	db, c := routeDb(t)
	_ = addRoute(t, db, c, 1, "a.com", "/", "all")
	_ = addRoute(t, db, c, 2, "a.com", "/admin", "all")
	for _, p := range []string{"/admin", "//admin", "/x/../admin", "/./admin/"} {
		if m, err := db.MatchRequest("a.com", &http.Request{URL: mustURL("http", p)}); err != nil {
			t.Errorf("%s: %v", p, err)
		} else if m.Host.Id != 2 {
			t.Errorf("%s: %d", p, hostID(m.Host))
		}
	}
}

func TestMoveRegex(t *testing.T) {
	db, c := routeDb(t)
	_ = addRoute(t, db, c, 1, "a.com", "~ ^/a", "all")
	_ = addRoute(t, db, c, 2, "a.com", "~ ^/a/b", "all")
	_ = addRoute(t, db, c, 3, "a.com", "/", "all")
	if m, _ := db.MatchRequest("a.com", &http.Request{URL: mustURL("http", "/a/b")}); m.Host.Id != 1 {
		t.Fatalf("before: %d", m.Host.Id)
	}
	if err := db.MoveRegex(2, true); err != nil {
		t.Fatal(err)
	}
	if m, _ := db.MatchRequest("a.com", &http.Request{URL: mustURL("http", "/a/b")}); m.Host.Id != 2 {
		t.Fatalf("after: %d", m.Host.Id)
	}
	if err := db.MoveRegex(3, true); err == nil {
		t.Error("moved a prefix")
	}
	v := db.RouteViews([]*model.Host{mustHost(db, 1), mustHost(db, 2), mustHost(db, 3)})
	if v[2].RegexRank != 1 || v[1].RegexRank != 2 || v[3].Kind != "prefix" || v[3].Rank != 3 {
		t.Errorf("views %+v", v)
	}
}

func mustHost(db *DbUtils, id int) *model.Host {
	h, _ := db.GetHostById(id)
	return h
}

func TestCertRankNonPrefix(t *testing.T) {
	db, c := routeDb(t)
	_ = addRoute(t, db, c, 1, "a.com", "= /x", "all")
	_ = addRoute(t, db, c, 2, "a.com", "~ ^/y", "all")
	_ = addRoute(t, db, c, 3, "a.com", "/", "all")
	if h, err := db.FindCertByHost("a.com"); err != nil || h.Id != 3 {
		t.Errorf("cert host %v %v", hostID(h), err)
	}
}

// TestPreviewHost: a draft is evaluated against the stored entries in place
// of the entry of its id, by the selection the proxy runs.
func TestPreviewHost(t *testing.T) {
	db, c := routeDb(t)
	sub := func(h *model.Host) { h.Subtree = true }
	for _, r := range []struct {
		host, loc string
		edit      []func(*model.Host)
		id        int
	}{
		{"x.a.com", "/", nil, 1},
		{"x.a.com", "~ ^/api", nil, 2},
		{"*.a.com", "/static/", []func(*model.Host){sub}, 3},
		{"y.a.com", "/", nil, 4},
		{"y.a.com", "/static/", nil, 5},
	} {
		if err := addRoute(t, db, c, r.id, r.host, r.loc, "all", r.edit...); err != nil {
			t.Fatal(err)
		}
	}
	draft := &model.Host{Host: "x.a.com", Location: "~ ^/api/v2", PathTemplate: "/v2", Scheme: "all"}
	if err := model.NormalizeHostRoute(draft); err != nil {
		t.Fatal(err)
	}
	p := db.PreviewHost(draft, []string{"/api/v2/x", "/static/a", "/z"})
	if draft.Id != 6 || p.Draft == nil || p.Duplicate {
		t.Fatalf("draft %d %+v dup %v", draft.Id, p.Draft, p.Duplicate)
	}
	// own regexps, then the inherited prefix (rank 1), then "/"
	if p.Place != 2 || len(p.Site.Table) != 4 {
		t.Errorf("place %d of %d", p.Place, len(p.Site.Table))
	}
	want := []int{2, 3, 1} // #2 ^/api is tried first: same priority, smaller id
	for i, s := range p.Samples {
		if got := s.Sel.Winner; got == nil || got.Id != want[i] {
			t.Errorf("%s: got %+v, want %d", s.Path, got, want[i])
		}
	}
	if !p.Samples[0].Matches || p.Samples[1].Matches {
		t.Errorf("matches %+v", p.Samples)
	}
	if len(p.Warnings) != 1 || p.Warnings[0].Other != 2 || p.Moves[2] != 1 {
		t.Errorf("warnings %+v moves %v", p.Warnings, p.Moves)
	}

	// the same key as a stored entry is a duplicate
	dup := &model.Host{Host: "X.a.com", Location: "/", Scheme: "http"}
	_ = model.NormalizeHostRoute(dup)
	if p := db.PreviewHost(dup, nil); !p.Duplicate || len(p.Samples) == 0 || p.Samples[0].Path != "/" {
		t.Errorf("duplicate %+v", p)
	}

	// editing #3: the draft replaces it; its reach is shown
	edit := &model.Host{Id: 3, Host: "*.a.com", Location: "/static/", Subtree: true, SubtreeExclude: []string{"x.a.com"}, Scheme: "all"}
	_ = model.NormalizeHostRoute(edit)
	p = db.PreviewHost(edit, nil)
	if !slices.Equal(p.Hosts, nil) || !slices.Equal(p.Overridden, []string{"y.a.com"}) || !slices.Equal(p.Excluded, []string{"x.a.com"}) {
		t.Errorf("inheritance %+v", p.Inheritance)
	}
	if v := db.RouteViews([]*model.Host{mustHost(db, 3)})[3]; v.InheritedBy != 1 || !slices.Equal(v.Hosts, []string{"x.a.com"}) || !slices.Equal(v.Overridden, []string{"y.a.com"}) {
		t.Errorf("stored inheritance %+v", v)
	}
}

func TestExcludeFromSubtree(t *testing.T) {
	db, c := routeDb(t)
	if err := addRoute(t, db, c, 1, "*.a.com", "/s/", "all", func(h *model.Host) { h.Subtree = true }); err != nil {
		t.Fatal(err)
	}
	if err := addRoute(t, db, c, 2, "x.a.com", "/", "all"); err != nil {
		t.Fatal(err)
	}
	if err := addRoute(t, db, c, 3, "*.b.com", "/", "all"); err != nil {
		t.Fatal(err)
	}
	served := func() int { return hostID(db.MatchHost("x.a.com", "http", "/s/a", false).Winner.Host) }
	if served() != 1 {
		t.Fatal("not inherited")
	}
	if err := db.ExcludeFromSubtree(1, "X.A.com", true); err != nil {
		t.Fatal(err)
	}
	if served() != 2 || !slices.Equal(mustHost(db, 1).SubtreeExclude, []string{"x.a.com"}) {
		t.Fatalf("not excluded: %q", mustHost(db, 1).SubtreeExclude)
	}
	if err := db.ExcludeFromSubtree(1, "x.a.com", true); err != nil || len(mustHost(db, 1).SubtreeExclude) != 1 {
		t.Fatalf("twice: %v %q", err, mustHost(db, 1).SubtreeExclude)
	}
	sel, _ := db.SiteTable("x.a.com")
	if len(sel.Excluded) != 1 || sel.Excluded[0].Id != 1 {
		t.Errorf("site table excluded %+v", sel.Excluded)
	}
	if err := db.ExcludeFromSubtree(1, "x.a.com", false); err != nil || served() != 1 || mustHost(db, 1).SubtreeExclude != nil {
		t.Fatalf("not re-included: %v", err)
	}
	if db.ExcludeFromSubtree(1, "q.b.com", true) == nil || db.ExcludeFromSubtree(3, "q.b.com", true) == nil {
		t.Error("outside the pattern, or no subtree entry, accepted")
	}
	// stored and loaded again
	b, err := os.ReadFile(db.JsonDb.HostFilePath)
	if err != nil || strings.Contains(string(b), "SubtreeExclude") {
		t.Errorf("stored %s %v", b, err)
	}
}
