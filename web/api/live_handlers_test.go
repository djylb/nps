package api

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/djylb/nps/lib/model"

	webservice "github.com/djylb/nps/web/service"
)

type liveContext struct {
	rateResponseContext
	actor  *Actor
	status int
}

func (c *liveContext) Actor() *Actor                    { return c.actor }
func (c *liveContext) SetResponseHeader(string, string) {}
func (c *liveContext) RespondJSON(status int, v any)    { c.status = status; c.response = v }

type liveClients struct {
	webservice.ClientService
	clients map[int]*model.Client
}

func (s liveClients) Get(id int) (*model.Client, error) {
	c, ok := s.clients[id]
	if !ok {
		return nil, errors.New("missing")
	}
	return c, nil
}

type liveIndex struct {
	webservice.IndexService
	tunnels map[int]*model.Tunnel
	hosts   map[int]*model.Host
}

func (s liveIndex) GetTunnel(id int) (*model.Tunnel, error) {
	v, ok := s.tunnels[id]
	if !ok {
		return nil, errors.New("missing")
	}
	return v, nil
}
func (s liveIndex) GetHost(id int) (*model.Host, error) {
	v, ok := s.hosts[id]
	if !ok {
		return nil, errors.New("missing")
	}
	return v, nil
}
func TestLiveStatusFieldsAndOwnership(t *testing.T) {
	owner := &model.Client{Id: 1, VerifyKey: "secret", Flow: &model.Flow{InletFlow: 123, ExportFlow: 456}, Status: true}
	other := &model.Client{Id: 2, Flow: &model.Flow{}}
	virtual := &model.Client{Id: -1, Flow: &model.Flow{}}
	app := &App{Services: webservice.Services{Authz: webservice.DefaultAuthorizationService{}, Clients: liveClients{clients: map[int]*model.Client{1: owner, 2: other, -1: virtual}}, Index: liveIndex{tunnels: map[int]*model.Tunnel{10: {Id: 10, Client: owner, Flow: owner.Flow}, 20: {Id: 20, Client: other}}, hosts: map[int]*model.Host{10: {Id: 10, Client: owner, Flow: owner.Flow}, 20: {Id: 20, Client: other}}}}}
	for _, kind := range []string{"client", "tunnel", "host"} {
		ids := []int{10, 20, 99}
		if kind == "client" {
			ids = []int{1, 2, -1, 99}
		}
		var items []map[string]any
		for _, id := range ids {
			items = append(items, map[string]any{"id": id, "fields": []string{"Flow.InletFlow"}})
		}
		raw, _ := json.Marshal(items)
		for _, admin := range []bool{false, true} {
			actor := UserActor("user", []int{1})
			want := 1
			if admin {
				actor = AdminActorWithFallback("admin", "admin")
				want = 2
				if kind == "client" {
					want = 3
				}
			}
			c := &liveContext{actor: actor, values: map[string]string{"resource": kind, "items": string(raw)}}
			app.LiveStatus(c)
			if c.status != 200 {
				t.Fatalf("%s admin=%v: %d %+v", kind, admin, c.status, c.response)
			}
			rows := c.response.(map[string]any)["rows"].([]map[string]any)
			if len(rows) != want {
				t.Fatalf("%s admin=%v: %+v", kind, admin, rows)
			}
			for _, row := range rows {
				if len(row) != 2 {
					t.Fatalf("unrequested fields: %+v", row)
				}
			}
			encoded, _ := json.Marshal(c.response)
			if strings.Contains(string(encoded), "secret") {
				t.Fatal("credential leaked")
			}
		}
	}

	c := &liveContext{actor: AdminActorWithFallback("admin", "admin"), values: map[string]string{"resource": "client", "items": `[{"id":1,"fields":["TotalFlow"]},{"id":2,"fields":["NowConn"]}]`, "global": "In"}}
	app.LiveStatus(c)
	if c.status != 200 {
		t.Fatalf("derived request: %+v", c.response)
	}
	payload := c.response.(map[string]any)
	rows := payload["rows"].([]map[string]any)
	if len(rows[0]) != 2 || rows[0]["TotalFlow"] != int64(579) || len(rows[1]) != 2 {
		t.Fatalf("per-row fields not respected: %+v", rows)
	}
	if len(payload["traffic"].(map[string]int64)) != 1 {
		t.Fatal("unrequested global fields returned")
	}
	for _, tc := range []struct {
		resource, items, global string
		actor                   *Actor
		want                    int
	}{
		{"client", `[{"id":1,"fields":["VerifyKey"]}]`, "", UserActor("u", []int{1}), 400},
		{"client", `[{"id":1,"fields":["Status"]}]`, "In", UserActor("u", []int{1}), 403},
		{"client", `[{"id":1,"fields":["Status"]}]`, "", AnonymousActor(), 403},
		{"client", `[{"id":1,"fields":["Status"]},{"id":1,"fields":["Status"]}]`, "", UserActor("u", []int{1}), 400},
		{"client", `[]`, "VerifyKey", AdminActorWithFallback("admin", "admin"), 400},
	} {
		c := &liveContext{actor: tc.actor, values: map[string]string{"resource": tc.resource, "items": tc.items, "global": tc.global}}
		app.LiveStatus(c)
		if c.status != tc.want {
			t.Fatalf("got %d want %d: %+v", c.status, tc.want, tc)
		}
	}
}

