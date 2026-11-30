package api

import (
	"net/url"
	"strings"

	"github.com/djylb/nps/lib/file"
	"github.com/djylb/nps/lib/model"
)

// withRouteViews adds to rows their place in the effective order of their
// site.
func (a *App) withRouteViews(rows []*hostRateRow) []*hostRateRow {
	if a.Services.Routes == nil || len(rows) == 0 {
		return rows
	}
	hosts := make([]*model.Host, 0, len(rows))
	for _, r := range rows {
		if r != nil {
			hosts = append(hosts, r.Host)
		}
	}
	views := a.Services.Routes.RouteViews(hosts)
	for _, r := range rows {
		if r == nil {
			continue
		}
		if v, ok := views[r.Id]; ok {
			r.RouteView = &v
		}
	}
	return rows
}

// routeEntry is an entry of an effective table as the hit tester shows it.
// Entries of other clients are shown without their settings to a client.
type routeEntry struct {
	Outcome  model.RouteOutcome `json:"outcome,omitempty"`
	Pattern  string             `json:"pattern"`
	Location string             `json:"location"`
	Kind     string             `json:"location_kind"`
	Target   string             `json:"target,omitempty"`
	// ExcludedBy is the SubtreeExclude item that leaves an excluded entry
	// out.
	ExcludedBy string               `json:"excluded_by,omitempty"`
	Warnings   []model.RouteWarning `json:"route_warnings,omitempty"`
	ID         int                  `json:"id"`
	Rank       int                  `json:"rank"`
	Priority   int                  `json:"priority,omitempty"`
	Inherited  bool                 `json:"inherited,omitempty"`
}

// hostMatchResult answers the hit tester.
type hostMatchResult struct {
	Winner     *routeEntry        `json:"winner,omitempty"`
	Primary    string             `json:"primary"`
	Rewritten  string             `json:"rewritten,omitempty"`
	Chain      []model.ChainLevel `json:"chain"`
	Table      []routeEntry       `json:"table"`
	Overridden []routeEntry       `json:"overridden,omitempty"`
	Excluded   []routeEntry       `json:"excluded,omitempty"`
	Candidates []routeEntry       `json:"candidates,omitempty"`
	Captures   []string           `json:"captures,omitempty"`
}

func entryOf(c *model.RouteCandidate, clientID int, warnings []model.RouteWarning) routeEntry {
	e := routeEntry{Pattern: c.Pattern, Rank: c.Rank, Inherited: c.Rank > 0}
	if clientID > 0 && (c.Host.Client == nil || c.Host.Client.Id != clientID) {
		e.Kind = "other"
		return e
	}
	e.ID, e.Priority, e.Warnings = c.Id, c.Priority, warnings
	e.Kind = c.Route.Loc.Kind.String()
	e.Location = c.Route.Loc.String()
	if t := c.Host.View().Target; t != nil {
		e.Target = t.TargetStr
	}
	if c.Route.Err != nil {
		e.Kind, e.Location = "invalid", c.Host.RouteSettings().Location
	}
	return e
}

