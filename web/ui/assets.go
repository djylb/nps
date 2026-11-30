package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"html/template"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// assetStamp is the content hash of one static file, kept while the file
// keeps its size and modification time.
type assetStamp struct {
	mod  time.Time
	hash string
	size int64
}

var (
	assetMu     sync.Mutex
	assetStamps = make(map[string]assetStamp)
)

// templateFuncs are the functions of the page templates.
var templateFuncs = template.FuncMap{"asset": assetVersion}

// assetVersion returns the version query value of the static file name, a
// path under web/static such as "css/style.css": a hash of its content, so
// that the URL changes exactly when the file does, and a cached copy of an
// URL never goes stale. A file that cannot be read gives "0".
func assetVersion(name string) string {
	root := currentRoot()
	if root == "" {
		return "0"
	}
	path := filepath.Join(root, "..", "static", filepath.FromSlash(name))
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "0"
	}
	assetMu.Lock()
	defer assetMu.Unlock()
	if s, ok := assetStamps[path]; ok && s.size == info.Size() && s.mod.Equal(info.ModTime()) {
		return s.hash
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "0"
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:6])
	assetStamps[path] = assetStamp{size: info.Size(), mod: info.ModTime(), hash: hash}
	return hash
}
