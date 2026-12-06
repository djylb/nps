package install

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/djylb/nps/lib/logevent"
	"github.com/djylb/slogx"

	"github.com/djylb/selfupdate"
	"github.com/djylb/selfupdate/releasesrc"
)

var geoLog = slogx.Module("geo")

// GeoSource is where a geodata file is published: an asset of the latest
// release of a repository, with the mirror templates tried when the release
// site cannot be reached.
type GeoSource struct {
	// Repo is the owner/name of the repository.
	Repo string
	// Asset is the name of the file in the release.
	Asset string
	// Mirrors are the mirror templates; an empty slice means none.
	Mirrors []string
}

// v2rayRulesDat publishes the geoip.dat and geosite.dat of geoip: and
// geosite: rules, mirrored on jsDelivr from its release branch.
func v2rayRulesDat(asset string) GeoSource {
	return GeoSource{Repo: "Loyalsoldier/v2ray-rules-dat", Asset: asset, Mirrors: []string{
		"https://cdn.jsdelivr.net/gh/{repo}@release/{file}",
		"https://fastly.jsdelivr.net/gh/{repo}@release/{file}",
		"https://gcore.jsdelivr.net/gh/{repo}@release/{file}",
		"https://testingcf.jsdelivr.net/gh/{repo}@release/{file}",
	}}
}

// ipLocationASN publishes the AS number table of asn: rules. Its release
// carries digests in the release API but no sha256sum files, so it has no
// mirrors.
var ipLocationASN = GeoSource{Repo: "sapics/ip-location-db", Asset: "origin-asn.csv", Mirrors: []string{}}

// GeoFile is one geodata file: the name it is asked for by, where it is
// published and its local path.
type GeoFile struct {
	// Name is geoip, geosite or asn.
	Name   string
	Source GeoSource
	Path   string
}

// GeoFiles returns the geodata files kept at ipPath, sitePath and asnPath.
func GeoFiles(ipPath, sitePath, asnPath string) []GeoFile {
	return []GeoFile{
		{Name: "geoip", Source: v2rayRulesDat("geoip.dat"), Path: ipPath},
		{Name: "geosite", Source: v2rayRulesDat("geosite.dat"), Path: sitePath},
		{Name: "asn", Source: ipLocationASN, Path: asnPath},
	}
}

// GeoNames are the names geodata files are asked for by, in order.
var GeoNames = []string{"geoip", "geosite", "asn"}

// PickGeoFiles returns the files called names, in the order of files; "all"
// names every file; blank names are ignored. Without names it returns geoip and the others that
// exist: having a file is what turns its rules on, so only geoip is fetched
// without being asked for.
func PickGeoFiles(files []GeoFile, names ...string) ([]GeoFile, error) {
	want := map[string]bool{}
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" {
			continue
		}
		if n == "all" {
			return files, nil
		}
		if !slices.ContainsFunc(files, func(f GeoFile) bool { return f.Name == n }) {
			return nil, fmt.Errorf("unknown geodata %q, want %s or all", n, strings.Join(GeoNames, ", "))
		}
		want[n] = true
	}
	var out []GeoFile
	for _, f := range files {
		if len(want) == 0 {
			if _, err := os.Stat(f.Path); err == nil || f.Name == "geoip" {
				out = append(out, f)
			}
		} else if want[f.Name] {
			out = append(out, f)
		}
	}
	return out, nil
}

// GeoOutcome is what an update did to one geodata file.
type GeoOutcome int

const (
	// GeoUpdated means the file was replaced, or installed.
	GeoUpdated GeoOutcome = iota
	// GeoUnchanged means the file already matched the release.
	GeoUnchanged
	// GeoFailed means the file was left as it was; GeoResult.Err says why.
	GeoFailed
)

// GeoResult is the result of updating one geodata file.
type GeoResult struct {
	File    GeoFile
	Outcome GeoOutcome
	// Version is the release the file now comes from, "" when unknown.
	Version string
	Err     error
}

// GeoUpdate is the result of UpdateGeoData, one result per file.
type GeoUpdate struct {
	Files []GeoResult
}

// Err joins the errors of the files that failed; nil when none did.
func (u GeoUpdate) Err() error {
	var errs []error
	for _, r := range u.Files {
		if r.Outcome == GeoFailed {
			errs = append(errs, fmt.Errorf("update %s: %w", r.File.Name, r.Err))
		}
	}
	return errors.Join(errs...)
}

// Changed reports whether any file was replaced.
func (u GeoUpdate) Changed() bool {
	return slices.ContainsFunc(u.Files, func(r GeoResult) bool { return r.Outcome == GeoUpdated })
}

// GeoStatus describes a geodata file on disk.
type GeoStatus struct {
	File GeoFile
	// Version is the release the file comes from, "" when unknown.
	Version string
	Exists  bool
	Size    int64
	ModTime time.Time
}