// liveRuntime stands for the bridge: it reports a reconnected npc.
type liveRuntime struct{ webservice.Runtime }

func (liveRuntime) ClientConnected(int) bool         { return true }
func (liveRuntime) ClientLink(int) *model.ClientLink { return &model.ClientLink{Pipes: "tls"} }
func (liveRuntime) RefreshClientState(c *model.Client) {
	c.Version, c.Mode, c.Addr, c.LocalAddr, c.InstallID, c.CanUpdate = "0.35.7", "wss", "203.0.113.7", "10.0.0.2", "0b8f2c1e-5d3a-4c7b-9e21-6f4a8d0c3b57", true
}

// A reconnect changes the version, carrier and addresses of a client; the
// live status reads them as the bridge knows them now, for clients only.
func TestLiveStatusClientConnectionFields(t *testing.T) {
	client := &model.Client{Id: 1, Version: "0.35.6", Mode: "tcp", Flow: &model.Flow{}, Status: true}
	app := &App{Services: webservice.Services{Authz: webservice.DefaultAuthorizationService{}, Runtime: liveRuntime{},
		Clients: liveClients{clients: map[int]*model.Client{1: client}},
		Index:   liveIndex{tunnels: map[int]*model.Tunnel{10: {Id: 10, Client: client, Flow: client.Flow}}}}}
	c := &liveContext{actor: AdminActorWithFallback("admin", "admin"), values: map[string]string{"resource": "client",
		"items": `[{"id":1,"fields":["Version","CanUpdate","Mode","Addr","LocalAddr","InstallID"]}]`}}
	app.LiveStatus(c)
	if c.status != 200 {
		t.Fatalf("status %d: %+v", c.status, c.response)
	}
	row := c.response.(map[string]any)["rows"].([]map[string]any)[0]
	if row["Version"] != "0.35.7" || row["CanUpdate"] != true || row["Mode"] != "wss" || row["Addr"] != "203.0.113.7" || row["LocalAddr"] != "10.0.0.2" || row["InstallID"] != "0b8f2c1e-5d3a-4c7b-9e21-6f4a8d0c3b57" {
		t.Fatalf("connection fields: %+v", row)
	}
	c = &liveContext{actor: AdminActorWithFallback("admin", "admin"), values: map[string]string{"resource": "tunnel", "items": `[{"id":10,"fields":["Mode"]}]`}}
	app.LiveStatus(c)
	if c.status != 400 {
		t.Fatalf("a tunnel's Mode is its own, not live: %d", c.status)
	}
}

// An opened client detail asks for every live field of the client at once;
// that is one request, answered, not refused for its size.
func TestLiveStatusAcceptsEveryClientField(t *testing.T) {
	client := &model.Client{Id: 1, Flow: &model.Flow{}, Status: true}
	app := &App{Services: webservice.Services{Authz: webservice.DefaultAuthorizationService{}, Runtime: liveRuntime{},
		Clients: liveClients{clients: map[int]*model.Client{1: client}}}}
	fields := []string{"Version", "CanUpdate", "Speed", "TotalFlow", "Status", "IsConnect", "LastOnlineTime", "Addr", "LocalAddr",
		"Link.Pipes", "Link.InjectRejects", "Link.DatagramDrops", "NowConn", "Link.PipeList", "ConnectionHistory", "Mode", "UploadRate", "DownloadRate",
		"Flow.InletFlow", "Flow.ExportFlow", "ActualFlow", "FlowRemain"}
	items, _ := json.Marshal([]map[string]any{{"id": 1, "fields": fields}})
	c := &liveContext{actor: AdminActorWithFallback("admin", "admin"), values: map[string]string{"resource": "client", "items": string(items)}}
	app.LiveStatus(c)
	if c.status != 200 {
		t.Fatalf("%d fields: status %d %+v", len(fields), c.status, c.response)
	}
}
