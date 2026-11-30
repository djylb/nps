package install

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/djylb/selfupdate"
)

func TestExtraMirrorSourceMapsReleaseURL(t *testing.T) {
	var got string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.URL.Path }))
	defer srv.Close()
	sources, err := updateSources(srv.Client(), updateSite{extra: []string{srv.URL + "/dl/"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 2 {
		t.Fatalf("got %d sources, want the default and the extra mirror", len(sources))
	}
	r, _, err := sources[1].Open(context.Background(), selfupdate.Artifact{URL: githubReleases + "v0.35.1/a.tar.gz"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	if got != "/dl/v0.35.1/a.tar.gz" {
		t.Fatalf("requested %q", got)
	}
}

func TestSetUpdateMirrors(t *testing.T) {
	t.Cleanup(func() { _ = SetUpdateMirrors(nil) })
	if err := SetUpdateMirrors([]string{" https://a.example/x/ ", "", "https://a.example/x", "http://b.example"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"https://a.example/x", "http://b.example"}; !slices.Equal(UpdateMirrors(), want) {
		t.Fatalf("got %v, want %v", UpdateMirrors(), want)
	}
	if err := SetUpdateMirrors([]string{"https://ok.example", "ftp://c.example", "not a url"}); err == nil {
		t.Fatal("an invalid mirror was accepted")
	}
	if len(UpdateMirrors()) != 2 {
		t.Fatalf("a rejected list changed the mirrors: %v", UpdateMirrors())
	}
	if got := SplitMirrors("https://a, https://b;https://c"); len(got) != 3 {
		t.Fatalf("split: %v", got)
	}
}
