package model

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestParseLocation(t *testing.T) {
	for _, tc := range []struct {
		in, canon string
		err       string
		kind      LocationKind
	}{
		{"", "/", "", LocationPrefix},
		{"  /api/ ", "/api/", "", LocationPrefix},
		{"=/x", "= /x", "", LocationExact},
		{"=   /x", "= /x", "", LocationExact},
		{"^~/static/", "^~ /static/", "", LocationPrefixNoRegex},
		{"~^/api/(.*)$", "~ ^/api/(.*)$", "", LocationRegex},
		{"~*  \\.PNG$", "~* \\.PNG$", "", LocationRegex},
		{"api", "", "must start with /", 0},
		{"=", "", "must start with /", 0},
		{"~", "", "missing", 0},
		{"~ (a", "", "invalid regular expression", 0},
		{"~ (a)\\1", "", "invalid regular expression", 0},
		{"~ (?=a)", "", "invalid regular expression", 0},
		{"~ " + strings.Repeat("(a)", 10), "", "at most 9 capture groups", 0},
		{"~ " + strings.Repeat("a", MaxLocationRegexLen+1), "", "longer than", 0},
	} {
		l, err := ParseLocation(tc.in)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%q: err %v, want %q", tc.in, err, tc.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if l.String() != tc.canon || l.Kind != tc.kind {
			t.Errorf("%q: got %q %v, want %q %v", tc.in, l.String(), l.Kind, tc.canon, tc.kind)
		}
	}
}

func TestRouteKey(t *testing.T) {
	same := [][2][2]string{
		{{"A.com.", "/a"}, {"a.com", "^~ /a"}},
		{{"a.com", "~* x"}, {"a.com", "~ (?i)x"}},
		{{"a.com", ""}, {"a.com", "/"}},
		{{"a.com", "=/x"}, {"a.com", "= /x"}},
	}
	for _, p := range same {
		a, _ := RouteKey(p[0][0], p[0][1])
		b, _ := RouteKey(p[1][0], p[1][1])
		if a != b {
			t.Errorf("%v: %q != %q", p, a, b)
		}
	}
	differ := [][2][2]string{
		{{"a.com", "/x"}, {"a.com", "= /x"}},
		{{"a.com", "~ x"}, {"a.com", "~* x"}},
		{{"a.com", "/x"}, {"b.com", "/x"}},
	}
	for _, p := range differ {
		a, _ := RouteKey(p[0][0], p[0][1])
		b, _ := RouteKey(p[1][0], p[1][1])
		if a == b {
			t.Errorf("%v: same key %q", p, a)
		}
	}
	if !SchemesOverlap("all", "http") || !SchemesOverlap("http", "all") || SchemesOverlap("http", "https") {
		t.Error("scheme overlap is not symmetric")
	}
}

