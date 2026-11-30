package install

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/djylb/selfupdate"
	"github.com/djylb/selfupdate/releasesrc"
)

func TestMirrorSourceMapsReleaseURLToTag(t *testing.T) {
	var got string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.URL.Path }))
	defer srv.Close()
	sources, err := updateSources(srv.Client(), updateSite{mirrors: []string{srv.URL + "/gh/djylb/"}})
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := sources[1].Open(context.Background(), selfupdate.Artifact{URL: githubReleases + "v0.35.1/a.tar.gz"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	if got != "/gh/djylb/nps-mirror@v0.35.1/a.tar.gz" {
		t.Fatalf("requested %q", got)
	}
}

func TestMirrorSourceKeepsOtherURLs(t *testing.T) {
	var got string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.URL.Path }))
	defer srv.Close()
	sources, err := updateSources(srv.Client(), updateSite{mirrors: []string{srv.URL + "/gh/djylb/"}})
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := sources[1].Open(context.Background(), selfupdate.Artifact{URL: srv.URL + "/files/a.tar.gz"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	if got != "/files/a.tar.gz" {
		t.Fatalf("requested %q", got)
	}
}

// TestUpdateSourcesLocations pins where every released version looks for
// the update manifest; changing it strands the versions already installed.
func TestUpdateSourcesLocations(t *testing.T) {
	want := []string{
		"https://github.com/djylb/nps/releases/download/channel/manifest.json",
		"https://cdn.jsdelivr.net/gh/djylb/nps@manifest-channel/manifest.json",
		"https://fastly.jsdelivr.net/gh/djylb/nps@manifest-channel/manifest.json",
		"https://gcore.jsdelivr.net/gh/djylb/nps@manifest-channel/manifest.json",
		"https://testingcf.jsdelivr.net/gh/djylb/nps@manifest-channel/manifest.json",
	}
	// The proxy hook sees each request URL and refuses it.
	var got []string
	errStop := errors.New("stop")
	trust := &http.Client{Transport: &http.Transport{Proxy: func(r *http.Request) (*url.URL, error) {
		got = append(got, r.URL.String())
		return nil, errStop
	}}}
	sources, err := updateSources(trust, defaultUpdateSite)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sources {
		if _, err := s.Fetch(context.Background()); !errors.Is(err, errStop) {
			t.Fatalf("Fetch error = %v", err)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("sources:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestUpdateTrustClient pins that the library accepts the trust client the
// updater builds: it refuses transports it cannot verify.
func TestUpdateTrustClient(t *testing.T) {
	file := "https://a.test/{file}"
	if _, err := releasesrc.Direct(releasesrc.Templates{File: file, SHA256: file}, releasesrc.Config{Client: newHTTPClient()}); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateFiles pins the archive members an update installs; they must
// match the archives of scripts/build_assets.sh.
func TestUpdateFiles(t *testing.T) {
	var got []string
	for _, f := range updateFiles("nps", []string{"a", "b"}) {
		got = append(got, f.Member)
	}
	exe := executableName("nps")
	if strings.Join(got, ",") != exe+","+exe+",web/views,web/static,conf/nps.conf" {
		t.Fatalf("members = %v", got)
	}
	if files := updateFiles("npc", []string{"a"}); len(files) != 1 || files[0].Member != executableName("npc") || files[0].Target != "a" {
		t.Fatalf("npc files = %+v", files)
	}
}