// HostMatch is the hit tester: the effective order of the site of host and,
// if path is given, the entry that serves host, scheme and path, with why
// each other entry lost. It calls what the proxy calls.
func (a *App) HostMatch(c Context) {
	routes := a.Services.Routes
	host := strings.TrimSpace(requestString(c, "host"))
	if routes == nil || host == "" {
		respondCode(c, 0)
		return
	}
	clientID := requestIntValue(c, "client_id")
	var res hostMatchResult
	table, warnings := routes.SiteTable(host)
	res.Primary, res.Chain = table.Primary, table.Chain
	for _, e := range table.Table {
		res.Table = append(res.Table, entryOf(e, clientID, warnings[e.Id]))
	}
	for _, e := range table.Overridden {
		res.Overridden = append(res.Overridden, entryOf(e, clientID, nil))
	}
	name := model.NormalizeHostName(host)
	for _, e := range table.Excluded {
		r := entryOf(e, clientID, nil)
		r.ExcludedBy, _ = model.SubtreeExcluded(e.Host.RouteSettings().SubtreeExclude, name)
		res.Excluded = append(res.Excluded, r)
	}
	if p := strings.TrimSpace(requestString(c, "path")); p != "" {
		if u, err := url.Parse(p); err == nil {
			p = u.Path
		}
		scheme := requestString(c, "scheme")
		if scheme != "https" {
			scheme = "http"
		}
		sel := routes.MatchHost(host, scheme, p, true)
		res.Primary, res.Chain = sel.Primary, sel.Chain
		for i, e := range sel.Table {
			r := entryOf(e, clientID, nil)
			r.Outcome = sel.Outcomes[i]
			res.Candidates = append(res.Candidates, r)
		}
		if w := sel.Winner; w != nil {
			r := entryOf(w, clientID, nil)
			res.Winner = &r
			if r.ID != 0 {
				res.Captures = sel.Match.Captures()
				res.Rewritten, _ = model.HostMatch{Host: w.Host, Route: w.Route, Match: sel.Match}.RewritePath()
			}
		}
	}
	respondCodeData(c, 1, res)
}

// HostMove moves a regular expression entry one place up or down among the
// regular expressions of its site.
func (a *App) HostMove(c Context) {
	if a.Services.Routes == nil {
		ajax(c, "modified fail", 0)
		return
	}
	if err := a.Services.Routes.MoveRegex(requestIntValue(c, "id"), requestString(c, "dir") == "up"); err != nil {
		ajax(c, err.Error(), 0)
		return
	}
	ajax(c, "modified success", 1)
}

// routeWarning is the reply key of a saved entry that a provable overlap
// leaves unreachable or ordered by id only, "" if none.
func (a *App) routeWarning(id int) string {
	if a.Services.Routes == nil {
		return ""
	}
	h, err := a.Services.Index.GetHost(id)
	if err != nil {
		return ""
	}
	if v := a.Services.Routes.RouteViews([]*model.Host{h})[id]; len(v.Warnings) > 0 {
		return "route overlaps another entry, see the effective order"
	}
	return ""
}

// previewSample is how a sample path of a draft entry is served.
type previewSample struct {
	Winner    *routeEntry `json:"winner,omitempty"`
	Path      string      `json:"path"`
	Rewritten string      `json:"rewritten,omitempty"`
	// Captures and Own are the draft's own match of the path, whatever entry
	// serves it: the values of its capture groups and the path its
	// path_rewrite makes of it, for the rewrite editor.
	Captures []string `json:"captures,omitempty"`
	Own      string   `json:"own_rewritten,omitempty"`
	Matches  bool     `json:"matches"`
	Won      bool     `json:"won"`
}

// previewWarning is a provable overlap of a draft entry with another one.
type previewWarning struct {
	Entry *routeEntry `json:"entry,omitempty"`
	model.RouteWarning
	// Moves is how many places hostmove must move the saved draft up to
	// pass the other entry, 0 if moving does not help.
	Moves int `json:"moves,omitempty"`
	// Loses reports that the draft is the entry the overlap leaves
	// unreachable, not the other one.
	Loses bool `json:"loses"`
}

// hostPreviewResult answers hostpreview.
type hostPreviewResult struct {
	Error    string `json:"error,omitempty"`
	Pattern  string `json:"pattern,omitempty"`
	Location string `json:"location,omitempty"`
	Kind     string `json:"location_kind,omitempty"`
	// Groups names the capture groups $1, $2, ... of a regex location, ""
	// for an unnamed one.
	Groups   []string         `json:"groups,omitempty"`
	Samples  []previewSample  `json:"samples,omitempty"`
	Warnings []previewWarning `json:"warnings,omitempty"`
	file.Inheritance
	Place     int  `json:"place,omitempty"`
	Total     int  `json:"total"`
	Duplicate bool `json:"duplicate,omitempty"`
}

