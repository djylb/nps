package file

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/djylb/nps/lib/model"
	"github.com/djylb/nps/lib/netaddr"
)

// compileRoute compiles the route of h into the routes index, logging once a
// stored setting that does not compile: such an entry never matches.
func (s *JsonDb) compileRoute(h *model.Host) *model.HostRoute {
	rs := h.RouteSettings()
	r := model.CompileHostRoute(rs.Location, rs.PathTemplate)
	if r.Err != nil {
		log.Warn("host route invalid, the entry never matches", "host", h.Id, "domain", h.Host, "err", r.Err)
	}
	s.routes.Store(h.Id, r)
	return r
}

// hostRoute returns the compiled route of h, compiling it again if its
// settings changed since.
func (s *JsonDb) hostRoute(h *model.Host) *model.HostRoute {
	if v, ok := s.routes.Load(h.Id); ok {
		r := v.(*model.HostRoute)
		rs := h.RouteSettings()
		if r.Compiled(rs.Location, rs.PathTemplate) {
			return r
		}
	}
	return s.compileRoute(h)
}

// records returns the entries whose host pattern takes the lower-case name
// host, all entries if host is "".
func (s *DbUtils) records(host string) []model.RouteRecord {
	var out []model.RouteRecord
	add := func(v *model.Host) { out = append(out, model.RecordOf(v, s.JsonDb.hostRoute(v))) }
	if host == "" || strings.HasPrefix(host, "*") {
		s.JsonDb.Hosts.Range(func(_, value any) bool {
			add(value.(*model.Host))
			return true
		})
		return out
	}
	for _, id := range s.JsonDb.hostIndex.Lookup(host) {
		if value, ok := s.JsonDb.Hosts.Load(id); ok {
			add(value.(*model.Host))
		}
	}
	return out
}

// MatchRequest finds the entry that serves r for the host name host. Routes
// match the decoded, normalized path of r (see model.NormalizeRequestPath).
func (s *DbUtils) MatchRequest(host string, r *http.Request) (model.HostMatch, error) {
	sel := s.MatchHost(host, r.URL.Scheme, r.URL.Path, false)
	if sel.Winner == nil {
		return model.HostMatch{}, errors.New("the host could not be parsed")
	}
	return model.HostMatch{Host: sel.Winner.Host, Route: sel.Winner.Route, Match: sel.Match}, nil
}

// MatchHost runs model.SelectHost for host, scheme ("" for any) and the
// decoded path p.
func (s *DbUtils) MatchHost(host, scheme, p string, explain bool) model.HostSelection {
	host = model.NormalizeHostName(netaddr.Host(host))
	return model.SelectHost(s.records(host), host, scheme, model.NormalizeRequestPath(p), explain)
}

// IsHostExist reports whether another entry has the route key of h: the
// same host name (case and a trailing dot ignored), an overlapping scheme
// and the same Location (see model.RouteKey). It is the one duplicate check.
func (s *DbUtils) IsHostExist(h *model.Host) bool {
	if h.Location == "" {
		h.Location = "/"
	}
	key := routeKey(h.Host, h.Location)
	var exist bool
	s.JsonDb.Hosts.Range(func(_, value any) bool {
		v := value.(*model.Host)
		if v.Id == h.Id || !model.SchemesOverlap(v.Scheme, h.Scheme) {
			return true
		}
		exist = routeKey(v.Host, v.RouteSettings().Location) == key
		return !exist
	})
	return exist
}

// routeKey is model.RouteKey, or the raw strings for a Location that does
// not parse.
func routeKey(host, location string) string {
	if k, ok := model.RouteKey(host, location); ok {
		return k
	}
	return model.NormalizeHostName(host) + " ?" + location
}

// RouteView is the effective order of an entry in the effective table of
// its own site, for the web.
type RouteView struct {
	Kind     string               `json:"location_kind"`
	Warnings []model.RouteWarning `json:"route_warnings,omitempty"`
	Inheritance
	// Rank is the place in the order shown (see OrderTable).
	Rank int `json:"effective_rank"`
	// RegexRank is the place among the regexps, 0 for other kinds.
	RegexRank int `json:"regex_rank,omitempty"`
	// InheritedBy counts the more specific stored sites whose effective
	// table holds this subtree entry: len(Inheritance.Hosts).
	InheritedBy int `json:"inherited_by,omitempty"`
}

