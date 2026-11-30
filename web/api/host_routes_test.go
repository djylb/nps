package api

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/djylb/nps/lib/file"
	"github.com/djylb/nps/lib/model"
	webservice "github.com/djylb/nps/web/service"
)

// routeContext is a request with form values that records the JSON reply.
type routeContext struct {
	Context
	values map[string]string
	reply  *[]byte
}

func (c routeContext) String(k string) string     { return c.values[k] }
func (c routeContext) Int(k string, _ ...int) int { v, _ := strconv.Atoi(c.values[k]); return v }
func (c routeContext) Bool(k string, _ ...bool) bool {
	b, _ := strconv.ParseBool(c.values[k])
	return b
}
func (c routeContext) SessionValue(k string) any { return k == "isAdmin" }
func (c routeContext) RespondJSON(_ int, v any) {
	b, _ := json.Marshal(v)
	*c.reply = b
}

func routeApp(t *testing.T) (*App, *file.DbUtils) {
	t.Helper()
	db := file.New(t.TempDir())
	db.JsonDb.HostFilePath = filepath.Join(t.TempDir(), "hosts.json")
	c := &model.Client{Id: 1, Cnf: new(model.Config), Flow: new(model.Flow)}
	db.JsonDb.Clients.Store(c.Id, c)
	for _, h := range []*model.Host{
		{Id: 1, Host: "*.a.com", Location: "/static/", Subtree: true},
		{Id: 2, Host: "x.a.com", Location: "/"},
		{Id: 3, Host: "x.a.com", Location: "~ ^/r"},
	} {
		h.Scheme, h.Client, h.Flow, h.Target = "all", c, new(model.Flow), &model.Target{TargetStr: "127.0.0.1:" + strconv.Itoa(8000+h.Id)}
		if err := db.NewHost(h); err != nil {
			t.Fatal(err)
		}
	}
	return &App{Services: webservice.New(db, nil)}, db
}

func call(t *testing.T, h func(Context), values map[string]string, out any) {
	t.Helper()
	var b []byte
	h(routeContext{values: values, reply: &b})
	reflectZero(out)
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
}

// reflectZero clears *out, a pointer to a struct, so that a reply's absent
// fields read as empty.
func reflectZero(out any) {
	v := reflect.ValueOf(out).Elem()
	v.Set(reflect.Zero(v.Type()))
}

func TestHostPreviewDraft(t *testing.T) {
	app, _ := routeApp(t)
	var res struct {
		Data hostPreviewResult `json:"data"`
	}
	call(t, app.HostPreview, map[string]string{"host": "x.a.com", "scheme": "all", "location": "~ ^/(.*)", "path_rewrite": "/new/$1",
		"samples": "/r/1\n/static/a.js\nhttp://h/z?q=1"}, &res)
	d := res.Data
	if d.Error != "" || d.Kind != "regex" || d.Location != "~ ^/(.*)" || d.Pattern != "x.a.com" || d.Total != 4 || d.Place != 2 {
		t.Fatalf("%+v", d)
	}
	// #3 is tried first; the inherited prefix is no ^~, so the draft takes
	// /static/a.js; the URL's path is taken
	won := []bool{false, true, true}
	for i, s := range d.Samples {
		if s.Won != won[i] || s.Winner == nil {
			t.Errorf("%s: %+v", s.Path, s)
		}
	}
	if d.Samples[0].Winner.ID != 3 || d.Samples[0].Winner.Target != "127.0.0.1:8003" || d.Samples[2].Path != "/z" || d.Samples[2].Rewritten != "/new/z" {
		t.Errorf("samples %+v", d.Samples)
	}
	// the draft's own match is reported where another entry serves the path
	if d.Samples[0].Own != "/new/r/1" || !slices.Equal(d.Samples[0].Captures, []string{"r/1"}) || len(d.Groups) != 1 {
		t.Errorf("own match %+v groups %q", d.Samples[0], d.Groups)
	}
	if len(d.Warnings) == 0 || d.Warnings[0].Other != 3 || d.Warnings[0].Moves != 1 || d.Warnings[0].Entry == nil || d.Warnings[0].Entry.ID != 3 {
		t.Errorf("warnings %+v", d.Warnings)
	}

	call(t, app.HostPreview, map[string]string{"host": "x.a.com", "location": "~ ^/(?P<rest>.*)", "path_rewrite": "/v/${rest}", "samples": "/a"}, &res)
	if !slices.Equal(res.Data.Groups, []string{"rest"}) || res.Data.Samples[0].Own != "/v/a" {
		t.Errorf("named %+v", res.Data)
	}
	call(t, app.HostPreview, map[string]string{"host": "x.a.com", "location": "/api/", "path_rewrite": "${suffix}", "samples": "/api/x"}, &res)
	if res.Data.Groups != nil || res.Data.Samples[0].Own != "/x" {
		t.Errorf("strip %+v", res.Data)
	}
	call(t, app.HostPreview, map[string]string{"host": "x.a.com", "location": "~ ("}, &res)
	if res.Data.Error == "" {
		t.Error("invalid draft without error")
	}
	call(t, app.HostPreview, map[string]string{"host": "x.a.com", "location": "/"}, &res)
	if !res.Data.Duplicate || len(res.Data.Samples) == 0 {
		t.Errorf("duplicate %+v", res.Data)
	}
	call(t, app.HostPreview, map[string]string{"id": "1", "host": "*.a.com", "location": "/static/", "subtree": "1"}, &res)
	if !slices.Equal(res.Data.Hosts, []string{"x.a.com"}) {
		t.Errorf("reach %+v", res.Data.Inheritance)
	}
}

func TestHostExcludeAndMatch(t *testing.T) {
	app, db := routeApp(t)
	var st StatusMessageResponse
	call(t, app.HostExclude, map[string]string{"id": "1", "host": "x.a.com", "exclude": "true"}, &st)
	if st.Status != 1 {
		t.Fatalf("%+v", st)
	}
	var res struct {
		Data hostMatchResult `json:"data"`
	}
	call(t, app.HostMatch, map[string]string{"host": "x.a.com"}, &res)
	if len(res.Data.Excluded) != 1 || res.Data.Excluded[0].ID != 1 || res.Data.Excluded[0].ExcludedBy != "x.a.com" {
		t.Fatalf("excluded %+v", res.Data.Excluded)
	}
	for _, e := range res.Data.Table {
		if e.ID == 1 {
			t.Error("excluded entry still inherited")
		}
	}
	if h, _ := db.GetHostById(1); !slices.Equal(h.SubtreeExclude, []string{"x.a.com"}) {
		t.Errorf("stored %q", h.SubtreeExclude)
	}
	call(t, app.HostExclude, map[string]string{"id": "1", "host": "x.a.com", "exclude": "false"}, &st)
	call(t, app.HostMatch, map[string]string{"host": "x.a.com"}, &res)
	if st.Status != 1 || len(res.Data.Excluded) != 0 {
		t.Errorf("not re-included: %+v %+v", st, res.Data.Excluded)
	}
	call(t, app.HostExclude, map[string]string{"id": "2", "host": "y.x.a.com", "exclude": "true"}, &st)
	if st.Status != 0 {
		t.Error("exclude on an entry without subtree accepted")
	}
}
