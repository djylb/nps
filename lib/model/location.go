package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
)

// ErrNotRegexLocation is returned for moving an entry whose Location is no
// regular expression.
var ErrNotRegexLocation = errors.New("only a regular expression location can be moved")

// LocationKind is the way a host entry's Location matches request paths, as
// in nginx.
type LocationKind uint8

const (
	// LocationPrefix "/p" (or empty, "/") matches paths that start with
	// the bytes /p, case-sensitively.
	LocationPrefix LocationKind = iota
	// LocationPrefixNoRegex "^~ /p" is a prefix that, when it is the
	// longest matching prefix, stops the regular expressions being tried.
	LocationPrefixNoRegex
	// LocationExact "= /p" matches the path /p only.
	LocationExact
	// LocationRegex "~ re" or "~* re" (case-insensitive) is a Go (RE2)
	// regular expression searched in the path, unanchored.
	LocationRegex
)

// Bounds of a regular expression Location.
const (
	MaxLocationRegexLen    = 4096
	MaxLocationRegexGroups = 9
)

// String returns the name the web shows: exact, prefix, prefix_noregex or
// regex.
func (k LocationKind) String() string {
	switch k {
	case LocationExact:
		return "exact"
	case LocationPrefixNoRegex:
		return "prefix_noregex"
	case LocationRegex:
		return "regex"
	default:
		return "prefix"
	}
}

// Location is a parsed Location. Its zero value is the prefix "/".
type Location struct {
	re *regexp.Regexp
	// Path is the path of a prefix or exact Location, or the expression
	// of a regex one as written after the modifier.
	Path string
	Kind LocationKind
	// Fold is set for "~*".
	Fold bool
}

// ParseLocation parses the Location setting of a host entry:
//
//	/p or empty  prefix (empty is "/")
//	= /p         exact path
//	^~ /p        prefix that, when longest, keeps the regexps from being tried
//	~ re         regexp, case-sensitive
//	~* re        regexp, case-insensitive
//
// Space between modifier and argument is optional; String returns the
// canonical form with exactly one.
func ParseLocation(s string) (Location, error) {
	s = strings.TrimSpace(s)
	var l Location
	switch {
	case strings.HasPrefix(s, "^~"):
		l.Kind, s = LocationPrefixNoRegex, strings.TrimSpace(s[2:])
	case strings.HasPrefix(s, "~*"):
		l.Kind, l.Fold, s = LocationRegex, true, strings.TrimSpace(s[2:])
	case strings.HasPrefix(s, "~"):
		l.Kind, s = LocationRegex, strings.TrimSpace(s[1:])
	case strings.HasPrefix(s, "="):
		l.Kind, s = LocationExact, strings.TrimSpace(s[1:])
	case s == "":
		s = "/"
	}
	l.Path = s
	if l.Kind != LocationRegex {
		if !strings.HasPrefix(s, "/") {
			return Location{}, fmt.Errorf("location %q: the path must start with /", s)
		}
		return l, nil
	}
	if s == "" {
		return Location{}, errors.New("location: the regular expression after ~ is missing")
	}
	if len(s) > MaxLocationRegexLen {
		return Location{}, fmt.Errorf("location: the regular expression is longer than %d bytes", MaxLocationRegexLen)
	}
	src := s
	if l.Fold {
		src = "(?i)" + s
	}
	re, err := regexp.Compile(src)
	if err != nil {
		return Location{}, fmt.Errorf("location %q: invalid regular expression (RE2 syntax: no backreferences or lookaround): %w", s, err)
	}
	if re.NumSubexp() > MaxLocationRegexGroups {
		return Location{}, fmt.Errorf("location %q: at most %d capture groups", s, MaxLocationRegexGroups)
	}
	l.re = re
	return l, nil
}

// String returns the canonical form of l.
func (l Location) String() string {
	switch l.Kind {
	case LocationExact:
		return "= " + l.Path
	case LocationPrefixNoRegex:
		return "^~ " + l.Path
	case LocationRegex:
		if l.Fold {
			return "~* " + l.Path
		}
		return "~ " + l.Path
	default:
		return l.Path
	}
}

// IsPrefix reports whether l is a prefix, plain or ^~.
func (l Location) IsPrefix() bool {
	return l.Kind == LocationPrefix || l.Kind == LocationPrefixNoRegex
}

// key is what makes two Locations the same for the duplicate check: "/a" and
// "^~ /a" are one prefix, and "~* x" and "~ (?i)x" one regexp.
func (l Location) key() string {
	switch l.Kind {
	case LocationExact:
		return "=" + l.Path
	case LocationRegex:
		return "~" + l.re.String()
	default:
		return "/" + l.Path
	}
}