// Inheritance is where a subtree entry goes among the stored sites below its
// own: the sites whose effective table holds it, those where an entry of
// the same key replaces it, and those its SubtreeExclude leaves out.
type Inheritance struct {
	Hosts      []string `json:"inherited_hosts,omitempty"`
	Overridden []string `json:"overriding_hosts,omitempty"`
	Excluded   []string `json:"excluded_hosts,omitempty"`
}

// inheritance returns the Inheritance of the entry id of the site own among
// the sites of all, read from their effective tables.
func inheritance(all []model.RouteRecord, id int, own string) Inheritance {
	var in Inheritance
	var patterns []string
	for _, r := range all {
		if r.Pattern != own && covers(own, r.Pattern) && !slices.Contains(patterns, r.Pattern) {
			patterns = append(patterns, r.Pattern)
		}
	}
	slices.Sort(patterns)
	has := func(list []*model.RouteCandidate) bool {
		return slices.ContainsFunc(list, func(c *model.RouteCandidate) bool { return c.Id == id && c.Rank > 0 })
	}
	for _, p := range patterns {
		sel := model.EffectiveTable(all, p, "")
		switch {
		case has(sel.Table):
			in.Hosts = append(in.Hosts, p)
		case has(sel.Overridden):
			in.Overridden = append(in.Overridden, p)
		case has(sel.Excluded):
			in.Excluded = append(in.Excluded, p)
		}
	}
	return in
}

func displayClass(k model.LocationKind) int {
	switch k {
	case model.LocationExact:
		return 0
	case model.LocationPrefixNoRegex:
		return 1
	case model.LocationRegex:
		return 2
	case model.LocationPrefix:
		return 3
	}
	return 3
}

// OrderTable sorts an effective table in the order the web shows: exact
// paths, ^~ prefixes, regexps in the order tried, prefixes from the longest;
// entries that do not compile last. It is a linear view of the selection,
// not the selection itself: the hit tester is the authority.
func OrderTable(g []*model.RouteCandidate) {
	slices.SortFunc(g, func(a, b *model.RouteCandidate) int {
		if a.Route.Err != nil || b.Route.Err != nil {
			switch {
			case a.Route.Err == nil:
				return -1
			case b.Route.Err == nil:
				return 1
			}
			return a.Id - b.Id
		}
		if ca, cb := displayClass(a.Route.Loc.Kind), displayClass(b.Route.Loc.Kind); ca != cb {
			return ca - cb
		}
		switch a.Route.Loc.Kind {
		case model.LocationRegex:
			return model.RegexOrder(a, b)
		case model.LocationExact:
			if c := strings.Compare(a.Route.Loc.Path, b.Route.Loc.Path); c != 0 {
				return c
			}
		default:
			if d := len(b.Route.Loc.Path) - len(a.Route.Loc.Path); d != 0 {
				return d
			}
		}
		if a.Rank != b.Rank {
			return a.Rank - b.Rank
		}
		return a.Id - b.Id
	})
}

// SiteTable returns the ordered effective table of the site or host name
// name for any scheme, with the warnings of its entries.
func (s *DbUtils) SiteTable(name string) (model.HostSelection, map[int][]model.RouteWarning) {
	name = model.NormalizeHostName(netaddr.Host(name))
	sel := model.EffectiveTable(s.records(""), name, "")
	OrderTable(sel.Table)
	warn := make(map[int][]model.RouteWarning)
	for _, w := range model.RouteWarnings(sel.Table) {
		warn[w.Id] = append(warn[w.Id], w)
	}
	return sel, warn
}

