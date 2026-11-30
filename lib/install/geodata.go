package install

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/djylb/nps/lib/logevent"
	"github.com/djylb/slogx"

	"github.com/djylb/selfupdate"
	"github.com/djylb/selfupdate/releasesrc"
)

var geoLog = slogx.Module("geo")

// geoRepo publishes the geoip.dat and geosite.dat the access lists use.
const geoRepo = "Loyalsoldier/v2ray-rules-dat"

// GeoFile is one geodata file: its name in the release and its local path.
type GeoFile struct {
	Name string
	Path string
}

// GeoFiles returns the geodata files kept at ipPath and sitePath.
func GeoFiles(ipPath, sitePath string) []GeoFile {
	return []GeoFile{{Name: "geoip.dat", Path: ipPath}, {Name: "geosite.dat", Path: sitePath}}
}

// PickGeoFiles returns the file called name, geoip or geosite. With an empty
// name it returns geoip and the others that exist: having a file is what
// turns its rules on, and only geoip is fetched without being asked for.
func PickGeoFiles(files []GeoFile, name string) ([]GeoFile, error) {
	var out []GeoFile
	for _, f := range files {
		if name != "" {
			if f.Name == name+".dat" {
				out = append(out, f)
			}
			continue
		}
		if _, err := os.Stat(f.Path); err == nil || f.Name == "geoip.dat" {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("unknown geodata file %q, want geoip or geosite", name)
	}
	return out, nil
}

// GeoUpdate is the result of UpdateGeoData.
type GeoUpdate struct {
	// Updated lists the files that were replaced.
	Updated []string
}

// geoVersionPath returns the file that records the release the geodata file
// at path comes from.
func geoVersionPath(path string) string { return path + ".version" }

// GeoDataVersion returns the release the geodata file at path comes from, ""
// when unknown.
func GeoDataVersion(path string) string {
	b, err := os.ReadFile(geoVersionPath(path))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// geoMirrors are the mirror templates of the release branch the geodata
// files are fetched from when the release site cannot be reached.
var geoMirrors = []string{
	"https://cdn.jsdelivr.net/gh/{repo}@release/{file}",
	"https://fastly.jsdelivr.net/gh/{repo}@release/{file}",
	"https://gcore.jsdelivr.net/gh/{repo}@release/{file}",
	"https://testingcf.jsdelivr.net/gh/{repo}@release/{file}",
}

// UpdateGeoData downloads the latest release of each of files. A file whose
// content already matches the release is left alone. Each file is checked
// against its SHA-256 digest and replaced atomically, on its own: one that
// fails leaves the others updated.
func UpdateGeoData(files []GeoFile) (*GeoUpdate, error) {
	return updateGeoData(newHTTPClient(), releasesrc.Endpoints{Mirrors: geoMirrors}, files)
}

// updateGeoData is UpdateGeoData over the release site ep, with client c.
func updateGeoData(c *http.Client, ep releasesrc.Endpoints, files []GeoFile) (*GeoUpdate, error) {
	src, err := releasesrc.Release(geoRepo, ep, releasesrc.Config{Client: c})
	if err != nil {
		return nil, err
	}
	res := &GeoUpdate{}
	var errs []error
	for _, f := range files {
		if err := updateGeoFile(src, f, res); err != nil {
			slogx.Emit(context.Background(), geoLog, &logevent.SourceFailed, "name", geoName(f.Name), "file", f.Path, "reason", "update_failed", "err", err)
			errs = append(errs, fmt.Errorf("update %s: %w", f.Name, err))
		}
	}
	return res, errors.Join(errs...)
}

// updateGeoFile brings f to the latest release, read from the release API,
// or from the sha256sum files of the mirrors when the API cannot be read.
func updateGeoFile(src *releasesrc.Source, f GeoFile, res *GeoUpdate) error {
	have := ""
	if _, d, err := selfupdate.DigestFile(f.Path); err == nil {
		have = hex.EncodeToString(d.SHA256[:])
	}
	var r releasesrc.Result
	err := replaceGeoFile(f.Path, func(staged string) (bool, error) {
		out, err := os.OpenFile(staged, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			return false, err
		}
		defer func() { _ = out.Close() }()
		r = src.Pull(context.Background(), []releasesrc.Asset{{Dest: out, Name: f.Name, HaveDigest: have}})[0]
		return !r.Unchanged && r.Err == nil, r.Err
	})
	if err != nil {
		return err
	}
	if r.Unchanged {
		geoLog.Info("source up to date", "name", geoName(f.Name), "file", f.Path)
	} else {
		slogx.Emit(context.Background(), geoLog, &logevent.SourceUpdated, "name", geoName(f.Name), "file", f.Path)
		res.Updated = append(res.Updated, f.Path)
	}
	if r.Tag == "" {
		// The mirrors do not tell the release.
		_ = os.Remove(geoVersionPath(f.Path))
		return nil
	}
	return os.WriteFile(geoVersionPath(f.Path), []byte(r.Tag+"\n"), 0o644)
}

func sameFile(a, b string) (bool, error) {
	ai, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(ai, bi), nil
}

// replaceGeoFile writes the new content of the file at path with write, to a
// staged file next to it, and swaps it in unless write reports there is
// nothing to replace, so that a reader sees either the
// old file or the new one. An update interrupted by a crash is undone, or its
// staged file deleted, by the next one.
func replaceGeoFile(path string, write func(staged string) (bool, error)) error {
	ctx := context.Background()
	j := selfupdate.JournalFor(path)
	if _, err := j.Recover(ctx); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	st, err := j.Stage(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = st.Abort(ctx) }()
	staged := st.Paths()[0]
	if changed, err := write(staged); err != nil || !changed {
		return err
	}
	// A file that replaces another takes its permissions; a new one is
	// readable by all.
	if err := os.Chmod(staged, 0o644); err != nil {
		return err
	}
	return st.Replace(ctx, selfupdate.ReplaceOptions{})
}

// geoName is the name of a geo data file in log lines: geoip or geosite.
func geoName(file string) string {
	return strings.TrimSuffix(filepath.Base(file), ".dat")
}
