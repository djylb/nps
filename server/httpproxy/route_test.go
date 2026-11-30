package httpproxy

import (
	"net/http"
	"testing"

	"github.com/djylb/nps/lib/model"
)

// TestRouteKinds runs location kinds, path normalization and rewrites
// through the proxy.
func TestRouteKinds(t *testing.T) {
	e := newProxyEnv(t, envOptions{})
	pub, admin, api := newBackend(t, "pub", false), newBackend(t, "admin", false), newBackend(t, "api", false)
	e.addHost("route.test", pub.addr, nil)
	e.addHost("route.test", admin.addr, func(h *model.Host) { h.Location = "/admin" })
	e.addHost("route.test", api.addr, func(h *model.Host) {
		h.Location = `~ ^/api/(v\d+)/(.*)$`
		h.PathTemplate = "/internal/$1/$2"
	})
	e.addHost("route.test", api.addr, func(h *model.Host) {
		h.Location = "/p/"
		h.PathTemplate = "/v2${suffix}"
	})
	e.addHost("route.test", admin.addr, func(h *model.Host) { h.Location = "= /exact" })

	for _, tc := range []struct{ path, backend, got, xop, query string }{
		{"/admin/x", "admin", "/admin/x", "", ""},
		// the route matches the normalized path; without a rewrite the
		// backend gets the path as sent
		{"//admin", "admin", "//admin", "", ""},
		{"/x/../admin", "admin", "/x/../admin", "", ""},
		{"/api/v1/users?q=1", "api", "/internal/v1/users", "/api/v1/users", "q=1"},
		{"/api/x", "pub", "/api/x", "", ""},
		{"/p/x", "api", "/v2/x", "/p/x", ""},
		{"/exact", "admin", "/exact", "", ""},
		{"/exactly", "pub", "/exactly", "", ""},
	} {
		m := e.mustGet("route.test", tc.path, nil).info(t)
		if m["backend"] != tc.backend || m["path"] != tc.got || m["xop"] != tc.xop || m["query"] != tc.query {
			t.Errorf("%s: %v", tc.path, m)
		}
	}
}

// TestRouteHostFirst: a host's own entries decide; a wildcard reaches it
// only through a subtree entry, and a miss is a 404.
func TestRouteHostFirst(t *testing.T) {
	e := newProxyEnv(t, envOptions{})
	wild, own, cdn := newBackend(t, "wild", false), newBackend(t, "own", false), newBackend(t, "cdn", false)
	e.addHost("*.site.test", wild.addr, nil)
	e.addHost("*.site.test", cdn.addr, func(h *model.Host) { h.Location = "/static/"; h.Subtree = true })
	e.addHost("*.site.test", wild.addr, func(h *model.Host) { h.Location = "/long/path" })
	e.addHost("x.site.test", own.addr, func(h *model.Host) { h.Location = "/app/" })

	for _, tc := range []struct{ host, path, backend string }{
		{"x.site.test", "/static/a.js", "cdn"},
		{"x.site.test", "/app/1", "own"},
		{"y.site.test", "/long/path", "wild"},
	} {
		if m := e.mustGet(tc.host, tc.path, nil).info(t); m["backend"] != tc.backend {
			t.Errorf("%s%s: %v", tc.host, tc.path, m)
		}
	}
	for _, p := range []string{"/long/path", "/other"} {
		if r, err := e.get("x.site.test", p, nil); err == nil && r.StatusCode != http.StatusNotFound {
			t.Errorf("%s reached %d", p, r.StatusCode)
		}
	}
}