// RouteViews returns the RouteView of each entry of hosts, by id.
func (s *DbUtils) RouteViews(hosts []*model.Host) map[int]RouteView {
	out := make(map[int]RouteView, len(hosts))
	all := s.records("")
	done := map[string]bool{}
	for _, h := range hosts {
		if h == nil {
			continue
		}
		name := model.NormalizeHostName(h.Host)
		if done[name] {
			continue
		}
		done[name] = true
		sel := model.EffectiveTable(all, name, "")
		OrderTable(sel.Table)
		warn := make(map[int][]model.RouteWarning)
		for _, w := range model.RouteWarnings(sel.Table) {
			warn[w.Id] = append(warn[w.Id], w)
		}
		k := 0
		for i, c := range sel.Table {
			if c.Route.Err == nil && c.Route.Loc.Kind == model.LocationRegex {
				k++
			}
			if c.Rank != 0 {
				continue
			}
			v := RouteView{Kind: c.Route.Loc.Kind.String(), Rank: i + 1, Warnings: warn[c.Id]}
			if c.Route.Err != nil {
				v.Kind = "invalid"
			} else if c.Route.Loc.Kind == model.LocationRegex {
				v.RegexRank = k
			}
			out[c.Id] = v
		}
		for _, c := range sel.Overridden {
			if c.Rank == 0 {
				out[c.Id] = RouteView{Kind: "duplicate"}
			}
		}
	}
	// subtree entries: the more specific stored sites they reach
	for _, h := range hosts {
		if h == nil || !h.RouteSettings().Subtree {
			continue
		}
		v := out[h.Id]
		v.Inheritance = inheritance(all, h.Id, model.NormalizeHostName(h.Host))
		v.InheritedBy = len(v.Hosts)
		out[h.Id] = v
	}
	return out
}

// covers reports whether the wildcard pattern w covers the pattern p.
func covers(w, p string) bool {
	suffix, ok := strings.CutPrefix(w, "*")
	return ok && strings.HasSuffix(strings.TrimPrefix(p, "*"), suffix) && len(strings.TrimPrefix(p, "*")) >= len(suffix)
}

