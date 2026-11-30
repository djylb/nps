package model

import (
	"strings"

	"github.com/djylb/nps/lib/auth"
)

// OpenProxy reports whether t is a SOCKS5, HTTP or mixed proxy that anyone
// who can reach its port may use: it asks for no credentials (its own
// accounts, the client's user and password) and no level, global, client or
// tunnel, limits the visitor addresses to a whitelist. client is the owner
// and global the server's settings; either may be nil.
func (t *Tunnel) OpenProxy(client *Client, global *Glob) bool {
	t.RLock()
	defer t.RUnlock()
	switch t.Mode {
	case "socks5", "httpProxy":
	case "mixProxy":
		if !t.HttpProxy && !t.Socks5Proxy {
			return false
		}
	default:
		return false
	}
	if auth.NeedsAuth("", "", GetAccountMap(t.MultiAccount), GetAccountMap(t.UserAuth)) || t.restrictsSource() {
		return false
	}
	if global != nil && global.restrictsSource() {
		return false
	}
	if client == nil {
		return true
	}
	client.RLock()
	defer client.RUnlock()
	if client.Cnf != nil && auth.NeedsAuth(client.Cnf.U, client.Cnf.P, nil, nil) {
		return false
	}
	return !client.restrictsSource()
}

// restrictsSource reports whether the level admits only whitelisted or
// registered addresses. A blacklist alone leaves the level open.
func (l *SourceLists) restrictsSource() bool {
	if l.RegisteredOnly {
		return true
	}
	for _, rule := range l.WhiteIpList {
		if strings.TrimSpace(rule) != "" {
			return true
		}
	}
	return false
}
