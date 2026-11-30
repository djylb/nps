package install

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/djylb/selfupdate/releasesrc"
)

func TestPickGeoFiles(t *testing.T) {
	dir := t.TempDir()
	files := GeoFiles(filepath.Join(dir, "geoip.dat"), filepath.Join(dir, "geosite.dat"))
	names := func(name string) string {
		t.Helper()
		got, err := PickGeoFiles(files, name)
		if err != nil {
			t.Fatal(err)
		}
		var s string
		for _, f := range got {
			s += f.Name + " "
		}
		return s
	}
	if got := names(""); got != "geoip.dat " {
		t.Fatalf("no files: %q", got)
	}
	if got := names("geosite"); got != "geosite.dat " {
		t.Fatalf("named: %q", got)
	}
	if err := os.WriteFile(files[1].Path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := names(""); got != "geoip.dat geosite.dat " {
		t.Fatalf("geosite present: %q", got)
	}
	if _, err := PickGeoFiles(files, "nope"); err == nil {
		t.Fatal("unknown name accepted")
	}
}

func TestUpdateGeoData(t *testing.T) {
	payload := []byte("geoip content")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])
	var downloads int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/" + geoRepo + "/releases/latest":
			_, _ = fmt.Fprintf(w, `{"tag_name":"v9","assets":[{"name":"geoip.dat","size":%d,"digest":"sha256:%s"}]}`, len(payload), hexSum)
		case "/" + geoRepo + "/releases/download/v9/geoip.dat":
			downloads++
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := srv.Client()
	ep := releasesrc.Endpoints{API: srv.URL, Download: srv.URL, Mirrors: []string{}}
	path := filepath.Join(t.TempDir(), "geoip.dat")
	files := []GeoFile{{Name: "geoip.dat", Path: path}}

	res, err := updateGeoData(c, ep, files)
	if err != nil || len(res.Updated) != 1 {
		t.Fatalf("updateGeoData() = (%+v, %v), want one file updated", res, err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("geoip.dat = (%q, %v)", got, err)
	}
	if v := GeoDataVersion(path); v != "v9" {
		t.Fatalf("GeoDataVersion() = %q, want v9", v)
	}
	res, err = updateGeoData(c, ep, files)
	if err != nil || len(res.Updated) != 0 || downloads != 1 {
		t.Fatalf("second updateGeoData() = (%+v, %v) after %d downloads, want nothing downloaded again", res, err, downloads)
	}

	// A file that does not match the published digest is not installed.
	bad := filepath.Join(t.TempDir(), "geoip.dat")
	payload = []byte("tampered")
	if _, err := updateGeoData(c, ep, []GeoFile{{Name: "geoip.dat", Path: bad}}); err == nil {
		t.Fatal("updateGeoData(wrong content) error = nil, want a digest error")
	}
	if _, err := os.Stat(bad); err == nil {
		t.Fatal("a file with the wrong digest was installed")
	}
}
