package httpproxy

import (
	"net/http"

	"github.com/djylb/nps/lib/model"
)

// Store is what the host proxy reads of the stored hosts.
type Store interface {
	// MatchRequest finds the host entry that serves request r for host,
	// and how its route matched the normalized path.
	MatchRequest(host string, r *http.Request) (model.HostMatch, error)
	// FindCertByHost finds the host entry whose certificate serves name.
	FindCertByHost(name string) (*model.Host, error)
	// RangeClientCertHosts calls fn for the hosts of client clientID that
	// carry a certificate, until fn returns false.
	RangeClientCertHosts(clientID int, fn func(*model.Host) bool)
}
