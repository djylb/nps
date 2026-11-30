package install

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/djylb/selfupdate"
	"github.com/djylb/selfupdate/releasesrc"
)

// extraMirrors are the release mirrors the operator configured.
var extraMirrors struct {
	bases []string
	sync.Mutex
}

// SetUpdateMirrors sets the extra download mirrors of updates, tried after
// the default sources in the given order; nil clears them. A mirror is the
// base URL of a site that lays out the releases like GitHub does:
// BASE/channel/manifest.json (with manifest.json.sha256sum next to it) and
// BASE/TAG/FILE for the artifacts. A mirror is trusted for nothing: the
// manifest signature and the artifact digests are verified as for any
// source, and certificates are always verified. Nothing is set when a base
// is invalid.
func SetUpdateMirrors(bases []string) error {
	clean := make([]string, 0, len(bases))
	for _, b := range bases {
		if b = strings.TrimRight(strings.TrimSpace(b), "/"); b == "" {
			continue
		}
		if _, err := extraMirrorSource(b, releasesrc.Config{Client: http.DefaultClient}); err != nil {
			return fmt.Errorf("update mirror %q: %w", b, err)
		}
		if !slices.Contains(clean, b) {
			clean = append(clean, b)
		}
	}
	extraMirrors.Lock()
	defer extraMirrors.Unlock()
	extraMirrors.bases = clean
	return nil
}

// UpdateMirrors returns the extra download mirrors set by SetUpdateMirrors.
func UpdateMirrors() []string {
	extraMirrors.Lock()
	defer extraMirrors.Unlock()
	return slices.Clone(extraMirrors.bases)
}

// SplitMirrors splits a list of mirror bases separated by commas, semicolons
// or spaces, the form of the config keys and the flag.
func SplitMirrors(list string) []string {
	return strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' || r == ';' })
}

// extraMirrorSource is the source of the mirror at base, which serves the
// signed manifest and the artifacts of the release tags under it.
func extraMirrorSource(base string, cfg releasesrc.Config) (selfupdate.Source, error) {
	base = strings.TrimRight(base, "/")
	cfg.OnArtifactURL = func(_ releasesrc.ArtifactSource, rawURL string) (string, error) {
		if rest, ok := strings.CutPrefix(rawURL, githubReleases); ok {
			return base + "/" + rest, nil
		}
		return rawURL, nil
	}
	file := base + "/channel/{file}"
	return releasesrc.Direct(releasesrc.Templates{File: file, SHA256: file + ".sha256sum"}, cfg)
}