// LocationMatch is how a Location matched a path.
type LocationMatch struct {
	// Path is the normalized request path matched.
	Path string
	// groups are the submatch indices of a regexp match.
	groups []int
}

// Captures returns the capture groups of a regexp match, "" for a group
// that did not take part; nil for other kinds.
func (m LocationMatch) Captures() []string {
	if len(m.groups) < 2 {
		return nil
	}
	out := make([]string, 0, len(m.groups)/2-1)
	for i := 2; i+1 < len(m.groups); i += 2 {
		if m.groups[i] < 0 {
			out = append(out, "")
			continue
		}
		out = append(out, m.Path[m.groups[i]:m.groups[i+1]])
	}
	return out
}

// GroupNames returns the names of the capture groups $1, $2, ... of a
// regex Location, "" for an unnamed group; nil for other kinds.
func (l Location) GroupNames() []string {
	if l.re == nil {
		return nil
	}
	return l.re.SubexpNames()[1:]
}

// Match matches the normalized path p (see NormalizeRequestPath).
func (l Location) Match(p string) (LocationMatch, bool) {
	m := LocationMatch{Path: p}
	switch l.Kind {
	case LocationExact:
		return m, p == l.Path
	case LocationRegex:
		if l.re == nil {
			return m, false
		}
		m.groups = l.re.FindStringSubmatchIndex(p)
		return m, m.groups != nil
	default:
		return m, strings.HasPrefix(p, l.Path)
	}
}

// NormalizeRequestPath returns the path routes match against for the
// decoded request path p (url.URL.Path, without the query): runs of '/'
// merged, "." and ".." resolved, a trailing '/' kept. A path that does not
// start with '/', such as "*" of "OPTIONS *", is returned as it is.
func NormalizeRequestPath(p string) string {
	if p == "" {
		return "/"
	}
	if p[0] != '/' {
		return p
	}
	c := path.Clean(p)
	if c != "/" && strings.HasSuffix(p, "/") {
		c += "/"
	}
	return c
}

// The path_rewrite template (Host.PathTemplate) builds the whole path a
// request is sent on with. It is literal text with these variables:
//
//	${path}           the normalized request path
//	${suffix}         prefix locations: the path after the matched prefix,
//	                  starting with / unless empty (see suffixOf); exact: ""
//	$1-$9, ${n}, ${name}  regular expression locations: a capture group
//	$$                a literal $
//
// A variable the location kind does not have is an error when saving. The
// template starts with /, ${path} or ${suffix}; a result that does not start
// with / gets one. Where ${suffix} follows a /, the two make one /.
// Empty means no rewrite.

// Template variables other than the capture groups.
const (
	rewritePath   = -1
	rewriteSuffix = -2
	rewriteText   = -3
)

// rewrite is a compiled PathTemplate.
type rewrite struct {
	parts []rewritePart
}

// rewritePart is literal text (kind rewriteText), a variable, or capture
// group number kind when kind >= 0.
type rewritePart struct {
	text string
	kind int
}

// compileRewrite compiles the PathTemplate tmpl of l.
func compileRewrite(l Location, tmpl string) (*rewrite, error) {
	if tmpl == "" {
		return nil, nil
	}
	if !strings.HasPrefix(tmpl, "/") && !strings.HasPrefix(tmpl, "${path}") && !strings.HasPrefix(tmpl, "${suffix}") {
		return nil, fmt.Errorf("path_rewrite %q: must start with /, ${path} or ${suffix}", tmpl)
	}
	regex := l.Kind == LocationRegex
	rw := &rewrite{}
	var lit strings.Builder
	add := func(kind int) {
		if lit.Len() > 0 {
			rw.parts = append(rw.parts, rewritePart{text: lit.String(), kind: rewriteText})
			lit.Reset()
		}
		rw.parts = append(rw.parts, rewritePart{kind: kind})
	}
	group := func(n int, name string) error {
		if !regex {
			return fmt.Errorf("path_rewrite %q: %s needs a regular expression location (~ or ~*)", tmpl, name)
		}
		if n > l.re.NumSubexp() {
			return fmt.Errorf("path_rewrite %q: %s refers to a missing group, the location has %d", tmpl, name, l.re.NumSubexp())
		}
		add(n)
		return nil
	}
	for i := 0; i < len(tmpl); i++ {
		c := tmpl[i]
		if c != '$' {
			lit.WriteByte(c)
			continue
		}
		if i+1 >= len(tmpl) {
			return nil, fmt.Errorf("path_rewrite %q: lone $ at the end, write $$ for a dollar sign", tmpl)
		}
		next := tmpl[i+1]
		switch {
		case next == '$':
			lit.WriteByte('$')
			i++
		case next >= '0' && next <= '9':
			if err := group(int(next-'0'), tmpl[i:i+2]); err != nil {
				return nil, err
			}
			i++
		case next == '{':
			end := strings.IndexByte(tmpl[i+2:], '}')
			if end < 0 {
				return nil, fmt.Errorf("path_rewrite %q: unclosed ${", tmpl)
			}
			name := tmpl[i+2 : i+2+end]
			i += 2 + end
			switch name {
			case "path":
				add(rewritePath)
			case "suffix":
				if regex {
					return nil, fmt.Errorf("path_rewrite %q: ${suffix} is for prefix and exact locations, use a capture group", tmpl)
				}
				add(rewriteSuffix)
			default:
				n, err := strconv.Atoi(name)
				if err != nil || n < 0 {
					n = -1
					if regex {
						n = l.re.SubexpIndex(name)
					}
					if n < 0 {
						return nil, fmt.Errorf("path_rewrite %q: unknown variable ${%s}", tmpl, name)
					}
				}
				if err := group(n, "${"+name+"}"); err != nil {
					return nil, err
				}
			}
		default:
			return nil, fmt.Errorf("path_rewrite %q: $ must be followed by a digit, {name} or $", tmpl)
		}
	}
	if lit.Len() > 0 {
		rw.parts = append(rw.parts, rewritePart{text: lit.String(), kind: rewriteText})
	}
	return rw, nil
}