// MoveRegex moves the regexp entry id one place earlier (up) or later among
// the regexps of its own site, rewriting their priorities to 10, 20, ...
// from the last; only changed entries are written.
func (s *DbUtils) MoveRegex(id int, up bool) error {
	h, err := s.GetHostById(id)
	if err != nil {
		return err
	}
	name := model.NormalizeHostName(h.Host)
	var regexes []*model.RouteCandidate
	for _, r := range s.records("") {
		if r.Pattern == name && r.Route.Err == nil && r.Route.Loc.Kind == model.LocationRegex {
			regexes = append(regexes, &model.RouteCandidate{Host: r.Host, Route: r.Route, Id: r.Id, Priority: r.Priority})
		}
	}
	slices.SortFunc(regexes, model.RegexOrder)
	at := slices.IndexFunc(regexes, func(c *model.RouteCandidate) bool { return c.Id == id })
	if at < 0 {
		return model.ErrNotRegexLocation
	}
	to := at + 1
	if up {
		to = at - 1
	}
	if to < 0 || to >= len(regexes) {
		return nil
	}
	regexes[at], regexes[to] = regexes[to], regexes[at]
	var changed []*model.Host
	for i, c := range regexes {
		prio := (len(regexes) - i) * 10
		if c.Priority != prio {
			c.Host.Modify(func(h *model.Host) { h.Priority = int32(prio) })
			changed = append(changed, c.Host)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	err = s.JsonDb.StoreHostToJsonFile()
	for _, h := range changed {
		s.HostChanged(h)
	}
	return err
}

// PreviewSample is how the request path Path of a preview is served.
type PreviewSample struct {
	Path string
	Sel  model.HostSelection
	// Matches reports whether the draft's Location matches Path at all.
	Matches bool
}

// HostPreview is how a draft entry would fare among the stored ones, for the
// forms. It runs the selection the proxy runs, on the stored entries with
// the draft in place of the stored entry of its id.
type HostPreview struct {
	// Draft is the draft in Site.Table, nil if an entry of the same key
	// leaves it out.
	Draft *model.RouteCandidate
	// Moves holds, by the id of a regexp of the same site that a warning
	// names, how many places up MoveRegex must move the draft to pass it.
	Moves    map[int]int
	Samples  []PreviewSample
	Warnings []model.RouteWarning
	Site     model.HostSelection
	Inheritance
	// Place is the 1-based place of the draft in Site.Table, as OrderTable
	// sorts it; 0 if it is not there.
	Place int
	// Duplicate reports that another entry has the draft's route key (see
	// IsHostExist): saving it fails.
	Duplicate bool
}

// PreviewHost previews the normalized entry draft (see
// model.NormalizeHostRoute) for the request paths samples, model.SamplePaths
// of the draft if none, on the https side unless the draft is http only. A
// draft without an id takes the next one.
func (s *DbUtils) PreviewHost(draft *model.Host, samples []string) HostPreview {
	all := s.records("")
	id := draft.Id
	if id == 0 {
		for _, r := range all {
			id = max(id, r.Id)
		}
		id++
	}
	draft.Id = id
	rs := draft.RouteSettings()
	route := model.CompileHostRoute(rs.Location, rs.PathTemplate)
	all = slices.DeleteFunc(all, func(r model.RouteRecord) bool { return r.Id == id })
	rec := model.RecordOf(draft, route)
	rec.Closed = false
	all = append(all, rec)
	name := rec.Pattern

	scheme := "https"
	if draft.Scheme == "http" {
		scheme = "http"
	}
	p := HostPreview{Duplicate: s.IsHostExist(draft)}
	// the table of the side the samples take: entries of one key on the
	// two sides are no duplicates
	p.Site = model.EffectiveTable(all, name, scheme)
	OrderTable(p.Site.Table)
	for i, c := range p.Site.Table {
		if c.Id == id {
			p.Draft, p.Place = c, i+1
		}
	}
	var regexes []*model.RouteCandidate
	for _, c := range p.Site.Table {
		if c.Rank == 0 && c.Route.Err == nil && c.Route.Loc.Kind == model.LocationRegex {
			regexes = append(regexes, c)
		}
	}
	slices.SortFunc(regexes, model.RegexOrder)
	at := func(id int) int {
		return slices.IndexFunc(regexes, func(c *model.RouteCandidate) bool { return c.Id == id })
	}
	for _, w := range model.RouteWarnings(p.Site.Table) {
		if w.Id != id && w.Other != id {
			continue
		}
		p.Warnings = append(p.Warnings, w)
		if w.Id == id && w.Reason != "blocked_by_noregex" {
			if from, to := at(id), at(w.Other); from > to && to >= 0 {
				if p.Moves == nil {
					p.Moves = map[int]int{}
				}
				p.Moves[w.Other] = from - to
			}
		}
	}
	if rs.Subtree {
		p.Inheritance = inheritance(all, id, name)
	}

	if len(samples) == 0 {
		samples = model.SamplePaths(route, 4)
	}
	for _, raw := range samples {
		path := model.NormalizeRequestPath(raw)
		_, ok := route.Match(path)
		p.Samples = append(p.Samples, PreviewSample{Path: raw, Matches: ok, Sel: model.SelectHost(all, name, scheme, path, false)})
	}
	return p
}

// ExcludeFromSubtree adds the host name or pattern host to the
// SubtreeExclude of the subtree entry id, or removes it if exclude is false.
func (s *DbUtils) ExcludeFromSubtree(id int, host string, exclude bool) error {
	h, err := s.GetHostById(id)
	if err != nil {
		return err
	}
	name := model.NormalizeHostName(host)
	rs := h.RouteSettings()
	list := slices.DeleteFunc(slices.Clone(rs.SubtreeExclude), func(p string) bool { return p == name })
	if exclude {
		list = append(list, name)
	}
	h.RLock()
	probe := &model.Host{Host: h.Host, Location: rs.Location, PathTemplate: rs.PathTemplate, Priority: int32(rs.Priority),
		Subtree: rs.Subtree, SubtreeExclude: list}
	h.RUnlock()
	if err := model.NormalizeHostRoute(probe); err != nil {
		return err
	}
	h.Modify(func(h *model.Host) { h.SubtreeExclude = probe.SubtreeExclude })
	err = s.JsonDb.StoreHostToJsonFile()
	s.HostChanged(h)
	return err
}
