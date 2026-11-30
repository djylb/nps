package file

import (
	"testing"
	"time"

	"github.com/djylb/nps/lib/model"
)

func TestLastSeenSurvivesReplaceAndReload(t *testing.T) {
	dir := t.TempDir()
	db := New(dir)
	c := &model.Client{Id: 5, Cnf: new(model.Config), Flow: new(model.Flow), VerifyKey: "k"}
	c.MarkSeen(time.Date(2026, 11, 2, 3, 4, 5, 0, time.Local))
	if err := db.UpdateClient(c); err != nil {
		t.Fatal(err)
	}

	// An older copy replacing the client, as an edit or an import may do.
	old := &model.Client{Id: 5, Cnf: new(model.Config), Flow: new(model.Flow), VerifyKey: "k", LastOnlineTime: "2026-10-01 00:00:00"}
	if err := db.UpdateClient(old); err != nil {
		t.Fatal(err)
	}
	if got := old.LastSeenTime(); got != "2026-11-02 03:04:05" {
		t.Fatalf("replacement moved last seen back: %q", got)
	}

	// Restoring an older file over the running store.
	conf := writeConf(t, dir, "clients.json", `[{"Id":5,"VerifyKey":"k","LastOnlineTime":"2026-10-01 00:00:00"}]`)
	db.JsonDb.ClientFilePath = conf
	if err := db.JsonDb.LoadClientFromJsonFile(); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetClient(5)
	if err != nil {
		t.Fatal(err)
	}
	if v := got.LastSeenTime(); v != "2026-11-02 03:04:05" {
		t.Fatalf("reload moved last seen back: %q", v)
	}
}