// suffixOf is ${suffix} for the match m of the prefix location l: the path
// after the prefix, with the / that ends a directory prefix ("/api/") put
// back in front, so that "/v2${suffix}" turns /api/x into /v2/x. It is ""
// for the prefix itself and for an exact location.
func suffixOf(l Location, m LocationMatch) string {
	if l.Kind == LocationExact || l.Kind == LocationRegex || len(m.Path) < len(l.Path) {
		return ""
	}
	rest := m.Path[len(l.Path):]
	if rest != "" && strings.HasSuffix(l.Path, "/") {
		return "/" + rest
	}
	return rest
}

// apply returns the rewritten path for the match m of l.
func (rw *rewrite) apply(l Location, m LocationMatch) string {
	var b strings.Builder
	for _, p := range rw.parts {
		var v string
		switch p.kind {
		case rewriteText:
			v = p.text
		case rewritePath:
			v = m.Path
		case rewriteSuffix:
			v = suffixOf(l, m)
			if strings.HasPrefix(v, "/") && strings.HasSuffix(b.String(), "/") {
				v = v[1:]
			}
		default:
			if 2*p.kind+1 < len(m.groups) {
				if lo, hi := m.groups[2*p.kind], m.groups[2*p.kind+1]; lo >= 0 {
					v = m.Path[lo:hi]
				}
			}
		}
		b.WriteString(v)
	}
	if out := b.String(); strings.HasPrefix(out, "/") {
		return out
	}
	return "/" + b.String()
}

// LegacyPathTemplate converts the path_rewrite of releases up to 0.35.6,
// old, of an entry with location, into the template that rewrites alike:
// prefix locations replaced the prefix with old ("old${suffix}"), exact ones
// sent old, regular expressions already used the $n template. A literal $
// becomes $$; a replacement without its leading / gets one (it made paths
// no server takes).
func LegacyPathTemplate(location, old string) string {
	if old == "" {
		return ""
	}
	l, err := ParseLocation(location)
	if err == nil && l.Kind == LocationRegex {
		return old
	}
	t := strings.ReplaceAll(old, "$", "$$")
	if !strings.HasPrefix(t, "/") {
		t = "/" + t
	}
	if err == nil && l.Kind == LocationExact {
		return t
	}
	return t + "${suffix}"
}

// HostRoute is the compiled Location and PathTemplate of a host entry.
type HostRoute struct {
	rewrite *rewrite
	// Err is why the stored settings do not compile; such a route never
	// matches.
	Err         error
	location    string
	pathRewrite string
	Loc         Location
}

// CompileHostRoute compiles location and pathRewrite.
func CompileHostRoute(location, pathRewrite string) *HostRoute {
	r := &HostRoute{location: location, pathRewrite: pathRewrite}
	r.Loc, r.Err = ParseLocation(location)
	if r.Err == nil {
		r.rewrite, r.Err = compileRewrite(r.Loc, pathRewrite)
	}
	return r
}

// Compiled reports whether r was compiled from location and pathRewrite.
func (r *HostRoute) Compiled(location, pathRewrite string) bool {
	return r.location == location && r.pathRewrite == pathRewrite
}

// Match matches the normalized path p.
func (r *HostRoute) Match(p string) (LocationMatch, bool) {
	if r.Err != nil {
		return LocationMatch{}, false
	}
	return r.Loc.Match(p)
}