func TestNormalizeRequestPath(t *testing.T) {
	for in, want := range map[string]string{
		"": "/", "/": "/", "//admin": "/admin", "/x/../admin": "/admin", "/a/./b/": "/a/b/",
		"/../../x": "/x", "/a//b//": "/a/b/", "*": "*",
	} {
		if got := NormalizeRequestPath(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestRewrite(t *testing.T) {
	for _, tc := range []struct{ loc, rw, path, want string }{
		{"/api/", "/v2${suffix}", "/api/x", "/v2/x"},
		{"/api/", "/v2/${suffix}", "/api/x", "/v2/x"},
		{"/api", "/v2/${suffix}", "/api/x", "/v2/x"},
		{"/api", "/v2${suffix}", "/apix", "/v2x"},
		{"/api/", "/v2${suffix}", "/api/", "/v2"},
		{"/api/", "${suffix}", "/api/x/y", "/x/y"},
		{"/api/", "${suffix}", "/api/", "/"},
		{"/api/", "/v2${path}", "/api/x", "/v2/api/x"},
		{"/path/", "/${suffix}", "/path/index.html", "/index.html"},
		{"= /xml", "/path/list.xml", "/xml", "/path/list.xml"},
		{"= /xml", "/p${suffix}", "/xml", "/p"},
		{"^~ /s/", "/static${suffix}", "/s/a.js", "/static/a.js"},
		{"/", "/a$$b${suffix}", "/x", "/a$b/x"},
		{`~ ^/api/(v\d+)/(.*)$`, "/internal/$1/$2", "/api/v1/users", "/internal/v1/users"},
		{`~ ^/(a)(b)?`, "/$1x$2-$$-${1}", "/a", "/ax-$-a"},
		{`~ ^/(?P<id>\d+)`, "/u/${id}", "/42/z", "/u/42"},
		{`~ ^/(?P<id>\d+)`, "${path}/x", "/42/z", "/42/z/x"},
		{`~* ^/IMG/(.*)`, "/i/$1", "/img/A.png", "/i/A.png"},
	} {
		r := CompileHostRoute(tc.loc, tc.rw)
		if r.Err != nil {
			t.Fatalf("%q %q: %v", tc.loc, tc.rw, r.Err)
		}
		m, ok := r.Match(tc.path)
		if !ok {
			t.Fatalf("%q does not match %q", tc.loc, tc.path)
		}
		if got, _ := r.Rewrite(m); got != tc.want {
			t.Errorf("%q %q %q: got %q, want %q", tc.loc, tc.rw, tc.path, got, tc.want)
		}
	}
	for _, tc := range []struct{ loc, rw, err string }{
		{"~ ^/(a)", "/$2", "missing group"},
		{"~ ^/(a)", "/${nope}", "unknown variable"},
		{"~ ^/(a)", "/$", "lone $"},
		{"~ ^/(a)", "/$x", "must be followed"},
		{"~ ^/(a)", "/${1", "unclosed"},
		{"~ ^/(a)", "$1", "must start with"},
		{"~ ^/(a)", "/${suffix}", "${suffix} is for prefix"},
		{"/a", "/$1", "needs a regular expression"},
		{"/a", "/${id}", "unknown variable"},
		{"= /a", "v2", "must start with"},
	} {
		if r := CompileHostRoute(tc.loc, tc.rw); r.Err == nil || !strings.Contains(r.Err.Error(), tc.err) {
			t.Errorf("%q %q: err %v, want %q", tc.loc, tc.rw, r.Err, tc.err)
		}
	}
}

// legacyRewrite is the path_rewrite of releases up to 0.35.6 for prefix and
// exact locations, kept to check LegacyPathTemplate against.
func legacyRewrite(l Location, raw, p string) string {
	if l.Kind == LocationExact {
		return raw
	}
	rest := p[len(l.Path):]
	switch {
	case rest == "":
		return raw
	case strings.HasSuffix(l.Path, "/") && !strings.HasSuffix(raw, "/") && rest[0] != '/':
		return raw + "/" + rest
	case strings.HasSuffix(raw, "/") && rest[0] == '/':
		return raw + rest[1:]
	}
	return raw + rest
}

// TestLegacyPathTemplate checks that a converted path_rewrite sends every
// path where the old replacement did.
func TestLegacyPathTemplate(t *testing.T) {
	locations := []string{"", "/", "/api", "/api/", "^~ /s", "^~ /s/", "= /x", "= /x/"}
	values := []string{"/", "/v2", "/v2/", "/a/b", "/a$b", "/$1/", "/v2;x", "/%20"}
	paths := []string{"/", "/x", "/x/", "/api", "/api/", "/api/x", "/api/x/y/", "/apix", "/s", "/s/", "/s/a.js", "/sx", "/api;v", "/x/y"}
	// paths are normalized (NormalizeRequestPath) before matching
	n := 0
	for _, loc := range locations {
		for _, v := range values {
			tmpl := LegacyPathTemplate(loc, v)
			r := CompileHostRoute(loc, tmpl)
			if r.Err != nil {
				t.Fatalf("%q %q -> %q: %v", loc, v, tmpl, r.Err)
			}
			for _, p := range paths {
				m, ok := r.Match(p)
				if !ok {
					continue
				}
				n++
				got, _ := r.Rewrite(m)
				if want := legacyRewrite(r.Loc, v, p); got != want {
					t.Errorf("%q %q (%q) on %q: got %q, old %q", loc, v, tmpl, p, got, want)
				}
			}
		}
	}
	if n < 100 {
		t.Fatalf("only %d cases matched", n)
	}
	if got := LegacyPathTemplate("~ ^/(a)", "/x/$1"); got != "/x/$1" {
		t.Errorf("regex %q", got)
	}
	// a replacement without its leading / made paths no server takes
	if got := LegacyPathTemplate("/a/", "v2"); got != "/v2${suffix}" {
		t.Errorf("no slash %q", got)
	}
}

func TestMigrateHost(t *testing.T) {
	h := &Host{Host: "a.com", Location: "/api/"}
	if err := MigrateHost([]byte(`{"Host":"a.com","Location":"/api/","PathRewrite":"/v$2"}`), h); err != nil || h.PathTemplate != "/v$$2${suffix}" || !h.Migrated() {
		t.Fatal(err, h.PathTemplate)
	}
	h = &Host{Host: "a.com", PathTemplate: "/x"}
	if err := MigrateHost([]byte(`{"Host":"a.com","PathTemplate":"/x","Subtree":false}`), h); err != nil || h.PathTemplate != "/x" || h.Migrated() {
		t.Fatal(err, h.PathTemplate)
	}
}

func TestNormalizeHostRoute(t *testing.T) {
	h := &Host{Host: "a.com", Location: "~ x", Priority: 3}
	if err := NormalizeHostRoute(h); err != nil || h.Location != "~ x" {
		t.Fatal(err, h.Location)
	}
	for _, h := range []*Host{
		{Host: "a.com", Location: "/x", Priority: 1},
		{Host: "a.com", Location: "/", Subtree: true},
		{Host: "a.com", Location: "~ (", Subtree: false},
	} {
		if NormalizeHostRoute(h) == nil {
			t.Errorf("%+v accepted", h)
		}
	}
	for _, name := range []string{"*.a.com", "*"} {
		if err := NormalizeHostRoute(&Host{Host: name, Subtree: true}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// rec builds a record for the selection tables.
func rec(id int, host, loc string, opts ...func(*RouteRecord)) RouteRecord {
	h := &Host{Id: id, Host: host, Location: loc, Scheme: "all"}
	r := RecordOf(h, CompileHostRoute(loc, ""))
	for _, o := range opts {
		o(&r)
	}
	return r
}

func subtree(r *RouteRecord)             { r.Subtree = true }
func scheme(s string) func(*RouteRecord) { return func(r *RouteRecord) { r.Scheme = s } }
func prio(p int) func(*RouteRecord)      { return func(r *RouteRecord) { r.Priority = p } }
func closed(r *RouteRecord)              { r.Closed = true }

func winner(t *testing.T, recs []RouteRecord, host, scheme, path string) int {
	t.Helper()
	sel := SelectHost(recs, host, scheme, NormalizeRequestPath(path), true)
	if sel.Winner == nil {
		return 0
	}
	return sel.Winner.Id
}

func TestSelectHostPathOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		recs []RouteRecord
		want int
	}{
		{"regex beats longest plain prefix", "/a/b/x.php", []RouteRecord{rec(1, "a", "/a/"), rec(2, "a", "/a/b/"), rec(3, "a", `~ \.php$`)}, 3},
		{"regex beats shorter prefix", "/a/x.php", []RouteRecord{rec(1, "a", "/a/"), rec(2, "a", "/a/b/"), rec(3, "a", `~ \.php$`)}, 3},
		{"longer plain prefix lets regex try", "/a/b/x.php", []RouteRecord{rec(1, "a", "^~ /a/"), rec(2, "a", "/a/b/"), rec(3, "a", `~ \.php$`)}, 3},
		{"^~ longest stops regex", "/a/x.php", []RouteRecord{rec(1, "a", "^~ /a/"), rec(2, "a", "/a/b/"), rec(3, "a", `~ \.php$`)}, 1},
		{"^~ deeper", "/a/b/x.php", []RouteRecord{rec(1, "a", "^~ /a/"), rec(2, "a", "^~ /a/b/"), rec(3, "a", `~ \.php$`)}, 2},
		{"exact first", "/x", []RouteRecord{rec(1, "a", "= /x"), rec(2, "a", "~ x"), rec(3, "a", "/x")}, 1},
		{"exact only itself", "/xy", []RouteRecord{rec(1, "a", "= /x"), rec(3, "a", "/x")}, 3},
		{"regex by id", "/a/b", []RouteRecord{rec(5, "a", "~ ^/a"), rec(4, "a", "~ ^/a/b")}, 4},
		{"regex by priority", "/a/b", []RouteRecord{rec(4, "a", "~ ^/a/b"), rec(5, "a", "~ ^/a", prio(1))}, 5},
		{"case-insensitive", "/X.PNG", []RouteRecord{rec(1, "a", "/"), rec(2, "a", `~* \.png$`)}, 2},
		{"case-sensitive prefix", "/admin", []RouteRecord{rec(1, "a", "/"), rec(2, "a", "/Admin")}, 1},
		{"unanchored", "/public/admin-ui", []RouteRecord{rec(1, "a", "/"), rec(2, "a", "~ /admin")}, 2},
		{"no route", "/y", []RouteRecord{rec(1, "a", "/x")}, 0},
		{"invalid never matches", "/(", []RouteRecord{rec(1, "a", "/"), {Host: &Host{Id: 2}, Route: CompileHostRoute("~ (", ""), Pattern: "a", Id: 2, Scheme: "all"}}, 1},
	} {
		if got := winner(t, tc.recs, "a", "http", tc.path); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestSelectHostSites is the host-first table of the routing design: the
// primary site decides, subtree entries are inherited, nearer wins ties.
func TestSelectHostSites(t *testing.T) {
	recs := []RouteRecord{
		rec(1, "*.a.com", "^~ /static/", subtree),
		rec(2, "*.a.com", "/"),
		rec(3, "x.a.com", "/"),
		rec(4, "x.a.com", "/api/"),
		rec(5, "*", "/", subtree),
		rec(6, "*.a.com", "/wild/", subtree),
		rec(7, "x.a.com", "/wild/"),
	}
	for _, tc := range []struct {
		host, path string
		want       int
	}{
		{"y.a.com", "/static/a.js", 1},
		{"x.a.com", "/static/a.js", 1},
		{"x.a.com", "/", 3},
		{"x.a.com", "/api/", 4},
		{"x.a.com", "/other", 3},  // not *.a.com's "/"
		{"x.a.com", "/wild/z", 7}, // own entry overrides the inherited key
		{"b.com", "/z", 5},
		{"y.a.com", "/z", 2},
	} {
		if got := winner(t, recs, tc.host, "http", tc.path); got != tc.want {
			t.Errorf("%s%s: got %d, want %d", tc.host, tc.path, got, tc.want)
		}
	}
	sel := SelectHost(recs, "x.a.com", "http", "/wild/z", true)
	if len(sel.Overridden) != 2 || sel.Overridden[0].Id != 6 || sel.Overridden[1].Id != 5 {
		t.Errorf("overridden %+v", sel.Overridden)
	}
	if sel.Primary != "x.a.com" || len(sel.Chain) != 3 || sel.Chain[1].Pattern != "*.a.com" || sel.Chain[2].Pattern != "*" {
		t.Errorf("chain %+v", sel.Chain)
	}

	// isolation: no route on the primary site is a 404, not a fall-through
	iso := []RouteRecord{rec(1, "*.a.com", "/"), rec(2, "x.a.com", "/api/")}
	if got := winner(t, iso, "x.a.com", "http", "/z"); got != 0 {
		t.Errorf("fell through to %d", got)
	}
	// a site with no entry for the scheme is skipped
	side := []RouteRecord{rec(1, "*.a.com", "/"), rec(2, "x.a.com", "/", scheme("https"))}
	if got := winner(t, side, "x.a.com", "http", "/z"); got != 1 {
		t.Errorf("http side: got %d", got)
	}
	if got := winner(t, side, "x.a.com", "https", "/z"); got != 2 {
		t.Errorf("https side: got %d", got)
	}
	// a disabled site is skipped
	off := []RouteRecord{rec(1, "*.a.com", "/"), rec(2, "x.a.com", "/", closed)}
	if got := winner(t, off, "x.a.com", "http", "/z"); got != 1 {
		t.Errorf("closed: got %d", got)
	}
	// own regexps before inherited ones, whatever their priority
	rx := []RouteRecord{rec(1, "*.a.com", "~ ^/r", subtree, prio(100)), rec(2, "x.a.com", "~ ^/r"), rec(3, "x.a.com", "/")}
	if got := winner(t, rx, "x.a.com", "http", "/r"); got != 2 {
		t.Errorf("regex rank: got %d", got)
	}
	// inherited ^~ blocks the site's regexps
	nr := []RouteRecord{rec(1, "*.a.com", "^~ /s/", subtree), rec(2, "x.a.com", `~ \.js$`), rec(3, "x.a.com", "/")}
	if got := winner(t, nr, "x.a.com", "http", "/s/a.js"); got != 1 {
		t.Errorf("inherited ^~: got %d", got)
	}
	// equal length: the nearer site wins
	tie := []RouteRecord{rec(1, "*.a.com", "/p", subtree), rec(9, "x.a.com", "/q")}
	if got := winner(t, tie, "x.a.com", "http", "/p"); got != 1 {
		t.Errorf("inherited only: got %d", got)
	}
	// longest wildcard suffix is the primary site
	deep := []RouteRecord{rec(1, "*.a.com", "/"), rec(2, "*.b.a.com", "/")}
	if got := winner(t, deep, "x.b.a.com", "http", "/"); got != 2 {
		t.Errorf("deep: got %d", got)
	}
}

func TestSelectHostOutcomes(t *testing.T) {
	recs := []RouteRecord{rec(1, "a", "/"), rec(2, "a", "/x/"), rec(3, "a", "~ ^/x"), rec(4, "a", "~ x"), rec(5, "a", "= /y")}
	sel := SelectHost(recs, "a", "http", "/x/z", true)
	got := map[int]RouteOutcome{}
	for i, c := range sel.Table {
		got[c.Id] = sel.Outcomes[i]
	}
	want := map[int]RouteOutcome{1: RouteLostToRegex, 2: RouteLostToRegex, 3: RouteWon, 4: RouteLostRegex, 5: RouteNoMatch}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if c := sel.Match.Captures(); len(c) != 0 {
		t.Errorf("captures %v", c)
	}
}

func TestRouteWarnings(t *testing.T) {
	table := func(recs ...RouteRecord) []*RouteCandidate { return EffectiveTable(recs, "a", "").Table }
	reasons := func(ws []RouteWarning) map[int]string {
		m := map[int]string{}
		for _, w := range ws {
			m[w.Id] = w.Reason
		}
		return m
	}
	for _, tc := range []struct {
		want map[int]string
		name string
		tab  []*RouteCandidate
	}{
		{map[int]string{2: "shadowed_by_regex"}, "catch-all shadows", table(rec(1, "a", "~ ^/"), rec(2, "a", "~ ^/api"))},
		{map[int]string{2: "shadowed_by_regex"}, "literal shadowed", table(rec(1, "a", "~ ^/ap"), rec(2, "a", "~ ^/api$"))},
		{map[int]string{2: "equal_priority_overlap"}, "equal priority overlap", table(rec(1, "a", "~ ^/a"), rec(2, "a", "~ ^/a/b"))},
		{map[int]string{}, "ordered by priority", table(rec(1, "a", "~ ^/a"), rec(2, "a", "~ ^/a/b", prio(1)))},
		{map[int]string{2: "blocked_by_noregex"}, "blocked by ^~", table(rec(1, "a", "^~ /s/"), rec(2, "a", "~ ^/s/a"))},
		{map[int]string{}, "longer plain prefix unblocks", table(rec(1, "a", "^~ /s/"), rec(3, "a", "/s/x"), rec(2, "a", `~ ^/s/x`))},
		{map[int]string{}, "unprovable is silent", table(rec(1, "a", "~ ^/(api|v1)/x"), rec(2, "a", "~ ^/[a-z]+/y"))},
	} {
		if got := reasons(RouteWarnings(tc.tab)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func exclude(names ...string) func(*RouteRecord) {
	return func(r *RouteRecord) { r.Exclude = names }
}

// TestSubtreeExclude: a host that a subtree entry's SubtreeExclude names, or a
// pattern of it covers, does not inherit that entry; its other inherited
// entries and the wildcard's own site are unchanged.
func TestSubtreeExclude(t *testing.T) {
	recs := []RouteRecord{
		rec(1, "*.a.com", "/static/", subtree, exclude("x.a.com", "*.b.a.com")),
		rec(2, "*.a.com", "/img/", subtree),
		rec(3, "x.a.com", "/"),
		rec(4, "y.a.com", "/"),
		rec(5, "z.b.a.com", "/"),
		rec(6, "*.a.com", "/"),
	}
	for _, tc := range []struct {
		host, path string
		want       int
	}{
		{"x.a.com", "/static/a", 3},   // excluded by name
		{"x.a.com", "/img/a", 2},      // the other entry still applies
		{"y.a.com", "/static/a", 1},   // not excluded
		{"z.b.a.com", "/static/a", 5}, // excluded by pattern
		{"q.a.com", "/static/a", 1},   // the wildcard's own site
	} {
		if got := winner(t, recs, tc.host, "http", tc.path); got != tc.want {
			t.Errorf("%s%s: got %d, want %d", tc.host, tc.path, got, tc.want)
		}
	}
	sel := EffectiveTable(recs, "x.a.com", "")
	if len(sel.Excluded) != 1 || sel.Excluded[0].Id != 1 {
		t.Fatalf("excluded %+v", sel.Excluded)
	}
	if by, ok := SubtreeExcluded(recs[0].Exclude, "z.b.a.com"); !ok || by != "*.b.a.com" {
		t.Errorf("excluded by %q %v", by, ok)
	}
	if _, ok := SubtreeExcluded(recs[0].Exclude, "b.a.com"); ok {
		t.Error("b.a.com is not below *.b.a.com")
	}
}

func TestNormalizeSubtreeExclude(t *testing.T) {
	h := &Host{Host: "*.a.com", Subtree: true, SubtreeExclude: []string{"X.a.com.", "*.b.a.com", "x.a.com"}}
	if err := NormalizeHostRoute(h); err != nil || !slices.Equal(h.SubtreeExclude, []string{"x.a.com", "*.b.a.com"}) {
		t.Fatalf("got %q, %v", h.SubtreeExclude, err)
	}
	for _, h := range []*Host{
		{Host: "*.a.com", SubtreeExclude: []string{"x.a.com"}},                // no subtree
		{Host: "*.a.com", Subtree: true, SubtreeExclude: []string{"a.com"}},   // not below
		{Host: "*.a.com", Subtree: true, SubtreeExclude: []string{"*.a.com"}}, // itself
		{Host: "*.a.com", Subtree: true, SubtreeExclude: []string{"x.b.com"}},
		{Host: "*.a.com", Subtree: true, SubtreeExclude: []string{"*x.a.com"}},
		{Host: "*.a.com", Subtree: true, SubtreeExclude: []string{"x.a.com/p"}},
	} {
		if NormalizeHostRoute(h) == nil {
			t.Errorf("%+v accepted", h.SubtreeExclude)
		}
	}
	if err := NormalizeHostRoute(&Host{Host: "*", Subtree: true, SubtreeExclude: []string{"a.com", "*.b.com"}}); err != nil {
		t.Error(err)
	}
}

func TestSamplePaths(t *testing.T) {
	if got := SamplePaths(CompileHostRoute("/api/", ""), 4); !slices.Equal(got, []string{"/", "/api/", "/api/x"}) {
		t.Errorf("got %q", got)
	}
	if got := SamplePaths(CompileHostRoute("~ (", ""), 4); !slices.Equal(got, []string{"/"}) {
		t.Errorf("invalid: got %q", got)
	}
}