// HostPreview previews the entry of the add or edit form in the request:
// where it would stand in its site, how each sample path would be served
// and, for a subtree entry, which stored sites it would reach. It runs the
// proxy's selection on the stored entries with the draft in place of the
// entry id; nothing is saved. An invalid draft is answered with error, the
// message saving it would give.
func (a *App) HostPreview(c Context) {
	routes := a.Services.Routes
	if routes == nil {
		respondCode(c, 0)
		return
	}
	draft := new(model.Host)
	requestSettings(c, model.HostSettings, draft)
	draft.Id = requestIntValue(c, "id")
	draft.Host = strings.TrimSpace(draft.Host)
	draft.Scheme = strings.ToLower(strings.TrimSpace(draft.Scheme))
	if draft.Scheme != "http" && draft.Scheme != "https" {
		draft.Scheme = "all"
	}
	var res hostPreviewResult
	if draft.Host == "" {
		respondCodeData(c, 1, res)
		return
	}
	if err := model.NormalizeHostRoute(draft); err != nil {
		res.Error = err.Error()
		respondCodeData(c, 1, res)
		return
	}
	clientID := 0
	if !sessionBool(c, "isAdmin") {
		clientID = requestIntValue(c, "client_id")
	}
	var samples []string
	for p := range strings.SplitSeq(requestString(c, "samples"), "\n") {
		if p = strings.TrimSpace(p); p != "" {
			if u, err := url.Parse(p); err == nil && u.Path != "" {
				p = u.Path
			}
			samples = append(samples, p)
		}
	}
	p := routes.PreviewHost(draft, samples)
	res.Pattern, res.Location, res.Place, res.Total = model.NormalizeHostName(draft.Host), draft.Location, p.Place, len(p.Site.Table)
	res.Duplicate, res.Inheritance = p.Duplicate, p.Inheritance
	if p.Draft != nil {
		res.Kind = p.Draft.Route.Loc.Kind.String()
	}
	own := model.CompileHostRoute(draft.Location, draft.PathTemplate)
	res.Groups = own.Loc.GroupNames()
	for _, s := range p.Samples {
		r := previewSample{Path: s.Path, Matches: s.Matches}
		if m, ok := own.Match(s.Path); ok {
			r.Captures = m.Captures()
			r.Own, _ = own.Rewrite(m)
		}
		if w := s.Sel.Winner; w != nil {
			r.Won = w.Id == draft.Id
			e := entryOf(w, clientID, nil)
			r.Winner = &e
			if r.Won {
				r.Rewritten, _ = model.HostMatch{Host: w.Host, Route: w.Route, Match: s.Sel.Match}.RewritePath()
			}
		}
		res.Samples = append(res.Samples, r)
	}
	byID := map[int]*model.RouteCandidate{}
	for _, c := range p.Site.Table {
		byID[c.Id] = c
	}
	for _, w := range p.Warnings {
		r := previewWarning{RouteWarning: w, Loses: w.Id == draft.Id}
		if r.Loses {
			r.Moves = p.Moves[w.Other]
		}
		other := w.Other
		if other == draft.Id {
			other = w.Id
		}
		if c := byID[other]; c != nil {
			e := entryOf(c, clientID, nil)
			r.Entry = &e
		}
		res.Warnings = append(res.Warnings, r)
	}
	respondCodeData(c, 1, res)
}

// HostExclude adds host to the SubtreeExclude of the subtree entry id
// (exclude=1), so that host no longer inherits it, or removes it.
func (a *App) HostExclude(c Context) {
	if a.Services.Routes == nil {
		ajax(c, "modified fail", 0)
		return
	}
	host := strings.TrimSpace(requestString(c, "host"))
	if err := a.Services.Routes.ExcludeFromSubtree(requestIntValue(c, "id"), host, requestBoolValue(c, "exclude")); err != nil {
		ajax(c, err.Error(), 0)
		return
	}
	ajax(c, "modified success", 1)
}