// Rewrite returns the path that the match m is sent on with, and false if
// there is no PathTemplate.
func (r *HostRoute) Rewrite(m LocationMatch) (string, bool) {
	if r.rewrite == nil {
		return "", false
	}
	return r.rewrite.apply(r.Loc, m), true
}

// NormalizeHostRoute validates the Location, PathTemplate and Priority of h
// and stores the canonical Location. It is the one check of these settings,
// for the web, the API, imports and npc configurations.
func NormalizeHostRoute(h *Host) error {
	r := CompileHostRoute(h.Location, h.PathTemplate)
	if r.Err != nil {
		return r.Err
	}
	if h.Priority != 0 && r.Loc.Kind != LocationRegex {
		return errors.New("priority: only a regular expression location (~ or ~*) takes a priority")
	}
	if h.Subtree && !strings.HasPrefix(strings.TrimSpace(h.Host), "*") {
		return errors.New("subtree: only a wildcard host (*.example.com or *) applies its routes to subdomains")
	}
	exclude, err := normalizeSubtreeExclude(NormalizeHostName(h.Host), h.SubtreeExclude)
	if err != nil {
		return err
	}
	if len(exclude) > 0 && !h.Subtree {
		return errors.New("subtree_exclude: only an entry applied to all subdomains (subtree) excludes some")
	}
	h.Location, h.SubtreeExclude = r.Loc.String(), exclude
	return nil
}

