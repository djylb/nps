package install

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/djylb/netx"
)

// newHTTPClient returns the outbound HTTP client of updates and geodata
// downloads. Every request verifies the server certificate against the
// system roots (the embedded fallback roots where the system has none);
// artifacts are additionally checked against a signed or published digest.
func newHTTPClient() *http.Client {
	const timeout = 5 * time.Second
	const idleTimeout = 10 * time.Second
	const keepAliveTime = 30 * time.Second

	return &http.Client{Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			d := &net.Dialer{Timeout: timeout, KeepAlive: keepAliveTime}
			raw, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return netx.NewTimeoutConn(raw, idleTimeout), nil
		},
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
	}}
}
