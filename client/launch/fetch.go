package launch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/djylb/nps/lib/install"
	"github.com/djylb/nps/lib/installid"
	"github.com/djylb/slogx"
)

var log = slogx.Module("client")

const fetchTimeout = 15 * time.Second

// RemoteError reports that a URL payload could not be fetched or used, so a
// later attempt may succeed. Revoked means the source answered 410 Gone: the
// configuration it served earlier must not be used any more.
type RemoteError struct {
	Revoked bool
	Err     error
}

func (e *RemoteError) Error() string { return "launch source: " + e.Err.Error() }
func (e *RemoteError) Unwrap() error { return e.Err }

var httpClient = &http.Client{
	Timeout: fetchTimeout,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if via[0].URL.Scheme == "https" && !strings.EqualFold(req.URL.Scheme, "https") {
			return errors.New("redirect from https to http")
		}
		setInstallID(req)
		return nil
	},
}

func fetch(ctx context.Context, rawURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", &RemoteError{Err: errors.New("invalid URL")}
	}
	if !strings.EqualFold(req.URL.Scheme, "https") {
		log.Warn("launch payload over plain http", "detail", "anyone on the path can read or replace it")
	}
	// Nothing else about the machine is sent: no hostname, OS version or
	// launch mode.
	req.Header.Set("User-Agent", install.LaunchUserAgent())
	setInstallID(req)
	resp, err := httpClient.Do(req)
	if err != nil {
		if ue, ok := errors.AsType[*url.Error](err); ok {
			err = ue.Err // the URL may hold an access token
		}
		return "", &RemoteError{Err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", &RemoteError{
			Revoked: resp.StatusCode == http.StatusGone,
			Err:     fmt.Errorf("status %s", resp.Status),
		}
	}
	body, err := readLimited(resp.Body)
	if err != nil {
		return "", &RemoteError{Err: err}
	}
	return body, nil
}

// installIDHeader carries the install ID derived for the request's origin.
const installIDHeader = "X-NPC-Install-ID"

// setInstallID sets the install ID of req's origin, so that each site gets
// its own and a redirect never carries the previous origin's ID.
func setInstallID(req *http.Request) {
	req.Header.Del(installIDHeader)
	if id := installid.Derive("launch:" + origin(req.URL)); id != "" {
		req.Header.Set(installIDHeader, id)
	}
}

// origin is the lowercase scheme://host[:port] of u, default ports left out.
func origin(u *url.URL) string {
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host
}

func readLimited(r io.Reader) (string, error) {
	var b strings.Builder
	n, err := io.Copy(&b, io.LimitReader(r, maxPayloadSize+1))
	if err != nil {
		return "", err
	}
	if n > maxPayloadSize {
		return "", fmt.Errorf("payload is larger than %d bytes", maxPayloadSize)
	}
	return b.String(), nil
}