// normalizeSubtreeExclude returns the names of list in lower case, without
// repeats, each checked to be a host name or wildcard pattern below the
// wildcard pattern own.
func normalizeSubtreeExclude(own string, list []string) ([]string, error) {
	var out []string
	for _, raw := range list {
		name := NormalizeHostName(raw)
		if name == "" {
			continue
		}
		rest := strings.TrimPrefix(name, "*")
		if strings.ContainsAny(rest, "*/:@ ") || rest != "" && rest[0] != '.' && name[0] == '*' {
			return nil, fmt.Errorf("subtree_exclude %q: not a host name or wildcard pattern such as *.sub.example.com", raw)
		}
		if _, ok := patternCovers(own, name); !ok || name == own {
			return nil, fmt.Errorf("subtree_exclude %q: not below %s", raw, own)
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

// SubtreeExcluded returns the item of the SubtreeExclude list that keeps the
// lower-case host name or pattern host from inheriting the entry.
func SubtreeExcluded(list []string, host string) (string, bool) {
	for _, p := range list {
		if _, ok := patternCovers(p, host); ok {
			return p, true
		}
	}
	return "", false
}

// RouteKey returns the key two entries must not share: the host name in
// lower case without a trailing dot and the Location key. ok is false if
// location does not parse.
func RouteKey(host, location string) (key string, ok bool) {
	l, err := ParseLocation(location)
	if err != nil {
		return "", false
	}
	return NormalizeHostName(host) + " " + l.key(), true
}

// NormalizeHostName returns host in lower case without a trailing dot.
func NormalizeHostName(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

// SchemesOverlap reports whether entries of schemes a and b take some of the
// same requests: "all" takes both http and https.
func SchemesOverlap(a, b string) bool {
	return a == b || a == "all" || b == "all" || a == "" || b == ""
}

// RouteCandidate is a host entry in the effective table of a request's
// primary site, with its compiled route.
type RouteCandidate struct {
	Host  *Host
	Route *HostRoute
	// Pattern is the normalized host pattern of the entry's site.
	Pattern string
	// Rank is the place of the entry's site in the ancestor chain: 0 for
	// the primary site, 1 for the next broader wildcard, and so on.
	Rank     int
	Id       int
	Priority int
}

// tie orders candidates of one kind and length: the nearer site, then the
// smaller id.
func tie(a, b *RouteCandidate) int {
	if a.Rank != b.Rank {
		return a.Rank - b.Rank
	}
	return a.Id - b.Id
}

// RegexOrder orders regexp candidates as they are tried: the nearer site,
// then the higher Priority, then the smaller id.
func RegexOrder(a, b *RouteCandidate) int {
	if a.Rank != b.Rank {
		return a.Rank - b.Rank
	}
	if a.Priority != b.Priority {
		return b.Priority - a.Priority
	}
	return a.Id - b.Id
}

// RouteRecord is a stored host entry as route selection reads it.
type RouteRecord struct {
	Host    *Host
	Route   *HostRoute
	Pattern string // NormalizeHostName of Host.Host
	Scheme  string
	// Exclude is the SubtreeExclude of the entry.
	Exclude  []string
	Id       int
	Priority int
	Subtree  bool
	Closed   bool
}

// RecordOf returns the RouteRecord of h with its compiled route r.
func RecordOf(h *Host, r *HostRoute) RouteRecord {
	rs := h.RouteSettings()
	h.RLock()
	scheme, closed, name := h.Scheme, h.IsClose, h.Host
	h.RUnlock()
	return RouteRecord{Host: h, Route: r, Pattern: NormalizeHostName(name), Scheme: scheme, Id: h.Id,
		Priority: rs.Priority, Subtree: rs.Subtree, Exclude: rs.SubtreeExclude, Closed: closed}
}

// patternCovers reports whether the host pattern p takes the lower-case name
// host, and the length of its suffix: -1 for an exact name, which ranks
// before every wildcard.
func patternCovers(p, host string) (int, bool) {
	if p == host {
		return -1, true
	}
	suffix, ok := strings.CutPrefix(p, "*")
	if !ok || !strings.HasSuffix(host, suffix) {
		return 0, false
	}
	return len(suffix), true
}

// SiteSkip is why a site of the ancestor chain is not the primary one.
type SiteSkip string

// SiteNoRoute is the reason of ChainLevel.Skipped when the site has no
// enabled entry for the scheme.
const (
	SiteNoRoute SiteSkip = "no_route_on_side" // disabled, or no entry for the scheme
)

// ChainLevel is a site that covers the request's host, most specific first.
type ChainLevel struct {
	Pattern string   `json:"pattern"`
	Skipped SiteSkip `json:"skipped,omitempty"`
	Rank    int      `json:"rank"` // -1 if skipped
}

// RouteOutcome is how a candidate fared in SelectHost.
type RouteOutcome string

// Outcomes of SelectHost.
const (
	RouteWon          RouteOutcome = "won"
	RouteNoMatch      RouteOutcome = "no_match"
	RouteInvalid      RouteOutcome = "invalid"
	RouteLostExact    RouteOutcome = "lost_to_exact"
	RouteLostNoRegex  RouteOutcome = "lost_to_noregex_prefix"
	RouteLostRegex    RouteOutcome = "lost_to_earlier_regex"
	RouteLostLonger   RouteOutcome = "lost_to_longer_prefix"
	RouteLostTie      RouteOutcome = "lost_tie"
	RouteLostToRegex  RouteOutcome = "lost_to_regex"
	RouteLostToPrefix RouteOutcome = "lost_to_prefix"
)

// HostSelection is the result of SelectHost.
type HostSelection struct {
	Winner *RouteCandidate
	// Primary is the pattern of the primary site, "" if no site covers
	// the host on this side.
	Primary string
	Match   LocationMatch
	Chain   []ChainLevel
	// Table is the effective table of the primary site: its own entries
	// (rank 0) and the subtree entries of its ancestors, entries with the
	// key of a nearer one left out.
	Table []*RouteCandidate
	// Overridden are the inherited entries a nearer one with the same key
	// replaced.
	Overridden []*RouteCandidate
	// Excluded are the subtree entries of ancestors whose SubtreeExclude
	// names the host.
	Excluded []*RouteCandidate
	// Outcomes holds the outcome of each entry of Table, by index, if
	// asked.
	Outcomes []RouteOutcome
}

// EffectiveTable builds the ancestor chain of the lower-case name host from
// records and the effective table of its primary site for scheme ("" takes
// every scheme). The host decides first: the primary site is the most
// specific one (exact name, then the longest wildcard suffix, ..., then "*")
// with an enabled entry for the scheme; the entries of broader sites take
// part only if they are subtree entries whose SubtreeExclude does not name
// host.
func EffectiveTable(records []RouteRecord, host, scheme string) HostSelection {
	type site struct {
		pattern string
		recs    []RouteRecord
		suffix  int
		live    bool
	}
	sites := map[string]*site{}
	for _, r := range records {
		suffix, ok := patternCovers(r.Pattern, host)
		if !ok {
			continue
		}
		s := sites[r.Pattern]
		if s == nil {
			s = &site{pattern: r.Pattern, suffix: suffix}
			sites[r.Pattern] = s
		}
		if r.Closed || scheme != "" && r.Scheme != "all" && r.Scheme != "" && r.Scheme != scheme {
			continue
		}
		s.recs = append(s.recs, r)
		s.live = true
	}
	chain := make([]*site, 0, len(sites))
	for _, s := range sites {
		chain = append(chain, s)
	}
	slices.SortFunc(chain, func(a, b *site) int {
		switch {
		case a.suffix == -1:
			return -1
		case b.suffix == -1:
			return 1
		}
		return b.suffix - a.suffix
	})
	var sel HostSelection
	rank := 0
	keys := map[string]*RouteCandidate{}
	for _, s := range chain {
		if !s.live {
			sel.Chain = append(sel.Chain, ChainLevel{Pattern: s.pattern, Rank: -1, Skipped: SiteNoRoute})
			continue
		}
		sel.Chain = append(sel.Chain, ChainLevel{Pattern: s.pattern, Rank: rank})
		if rank == 0 {
			sel.Primary = s.pattern
		}
		recs := slices.Clone(s.recs)
		slices.SortFunc(recs, func(a, b RouteRecord) int { return a.Id - b.Id })
		for _, r := range recs {
			if rank > 0 && !r.Subtree {
				continue
			}
			c := &RouteCandidate{Host: r.Host, Route: r.Route, Pattern: s.pattern, Rank: rank, Id: r.Id, Priority: r.Priority}
			if _, out := SubtreeExcluded(r.Exclude, host); rank > 0 && out {
				sel.Excluded = append(sel.Excluded, c)
				continue
			}
			k := "?" + strconv.Itoa(r.Id)
			if r.Route.Err == nil {
				k = r.Route.Loc.key()
			}
			if _, dup := keys[k]; dup {
				// a nearer site, or a smaller id of the same site, has the key
				sel.Overridden = append(sel.Overridden, c)
				continue
			}
			keys[k] = c
			sel.Table = append(sel.Table, c)
		}
		rank++
	}
	return sel
}

// SelectHost picks the entry that serves the lower-case name host, scheme
// and normalized path p: it builds the effective table (EffectiveTable),
// then picks as nginx picks a location, an exact match; else the longest
// prefix, at once if it is ^~; else the first regexp in RegexOrder that
// matches; else that longest prefix. Ties go to the nearer site, then the
// smaller id. No match is no route: broader sites are not tried. explain
// fills Outcomes. The data plane and the web's hit tester both call it.
func SelectHost(records []RouteRecord, host, scheme, p string, explain bool) HostSelection {
	sel := EffectiveTable(records, host, scheme)
	cands := sel.Table
	matches := make([]LocationMatch, len(cands))
	matched := make([]bool, len(cands))
	var exact, prefix *RouteCandidate
	exactAt, prefixAt := -1, -1
	for i, c := range cands {
		m, ok := c.Route.Match(p)
		matches[i], matched[i] = m, ok
		if !ok {
			continue
		}
		switch c.Route.Loc.Kind {
		case LocationExact:
			if exact == nil || tie(c, exact) < 0 {
				exact, exactAt = c, i
			}
		case LocationPrefix, LocationPrefixNoRegex:
			if prefix == nil || len(c.Route.Loc.Path) > len(prefix.Route.Loc.Path) ||
				len(c.Route.Loc.Path) == len(prefix.Route.Loc.Path) && tie(c, prefix) < 0 {
				prefix, prefixAt = c, i
			}
		case LocationRegex:
			// tried after the exact and prefix pass
		}
	}
	at := -1
	switch {
	case exact != nil:
		at = exactAt
	case prefix != nil && prefix.Route.Loc.Kind == LocationPrefixNoRegex:
		at = prefixAt
	default:
		order := make([]int, 0, len(cands))
		for i, c := range cands {
			if c.Route.Err == nil && c.Route.Loc.Kind == LocationRegex {
				order = append(order, i)
			}
		}
		slices.SortFunc(order, func(a, b int) int { return RegexOrder(cands[a], cands[b]) })
		for _, i := range order {
			if matched[i] {
				at = i
				break
			}
		}
		if at < 0 {
			at = prefixAt
		}
	}
	if at >= 0 {
		sel.Winner, sel.Match = cands[at], matches[at]
	}
	if explain {
		sel.Outcomes = explainOutcomes(cands, matched, at, exact != nil, prefix)
	}
	return sel
}

func explainOutcomes(cands []*RouteCandidate, matched []bool, at int, byExact bool, prefix *RouteCandidate) []RouteOutcome {
	out := make([]RouteOutcome, len(cands))
	var winner *RouteCandidate
	if at >= 0 {
		winner = cands[at]
	}
	for i, c := range cands {
		switch {
		case i == at:
			out[i] = RouteWon
		case c.Route.Err != nil:
			out[i] = RouteInvalid
		case !matched[i] || winner == nil:
			// with no winner nothing matched
			out[i] = RouteNoMatch
		case byExact:
			out[i] = RouteLostExact
			if c.Route.Loc.Kind == LocationExact {
				out[i] = RouteLostTie
			}
		case c.Route.Loc.Kind == LocationRegex:
			switch winner.Route.Loc.Kind {
			case LocationRegex:
				out[i] = RouteLostRegex
			default:
				out[i] = RouteLostNoRegex
			}
		case prefix != nil && c != prefix && winner == prefix:
			out[i] = RouteLostLonger
			if len(c.Route.Loc.Path) == len(prefix.Route.Loc.Path) {
				out[i] = RouteLostTie
			}
		case winner.Route.Loc.Kind == LocationRegex:
			out[i] = RouteLostToRegex
		default:
			out[i] = RouteLostToPrefix
		}
	}
	return out
}

// RouteWarning tells of a provable overlap that leaves a route unreachable
// or ordered by id only. Witness is a path that shows it.
type RouteWarning struct {
	Reason  string `json:"reason"` // shadowed_by_regex, blocked_by_noregex, equal_priority_overlap
	Witness string `json:"witness"`
	Id      int    `json:"id"`
	Other   int    `json:"other"`
}

// RouteWarnings returns warnings for the entries cands of one host pattern
// and overlapping schemes, ordered as for one request. Only overlaps proven
// by a witness path are reported, never "cannot prove disjoint".
func RouteWarnings(cands []*RouteCandidate) []RouteWarning {
	var regexes, prefixes []*RouteCandidate
	for _, c := range cands {
		if c.Route.Err != nil {
			continue
		}
		switch c.Route.Loc.Kind {
		case LocationRegex:
			regexes = append(regexes, c)
		case LocationPrefix, LocationPrefixNoRegex:
			prefixes = append(prefixes, c)
		case LocationExact:
			// an exact path neither shadows nor blocks another route
		}
	}
	slices.SortFunc(regexes, RegexOrder)
	var out []RouteWarning
outer:
	for j, r := range regexes {
		for _, e := range regexes[:j] {
			if w, ok := shadows(e.Route.Loc, r.Route.Loc); ok {
				out = append(out, RouteWarning{Id: r.Id, Other: e.Id, Reason: "shadowed_by_regex", Witness: w})
				continue outer
			}
		}
		for _, e := range regexes[:j] {
			if e.Priority != r.Priority {
				continue
			}
			if w, ok := witness(cands, e.Route, r.Route); ok {
				out = append(out, RouteWarning{Id: r.Id, Other: e.Id, Reason: "equal_priority_overlap", Witness: w})
				continue outer
			}
		}
		if b, w, ok := blockedByNoRegex(r, prefixes); ok {
			out = append(out, RouteWarning{Id: r.Id, Other: b.Id, Reason: "blocked_by_noregex", Witness: w})
		}
	}
	return out
}

// shadows reports whether every path that later matches is matched by
// earlier: earlier is a catch-all, or later is a literal ^...$ whose one
// path earlier matches.
func shadows(earlier, later Location) (string, bool) {
	if catchAll(earlier.re) {
		return "/", true
	}
	if s, ok := literalRegex(later.re); ok && earlier.re.MatchString(s) {
		return s, true
	}
	return "", false
}

func parseSimple(re *regexp.Regexp) *syntax.Regexp {
	t, err := syntax.Parse(re.String(), syntax.Perl)
	if err != nil {
		return nil
	}
	return t.Simplify()
}

// catchAll reports whether re matches every path: "", "^", "^/", ".*",
// "^/.*" and the like.
func catchAll(re *regexp.Regexp) bool {
	t := parseSimple(re)
	if t == nil {
		return false
	}
	subs := []*syntax.Regexp{t}
	if t.Op == syntax.OpConcat {
		subs = t.Sub
	}
	for len(subs) > 0 && (subs[0].Op == syntax.OpBeginText || subs[0].Op == syntax.OpBeginLine) {
		subs = subs[1:]
	}
	if len(subs) > 0 && subs[0].Op == syntax.OpLiteral && string(subs[0].Rune) == "/" && subs[0].Flags&syntax.FoldCase == 0 {
		subs = subs[1:]
	}
	if len(subs) > 0 && subs[0].Op == syntax.OpStar && (subs[0].Sub[0].Op == syntax.OpAnyChar || subs[0].Sub[0].Op == syntax.OpAnyCharNotNL) {
		subs = subs[1:]
	}
	return len(subs) == 0 || len(subs) == 1 && subs[0].Op == syntax.OpEmptyMatch
}

// literalRegex returns the one string re matches if it is ^literal$.
func literalRegex(re *regexp.Regexp) (string, bool) {
	t := parseSimple(re)
	if t == nil || t.Op != syntax.OpConcat || len(t.Sub) < 2 {
		return "", false
	}
	if t.Sub[0].Op != syntax.OpBeginText || t.Sub[len(t.Sub)-1].Op != syntax.OpEndText {
		return "", false
	}
	var b strings.Builder
	for _, s := range t.Sub[1 : len(t.Sub)-1] {
		if s.Op != syntax.OpLiteral || s.Flags&syntax.FoldCase != 0 {
			return "", false
		}
		b.WriteString(string(s.Rune))
	}
	return b.String(), true
}

// witnessPaths are the candidate witnesses of a set of routes: each
// regexp's literal prefix, and each prefix or exact path, each also with
// "x" and "/x" appended.
func witnessPaths(cands []*RouteCandidate) []string {
	var out []string
	add := func(s string) {
		if s == "" || s[0] != '/' {
			return
		}
		out = append(out, s, s+"x", strings.TrimSuffix(s, "/")+"/x")
	}
	for _, c := range cands {
		if c.Route.Err != nil {
			continue
		}
		if c.Route.Loc.Kind == LocationRegex {
			p, _ := c.Route.Loc.re.LiteralPrefix()
			add(p)
			if s, ok := literalRegex(c.Route.Loc.re); ok {
				add(s)
			}
			continue
		}
		add(c.Route.Loc.Path)
	}
	return out
}

// SamplePaths are a few request paths that show how the route r matches:
// "/" and the witness paths of r, at most n.
func SamplePaths(r *HostRoute, n int) []string {
	out := []string{"/"}
	if r.Err == nil {
		for _, p := range witnessPaths([]*RouteCandidate{{Route: r}}) {
			if len(out) >= n {
				break
			}
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

func witness(cands []*RouteCandidate, a, b *HostRoute) (string, bool) {
	for _, s := range witnessPaths(cands) {
		_, okA := a.Match(s)
		_, okB := b.Match(s)
		if okA && okB {
			return s, true
		}
	}
	return "", false
}

// blockedByNoRegex reports a ^~ prefix that is the longest prefix for a
// witness path the regexp r matches, so r is never tried there.
func blockedByNoRegex(r *RouteCandidate, prefixes []*RouteCandidate) (*RouteCandidate, string, bool) {
	lit, _ := r.Route.Loc.re.LiteralPrefix()
	if !strings.HasPrefix(r.Route.Loc.Path, "^") || lit == "" {
		return nil, "", false
	}
	for _, s := range witnessPaths([]*RouteCandidate{r}) {
		if _, ok := r.Route.Match(s); !ok {
			continue
		}
		var best *RouteCandidate
		for _, c := range prefixes {
			if _, ok := c.Route.Match(s); ok && (best == nil || len(c.Route.Loc.Path) > len(best.Route.Loc.Path)) {
				best = c
			}
		}
		if best != nil && best.Route.Loc.Kind == LocationPrefixNoRegex {
			return best, s, true
		}
	}
	return nil, "", false
}

// RouteSettings are the settings of a Host that route selection reads.
type RouteSettings struct {
	Location       string
	PathTemplate   string
	SubtreeExclude []string
	Priority       int
	Subtree        bool
}

// RouteSettings returns the route settings of s, read under its lock.
func (s *Host) RouteSettings() RouteSettings {
	s.RLock()
	defer s.RUnlock()
	return RouteSettings{Location: s.Location, PathTemplate: s.PathTemplate, SubtreeExclude: s.SubtreeExclude,
		Priority: int(s.Priority), Subtree: s.Subtree}
}

// HostMatch is the entry that serves a request and how its route matched.
type HostMatch struct {
	Host  *Host
	Route *HostRoute
	Match LocationMatch
}

// RewritePath returns the path the request is sent on with, false if the
// entry has no PathTemplate.
func (m HostMatch) RewritePath() (string, bool) {
	if m.Route == nil {
		return "", false
	}
	return m.Route.Rewrite(m.Match)
}

// MigrateHost converts a host entry h read from the stored JSON raw,
// written by an earlier release, to the current settings; the store and
// configuration imports call it, and the store writes converted entries back:
//   - a wildcard entry stored before Subtree existed (no Subtree key)
//     applied its routes to the hosts below it, and keeps doing so;
//   - a PathRewrite key holds the path_rewrite of releases up to 0.35.6,
//     converted with LegacyPathTemplate.
func MigrateHost(raw []byte, h *Host) error {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return err
	}
	if _, ok := keys["Subtree"]; !ok && strings.HasPrefix(h.Host, "*") {
		h.Subtree, h.migrated = true, true
	}
	if old, ok := keys["PathRewrite"]; ok {
		var v string
		if err := json.Unmarshal(old, &v); err != nil {
			return err
		}
		h.PathTemplate, h.migrated = LegacyPathTemplate(h.Location, v), true
	}
	return nil
}

// Migrated reports whether MigrateHost changed h.
func (s *Host) Migrated() bool { return s.migrated }
