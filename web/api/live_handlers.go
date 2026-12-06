package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/djylb/nps/lib/model"

	"github.com/djylb/nps/lib/rate"
	webservice "github.com/djylb/nps/web/service"
)

// LiveStatus accepts only explicit runtime fields, never configuration or credentials.
// Each resource is checked against the current owner, not a caller-supplied client ID.
func (a *App) LiveStatus(c Context) {
	principal := PrincipalFromActor(c.Actor())
	kind := c.String("resource")
	permission := map[string]string{"client": webservice.PermissionClientsRead, "tunnel": webservice.PermissionTunnelsRead, "host": webservice.PermissionHostsRead}[kind]
	if permission == "" {
		c.RespondJSON(400, map[string]string{"error": "invalid resource"})
		return
	}
	if a.Services.Authz.RequirePermission(principal, permission) != nil {
		c.RespondJSON(http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	allowed := map[string]bool{"Speed": true, "UploadRate": true, "DownloadRate": true, "Flow.InletFlow": true, "Flow.ExportFlow": true, "Flow.DirectIn": kind == "tunnel", "Flow.DirectOut": kind == "tunnel", "TotalFlow": true, "ActualFlow": true, "FlowRemain": true, "NowConn": true, "Client.IsConnect": kind != "client", "IsConnect": kind == "client", "Status": kind != "host", "RunStatus": kind == "tunnel", "IsClose": kind == "host", "ConnectionHistory": kind == "client", "Link.Pipes": kind == "client", "Link.PipeList": kind == "client", "Link.InjectRejects": kind == "client", "Link.DatagramDrops": kind == "client", "LastOnlineTime": kind == "client", "Version": kind == "client", "CanUpdate": kind == "client", "Mode": kind == "client", "Addr": kind == "client", "LocalAddr": kind == "client", "InstallID": kind == "client", "Platform": kind == "client"}
	type item struct {
		ID     int      `json:"id"`
		Fields []string `json:"fields"`
	}
	var items []item
	if len(c.String("items")) > 65536 || json.Unmarshal([]byte(c.String("items")), &items) != nil || len(items) > 500 {
		c.RespondJSON(400, map[string]string{"error": "invalid items"})
		return
	}
	seen := map[int]bool{}
	for _, it := range items {
		// an item names each field it wants at most once: no more than exist
		if it.ID == 0 || seen[it.ID] || len(it.Fields) == 0 || len(it.Fields) > len(allowed) {
			c.RespondJSON(400, map[string]string{"error": "invalid item"})
			return
		}
		seen[it.ID] = true
		for _, f := range it.Fields {
			if !allowed[f] {
				c.RespondJSON(400, map[string]string{"error": "invalid field"})
				return
			}
		}
	}
	wantGlobal := c.String("global") != ""
	globalFields := strings.Split(c.String("global"), ",")
	if wantGlobal {
		if len(globalFields) > 4 {
			c.RespondJSON(400, map[string]string{"error": "too many global fields"})
			return
		}
		if kind != "client" || a.Services.Authz.RequireAdmin(principal) != nil {
			c.RespondJSON(403, map[string]string{"error": "forbidden"})
			return
		}
		for _, f := range globalFields {
			if f != "In" && f != "Out" && f != "InBps" && f != "OutBps" {
				c.RespondJSON(400, map[string]string{"error": "invalid global field"})
				return
			}
		}
	}
	rows := make([]map[string]any, 0, len(items))
	rt := a.Services.Runtime
	admin := a.Services.Authz.RequireAdmin(principal) == nil
	for _, it := range items {
		id := it.ID
		var client *model.Client
		var flow *model.Flow
		var rates func() (int64, int64)
		var connections func() int32
		var enabled, closed bool
		var history *model.ConnectionHistory
		switch kind {
		case "client":
			v, err := a.Services.Clients.Get(id)
			if err != nil || v == nil {
				continue
			}
			client = v
			flow = v.Flow
			rates = v.CurrentRates
			connections = v.CurrentConnections
			enabled = v.Status
			history = v.ConnectionHistory
		case "tunnel":
			v, err := a.Services.Index.GetTunnel(id)
			if err != nil || v == nil {
				continue
			}
			client = v.Client
			flow = v.Flow
			rates = v.CurrentRates
			connections = v.CurrentConnections
			enabled = v.Status
		case "host":
			v, err := a.Services.Index.GetHost(id)
			if err != nil || v == nil {
				continue
			}
			client = v.Client
			flow = v.Flow
			rates = v.CurrentRates
			connections = v.CurrentConnections
			closed = v.IsClose
		}
		if client == nil || (!admin && a.Services.Authz.RequireClient(principal, client.Id) != nil) {
			continue
		}
		row := map[string]any{"Id": id}
		var up, down int64
		ratesRead := false
		var values model.FlowValues
		flowRead := false
		var link *model.ClientLink
		linkRead := false
		stateRead := false
		for _, f := range it.Fields {
			switch f {
			case "Speed", "UploadRate", "DownloadRate":
				if !ratesRead {
					up, down = rates()
					ratesRead = true
				}
				switch f {
				case "Speed":
					row[f] = up + down
				case "UploadRate":
					row[f] = up
				default:
					row[f] = down
				}
			case "Flow.InletFlow", "Flow.ExportFlow", "Flow.DirectIn", "Flow.DirectOut", "TotalFlow", "ActualFlow", "FlowRemain":
				if !flowRead {
					values = flow.Values()
					flowRead = true
				}
				switch f {
				case "Flow.InletFlow":
					row[f] = values.InletFlow
				case "Flow.ExportFlow":
					row[f] = values.ExportFlow
				case "Flow.DirectIn":
					row[f] = values.DirectIn
				case "Flow.DirectOut":
					row[f] = values.DirectOut
				case "TotalFlow":
					row[f] = values.InletFlow + values.ExportFlow
				case "ActualFlow":
					row[f] = (values.InletFlow + values.ExportFlow) * 2
				default: // The outer switch limits the remaining field to FlowRemain.
					row[f] = values.FlowLimit*1024*1024 - values.Used
				}
			case "NowConn":
				row[f] = connections()
			case "Status":
				row[f] = enabled
			case "IsClose":
				row[f] = closed
			case "RunStatus":
				row[f] = rt.TunnelRunning(id)
			case "IsConnect", "Client.IsConnect":
				row[f] = rt.ClientConnected(client.Id)
			case "Version", "CanUpdate", "Mode", "Addr", "LocalAddr", "InstallID", "Platform":
				// what the bridge knows now, as the client list shows it
				if !stateRead {
					rt.RefreshClientState(client)
					stateRead = true
				}
				client.RLock()
				switch f {
				case "Version":
					row[f] = client.Version
				case "CanUpdate":
					row[f] = client.CanUpdate
				case "Mode":
					row[f] = client.Mode
				case "Addr":
					row[f] = client.Addr
				case "InstallID":
					row[f] = client.InstallID
				case "Platform":
					row[f] = client.Platform
				default:
					row[f] = client.LocalAddr
				}
				client.RUnlock()
			case "LastOnlineTime":
				row[f] = client.LastSeenTime()
			case "ConnectionHistory":
				row[f] = history
			case "Link.Pipes", "Link.PipeList", "Link.InjectRejects", "Link.DatagramDrops":
				if !linkRead {
					link, linkRead = rt.ClientLink(client.Id), true
				}
				switch {
				case f == "Link.Pipes":
					row[f] = ""
					if link != nil {
						row[f] = link.Pipes
					}
				case f == "Link.InjectRejects":
					row[f] = uint64(0)
					if link != nil {
						row[f] = link.InjectRejects
					}
				case f == "Link.DatagramDrops":
					row[f] = ""
					if link != nil {
						row[f] = link.DatagramDrops
					}
				case link != nil:
					row[f] = link.PipeList
				default:
					row[f] = []model.PipeStat{}
				}
			}
		}
		rows = append(rows, row)
	}
	result := map[string]any{"rows": rows}
	if wantGlobal {
		in, out := rate.GlobalTraffic()
		up, down := rate.GlobalThroughput()
		values := map[string]int64{"In": in, "Out": out, "InBps": up, "OutBps": down}
		traffic := map[string]int64{}
		for _, f := range globalFields {
			traffic[f] = values[f]
		}
		result["traffic"] = traffic
	}
	c.SetResponseHeader("Cache-Control", "no-store")
	c.RespondJSON(200, result)
}
