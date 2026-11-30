package model

import (
	"encoding/json"
	"sync"
	"testing"
	"time"
)

func TestConnectionHistoryPairsAndRestart(t *testing.T) {
	h := new(ConnectionHistory)
	now := time.Date(2026, 10, 20, 1, 2, 3, 0, time.UTC)
	for i := range 24 {
		h.record(true, now.Add(time.Duration(i)*time.Minute))
		h.record(true, now)
		h.record(false, now.Add(time.Duration(i)*time.Minute+time.Second))
		h.record(false, now)
	}
	if len(h.events) != 5 || h.events[0].OnlineTime != "2026-10-20 01:21:03" || h.events[0].OfflineTime != "2026-10-20 01:21:04" {
		t.Fatalf("unexpected history: %+v", h.events)
	}
	h.record(true, now.Add(time.Hour))
	b, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	var restored ConnectionHistory
	if err = json.Unmarshal(b, &restored); err != nil {
		t.Fatal(err)
	}
	restored.record(false, now.Add(2*time.Hour))
	restored.record(true, now.Add(3*time.Hour))
	if len(restored.events) != 5 || restored.events[3].OfflineTime != "" || restored.events[4].OnlineTime != "2026-10-20 04:02:03" {
		t.Fatalf("restart changed incomplete pair: %+v", restored.events)
	}
	restored.record(false, now.Add(4*time.Hour))
	if restored.events[4].OfflineTime != "2026-10-20 05:02:03" {
		t.Fatal("new session not closed")
	}
}

func TestConnectionHistoryConcurrentSnapshot(t *testing.T) {
	h := new(ConnectionHistory)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for n := range 100 {
				h.record(n%2 == 0, time.Now())
				if _, err := json.Marshal(h); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if len(h.events) > 5 {
		t.Fatal("unbounded history")
	}
}

func TestConnectionHistoryConfiguredLimit(t *testing.T) {
	t.Cleanup(func() { SetClientHistoryLimit(5) })
	SetClientHistoryLimit(2)
	h := new(ConnectionHistory)
	for range 6 {
		h.record(true, time.Now())
		h.record(false, time.Now())
	}
	if len(h.events) != 2 {
		t.Fatal("configured cap ignored")
	}
	SetClientHistoryLimit(0)
	h.record(true, time.Now())
	if len(h.events) != 0 {
		t.Fatal("disabled history retained records")
	}
}

func TestLastSeenOnlyMovesForward(t *testing.T) {
	c := &Client{Id: 1}
	at := time.Date(2026, 10, 20, 1, 2, 3, 0, time.Local)
	c.MarkSeen(at)
	c.MarkSeen(at.Add(-time.Hour)) // clock set back
	if got := c.LastSeenTime(); got != "2026-10-20 01:02:03" {
		t.Fatalf("went backward: %q", got)
	}
	c.KeepSeen("2026-10-19 00:00:00") // an older file or copy
	c.KeepSeen("garbage")
	c.KeepSeen("")
	if got := c.LastSeenTime(); got != "2026-10-20 01:02:03" {
		t.Fatalf("older value replaced it: %q", got)
	}
	c.KeepSeen("2026-10-21 00:00:00")
	if got := c.LastSeenTime(); got != "2026-10-21 00:00:00" {
		t.Fatalf("later value ignored: %q", got)
	}
	fresh := &Client{Id: 2, LastOnlineTime: "not a time"}
	fresh.MarkSeen(at)
	if fresh.LastSeenTime() != "2026-10-20 01:02:03" {
		t.Fatal("unparsable value kept over a time")
	}
}

func TestRecordConnectionMarksSeen(t *testing.T) {
	c := &Client{Id: 1, ConnectionHistory: new(ConnectionHistory)}
	at := time.Date(2026, 10, 20, 1, 2, 3, 0, time.Local)
	c.RecordConnection(true, at)
	c.RecordConnection(false, at.Add(time.Minute))
	if got := c.LastSeenTime(); got != "2026-10-20 01:03:03" {
		t.Fatalf("last seen = %q", got)
	}
}
