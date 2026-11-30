package model

import "testing"

func TestOpenProxy(t *testing.T) {
	accounts := &MultiAccount{Content: "a=b", AccountMap: map[string]string{"a": "b"}}
	white := func(l *SourceLists) { l.WhiteIpList = []string{"10.0.0.0/8"} }
	tests := []struct {
		tunnel func(*Tunnel)
		client func(*Client)
		global func(*Glob)
		name   string
		open   bool
	}{
		{name: "socks5", tunnel: func(t *Tunnel) { t.Mode = "socks5" }, open: true},
		{name: "http", tunnel: func(t *Tunnel) { t.Mode = "httpProxy" }, open: true},
		{name: "mix both", tunnel: func(t *Tunnel) { t.Mode, t.HttpProxy, t.Socks5Proxy = "mixProxy", true, true }, open: true},
		{name: "mix neither", tunnel: func(t *Tunnel) { t.Mode = "mixProxy" }},
		{name: "tcp is no proxy", tunnel: func(t *Tunnel) { t.Mode = "tcp" }},
		{name: "blacklist only", tunnel: func(t *Tunnel) { t.Mode, t.BlackIpList = "socks5", []string{"1.2.3.4"} }, open: true},
		{name: "blank whitelist rule", tunnel: func(t *Tunnel) { t.Mode, t.WhiteIpList = "socks5", []string{" "} }, open: true},
		{name: "tunnel accounts", tunnel: func(t *Tunnel) { t.Mode, t.UserAuth = "socks5", accounts }},
		{name: "task accounts", tunnel: func(t *Tunnel) { t.Mode, t.MultiAccount = "socks5", accounts }},
		{name: "tunnel whitelist", tunnel: func(t *Tunnel) { t.Mode = "socks5"; white(&t.SourceLists) }},
		{name: "registered only", tunnel: func(t *Tunnel) { t.Mode, t.RegisteredOnly = "socks5", true }},
		{name: "client password", tunnel: func(t *Tunnel) { t.Mode = "socks5" }, client: func(c *Client) { c.Cnf.P = "x" }},
		{name: "client whitelist", tunnel: func(t *Tunnel) { t.Mode = "socks5" }, client: func(c *Client) { white(&c.SourceLists) }},
		{name: "global whitelist", tunnel: func(t *Tunnel) { t.Mode = "socks5" }, global: func(g *Glob) { white(&g.SourceLists) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tun, c, g := new(Tunnel), &Client{Cnf: new(Config)}, new(Glob)
			tc.tunnel(tun)
			if tc.client != nil {
				tc.client(c)
			}
			if tc.global != nil {
				tc.global(g)
			}
			if got := tun.OpenProxy(c, g); got != tc.open {
				t.Fatalf("OpenProxy = %v, want %v", got, tc.open)
			}
		})
	}
	if !(&Tunnel{Mode: "socks5"}).OpenProxy(nil, nil) {
		t.Fatal("a proxy without owner or global settings is open")
	}
}