// GeoStatusOf returns the state of each of files.
func GeoStatusOf(files []GeoFile) []GeoStatus {
	out := make([]GeoStatus, 0, len(files))
	for _, f := range files {
		st := GeoStatus{File: f, Version: GeoDataVersion(f.Path)}
		if fi, err := os.Stat(f.Path); err == nil {
			st.Exists, st.Size, st.ModTime = true, fi.Size(), fi.ModTime()
		}
		out = append(out, st)
	}
	return out
}

// RemoveGeoData deletes f and its version record, which turns its rules
// off at the next start. A missing file is no error.
func RemoveGeoData(f GeoFile) error {
	err := os.Remove(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if verr := os.Remove(geoVersionPath(f.Path)); verr != nil && !errors.Is(verr, fs.ErrNotExist) && err == nil {
		err = verr
	}
	return err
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

// UpdateGeoData downloads the latest release of each of files. A file whose
// content already matches the release is left alone. Each file is checked
// against its SHA-256 digest and replaced atomically, on its own: one that
// fails leaves the others updated. done, if set, is called with the result
// of each file as soon as it is known; Err of the result joins the errors
// of the files.
func UpdateGeoData(files []GeoFile, done func(GeoResult)) GeoUpdate {
	return updateGeoData(newHTTPClient(), releasesrc.Endpoints{}, files, done)
}

// updateGeoData is UpdateGeoData over the release site ep, with client c.
// The mirrors of ep are replaced by those of each file's source.
func updateGeoData(c *http.Client, ep releasesrc.Endpoints, files []GeoFile, done func(GeoResult)) GeoUpdate {
	var res GeoUpdate
	sources := map[string]*releasesrc.Source{}
	for _, f := range files {
		r := GeoResult{File: f}
		src, err := geoReleaseSource(c, ep, f.Source, sources)
		if err == nil {
			r, err = updateGeoFile(src, f)
		}
		if err != nil {
			r = GeoResult{File: f, Outcome: GeoFailed, Version: GeoDataVersion(f.Path), Err: err}
			slogx.Emit(context.Background(), geoLog, &logevent.SourceFailed, "name", f.Name, "file", f.Path, "reason", "update_failed", "err", err)
		}
		res.Files = append(res.Files, r)
		if done != nil {
			done(r)
		}
	}
	return res
}

// geoReleaseSource returns the release source of s, shared through sources
// by the files of one repository so that its release is read once.
func geoReleaseSource(c *http.Client, ep releasesrc.Endpoints, s GeoSource, sources map[string]*releasesrc.Source) (*releasesrc.Source, error) {
	if src := sources[s.Repo]; src != nil {
		return src, nil
	}
	ep.Mirrors = s.Mirrors
	if ep.Mirrors == nil {
		ep.Mirrors = []string{}
	}
	src, err := releasesrc.Release(s.Repo, ep, releasesrc.Config{Client: c})
	if err != nil {
		return nil, err
	}
	sources[s.Repo] = src
	return src, nil
}

// updateGeoFile brings f to the latest release, read from the release API,
// or from the sha256sum files of the mirrors when the API cannot be read.
func updateGeoFile(src *releasesrc.Source, f GeoFile) (GeoResult, error) {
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
		r = src.Pull(context.Background(), []releasesrc.Asset{{Dest: out, Name: f.Source.Asset, HaveDigest: have}})[0]
		return !r.Unchanged && r.Err == nil, r.Err
	})
	if err != nil {
		return GeoResult{}, err
	}
	version := r.Tag
	if version == "latest" {
		// A release that keeps one tag is versioned by when it was fetched,
		// in the form of the geoip release tags, so versions compare. An
		// unchanged file keeps the version it has.
		version = time.Now().UTC().Format("200601021504")
		if r.Unchanged {
			if v := GeoDataVersion(f.Path); v != "" {
				version = v
			}
		}
	}
	res := GeoResult{File: f, Outcome: GeoUpdated, Version: version}
	if r.Unchanged {
		res.Outcome = GeoUnchanged
		geoLog.Info("source up to date", "name", f.Name, "file", f.Path)
	} else {
		slogx.Emit(context.Background(), geoLog, &logevent.SourceUpdated, "name", f.Name, "file", f.Path)
	}
	if version == "" {
		// The mirrors do not tell the release.
		_ = os.Remove(geoVersionPath(f.Path))
		return res, nil
	}
	return res, os.WriteFile(geoVersionPath(f.Path), []byte(version+"\n"), 0o644)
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
	st, err := j.Stage(ctx, selfupdate.ReplaceOptions{}, path)
	if err != nil {
		return err
	}
	defer func() { _ = st.Abort(ctx, "write") }()
	staged := st.Paths()[0]
	if changed, err := write(staged); err != nil || !changed {
		return err
	}
	// A file that replaces another takes its permissions; a new one is
	// readable by all.
	if err := os.Chmod(staged, 0o644); err != nil {
		return err
	}
	return st.Replace(ctx)
}
