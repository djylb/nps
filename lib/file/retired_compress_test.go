package file

import (
	"strings"
	"testing"

	"github.com/djylb/slogx/slogxtest"
)

// A stored flate setting becomes snappy once: it is written back, so the
// next load is silent.
func TestStoredFlateBecomesSnappy(t *testing.T) {
	dir := t.TempDir()
	writeConf(t, dir, "clients.json", `[{"Id":1,"VerifyKey":"k1","Status":true,"Cnf":{"Compress":true,"CompressAlg":"flate"},"Flow":{}}]`)
	writeConf(t, dir, "tasks.json", `[{"Id":1,"Port":9000,"Mode":"tcp","Compress":"flate","Client":{"Id":1},"Flow":{},"Target":{"TargetStr":"127.0.0.1:1"}}]`)
	writeConf(t, dir, "hosts.json", `[{"Id":1,"Host":"a.example","Compress":"Flate","Client":{"Id":1},"Flow":{},"Target":{"TargetStr":"127.0.0.1:1"}}]`)
	writeConf(t, dir, "global.json", `{}`)
	logs, rec := slogxtest.New()
	old := log
	log = logs.Module("store")
	defer func() { log = old }()
	warnings := func() (n int) {
		for _, l := range rec.Lines() {
			if strings.Contains(l.Msg, "flate") {
				n++
			}
		}
		return
	}
	for i, want := range []int{3, 0} {
		rec.Reset()
		db := loadAll(dir)
		if got := warnings(); got != want {
			t.Fatalf("load %d: %d warnings, want %d", i+1, got, want)
		}
		c, _ := db.Clients.Load(1)
		tk, _ := db.Tasks.Load(1)
		h, _ := db.Hosts.Load(1)
		if c == nil || tk == nil || h == nil {
			t.Fatalf("load %d: missing rows", i+1)
		}
	}
	for _, f := range []string{"clients.json", "tasks.json", "hosts.json"} {
		got := readConf(t, dir+"/conf/"+f)
		if strings.Contains(strings.ToLower(got), "flate") || !strings.Contains(got, "snappy") {
			t.Errorf("%s not converted: %s", f, got)
		}
	}
}
