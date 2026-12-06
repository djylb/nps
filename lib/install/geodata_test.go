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
	"strings"
	"testing"

	"github.com/djylb/selfupdate/releasesrc"
)

func TestPickGeoFiles(t *testing.T) {
	dir := t.TempDir()
	files := GeoFiles(filepath.Join(dir, "geoip.dat"), filepath.Join(dir, "geosite.dat"), filepath.Join(dir, "asn.csv"))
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
	if got := names(""); got != "geoip " {
		t.Fatalf("no files: %q", got)
	}
	if got := names("geosite"); got != "geosite " {
		t.Fatalf("named: %q", got)
	}
	if got := names("asn"); got != "asn " {
		t.Fatalf("named: %q", got)
	}
	if err := os.WriteFile(files[2].Path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := names(""); got != "geoip asn " {
		t.Fatalf("asn present: %q", got)
	}
	if got := names("all"); got != "geoip geosite asn " {
		t.Fatalf("all: %q", got)
	}
	if got, err := PickGeoFiles(files, "ASN", "geoip"); err != nil || len(got) != 2 || got[0].Name != "geoip" {
		t.Fatalf("several names = %v, %v", got, err)
	}
	if err := RemoveGeoData(files[2]); err != nil || names("") != "geoip " {
		t.Fatalf("RemoveGeoData: %v", err)
	}
	if err := RemoveGeoData(files[2]); err != nil {
		t.Fatalf("removing a missing file: %v", err)
	}
	for _, name := range []string{"nope", "geoip.dat"} {
		if _, err := PickGeoFiles(files, name); err == nil {
			t.Fatalf("unknown name %q accepted", name)
		}
	}
	// Each file names its own source; the ASN table has no mirrors.
	if a := files[2].Source; a.Repo != "sapics/ip-location-db" || a.Asset != "origin-asn.csv" || a.Mirrors == nil || len(a.Mirrors) != 0 {
		t.Fatalf("asn source = %+v", a)
	}
	if files[0].Source.Repo != files[1].Source.Repo || len(files[0].Source.Mirrors) == 0 {
		t.Fatalf("geoip/geosite sources = %+v, %+v", files[0].Source, files[1].Source)
	}
}

func TestUpdateGeoData(t *testing.T) {
	payload := []byte("geoip content")
	asnPayload := []byte("1.1.1.0,1.1.1.255,13335,\"Cloudflare\"\n")
	digest := func(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
	ipSum, asnSum := digest(payload), digest(asnPayload)
	ipSrc := GeoSource{Repo: "o/geo", Asset: "geoip.dat", Mirrors: []string{}}
	asnSrc := GeoSource{Repo: "o/asn", Asset: "origin-asn.csv", Mirrors: []string{}}
	var downloads int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/geo/releases/latest":
			_, _ = fmt.Fprintf(w, `{"tag_name":"v9","assets":[{"name":"geoip.dat","size":%d,"digest":"sha256:%s"}]}`, len(payload), ipSum)
		case "/o/geo/releases/download/v9/geoip.dat":
			downloads++
			_, _ = w.Write(payload)
		case "/repos/o/asn/releases/latest":
			_, _ = fmt.Fprintf(w, `{"tag_name":"2026.12.05","assets":[{"name":"origin-asn.csv","size":%d,"digest":"sha256:%s"}]}`, len(asnPayload), asnSum)
		case "/o/asn/releases/download/2026.12.05/origin-asn.csv":
			downloads++
			_, _ = w.Write(asnPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := srv.Client()
	ep := releasesrc.Endpoints{API: srv.URL, Download: srv.URL}
	dir := t.TempDir()
	path, asnPath := filepath.Join(dir, "geoip.dat"), filepath.Join(dir, "asn.csv")
	files := []GeoFile{{Name: "geoip", Source: ipSrc, Path: path}, {Name: "asn", Source: asnSrc, Path: asnPath}}

	var reported []string
	res := updateGeoData(c, ep, files, func(r GeoResult) { reported = append(reported, r.File.Name) })
	err := res.Err()
	if err != nil || len(res.Files) != 2 || res.Files[0].Outcome != GeoUpdated || res.Files[1].Outcome != GeoUpdated || res.Files[0].Version != "v9" {
		t.Fatalf("updateGeoData() = (%+v, %v), want two files updated", res, err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("geoip.dat = (%q, %v)", got, err)
	}
	if got, err := os.ReadFile(asnPath); err != nil || !bytes.Equal(got, asnPayload) {
		t.Fatalf("asn.csv = (%q, %v)", got, err)
	}
	if v := GeoDataVersion(path); v != "v9" {
		t.Fatalf("GeoDataVersion() = %q, want v9", v)
	}
	if v := GeoDataVersion(asnPath); v != "2026.12.05" {
		t.Fatalf("GeoDataVersion(asn) = %q, want 2026.12.05", v)
	}
	if strings.Join(reported, " ") != "geoip asn" {
		t.Fatalf("reported %v", reported)
	}
	res = updateGeoData(c, ep, files, nil)
	err = res.Err()
	if err != nil || res.Changed() || res.Files[1].Outcome != GeoUnchanged || downloads != 2 {
		t.Fatalf("second updateGeoData() = (%+v, %v) after %d downloads, want nothing downloaded again", res, err, downloads)
	}

	// A file that does not match the published digest is not installed.
	bad := filepath.Join(t.TempDir(), "geoip.dat")
	payload = []byte("tampered")
	if err := updateGeoData(c, ep, []GeoFile{{Name: "geoip", Source: ipSrc, Path: bad}}, nil).Err(); err == nil {
		t.Fatal("updateGeoData(wrong content) error = nil, want a digest error")
	}
	if _, err := os.Stat(bad); err == nil {
		t.Fatal("a file with the wrong digest was installed")
	}
}
