package ui

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestAssetVersionFollowsContent(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "views"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "static", "css"), 0o755); err != nil {
		t.Fatal(err)
	}
	SetRoot(filepath.Join(root, "views"))
	file := filepath.Join(root, "static", "css", "a.css")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("one")
	a := assetVersion("css/a.css")
	if a == "0" || a != assetVersion("css/a.css") {
		t.Fatalf("hash %q unstable or missing", a)
	}
	write("two")
	if b := assetVersion("css/a.css"); b == a || b == "0" {
		t.Fatalf("hash %q did not follow the content (was %q)", b, a)
	}
	if got := assetVersion("css/missing.css"); got != "0" {
		t.Fatalf("missing file: %q", got)
	}
}

// Every static file a page names carries the hash of its content, so a page
// never loads a stale copy of an asset that changed.
func TestViewsNameAssetsByContentHash(t *testing.T) {
	ref := regexp.MustCompile(`/static/([^"'\s?{]+)(\?v=\{\{asset "([^"]*)"\}\}|\?v=' \+ window\.nps\.\w+)?`)
	err := filepath.WalkDir(filepath.Join("..", "views"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".html") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range ref.FindAllStringSubmatch(string(src), -1) {
			// a script names the version it was given in window.nps
			if m[2] == "" || m[3] != m[1] && !strings.HasPrefix(m[2], "?v=' +") {
				t.Errorf("%s: %s lacks the content version of its own file", path, m[0])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
