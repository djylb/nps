package main

import (
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"testing"

	"github.com/djylb/nps/lib/file"
	"github.com/djylb/nps/lib/servercfg"
	"github.com/djylb/nps/server"
	"github.com/djylb/nps/web/routers"
)

func appliers(t *testing.T) []servercfg.Applier {
	db := file.New(t.TempDir())
	srv := server.New(db, server.Config{CoreEntry: coreStub{}})
	t.Cleanup(func() { _ = srv.Close() })
	srv.AddConfigApplier(routers.ConfigApplier(db, nil, srv, func(http.Handler) {}))
	return srv.ConfigAppliers()
}

// TestEveryKeyHasAnApplier fails for a config key that no applier of a
// reload owns, that two own or that nps does not read, so that a new key
// has to say whether a reload applies it or a restart does.
func TestEveryKeyHasAnApplier(t *testing.T) {
	a := appliers(t)
	if err := servercfg.CheckSettings(a); err != nil {
		t.Fatal(err)
	}
	for _, key := range servercfg.Unowned(a) {
		t.Errorf("no applier owns %s: add it to the applier that applies it, or to one that reports a restart", key)
	}
}

// TestOperationsDocMatchesAppliers checks that the operations guide lists
// every config key once, as taking effect at once or after a restart as
// its applier says.
func TestConfigDocMatchesAppliers(t *testing.T) {
	restart := map[string]bool{}
	for _, a := range appliers(t) {
		r := a.Apply != nil && reflect.ValueOf(a.Apply).Pointer() == reflect.ValueOf(servercfg.RestartRequired).Pointer()
		for _, key := range a.Settings {
			restart[key] = r
		}
	}
	// The reference lists each key in a table row whose last column says
	// when a change takes effect: "立即" (on reload) or "重启" (restart).
	doc, err := os.ReadFile("../../docs/reference/server-config.md")
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile("(?m)^\\| `([a-z0-9_]+)` \\|.*\\| (立即|重启)[^|]* \\|$")
	keys := servercfg.Keys()
	listed := map[string]int{}
	for _, m := range row.FindAllStringSubmatch(string(doc), -1) {
		key, wantRestart := m[1], m[2] == "重启"
		listed[key]++
		if !slices.Contains(keys, key) {
			t.Errorf("the reference names %s, which is not a config key", key)
			continue
		}
		if restart[key] != wantRestart {
			t.Errorf("the reference gives %s the wrong effect: restart is %v", key, restart[key])
		}
	}
	for _, key := range keys {
		if listed[key] == 0 {
			t.Errorf("the reference does not list %s", key)
		}
	}
}
