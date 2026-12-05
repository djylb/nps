package launch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/djylb/nps/lib/install"
	"github.com/djylb/nps/lib/installid"
)

// A fetch sends the User-Agent and the install ID of the origin it reaches;
// a redirect to another origin gets that origin's ID, never the first one's.
func TestFetchHeaders(t *testing.T) {
	type seen struct{ ua, id string }
	got := map[string]seen{}
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got["final"] = seen{r.UserAgent(), r.Header.Get(installIDHeader)}
		_, _ = w.Write([]byte("ok"))
	}))
	defer final.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got["first"] = seen{r.UserAgent(), r.Header.Get(installIDHeader)}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, final.URL+"/x", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer first.Close()

	if _, err := fetch(context.Background(), first.URL+"/a"); err != nil {
		t.Fatal(err)
	}
	a := got["first"]
	if _, err := fetch(context.Background(), first.URL+"/redirect"); err != nil {
		t.Fatal(err)
	}
	fu, _ := url.Parse(first.URL)
	gu, _ := url.Parse(final.URL)
	want1, want2 := installid.Derive("launch:"+origin(fu)), installid.Derive("launch:"+origin(gu))
	if a.ua != install.LaunchUserAgent() || a.id == "" || a.id != want1 || got["first"].id != a.id {
		t.Fatalf("first: %+v want %s", a, want1)
	}
	if f := got["final"]; f.id != want2 || f.id == a.id || f.ua != a.ua {
		t.Fatalf("redirected: %+v want %s", f, want2)
	}
}

func TestOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"HTTPS://Example.COM:443/p?q": "https://example.com",
		"http://example.com:80/":      "http://example.com",
		"https://example.com:8443/":   "https://example.com:8443",
		"https://[::1]:443/":          "https://[::1]",
	} {
		u, _ := url.Parse(in)
		if got := origin(u); got != want {
			t.Errorf("%s: %s want %s", in, got, want)
		}
	}
}
