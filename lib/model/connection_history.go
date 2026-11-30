package model

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"
)

// ConnectionEvent pairs one connection with its confirmed disconnection.
// OfflineTime remains empty while online or when shutdown prevented recording it.
type ConnectionEvent struct {
	OnlineTime  string
	OfflineTime string
}

// ConnectionHistory keeps a bounded, concurrency-safe persisted session history.
type ConnectionHistory struct {
	mu     sync.RWMutex
	events []ConnectionEvent
	online bool
}

// historyLimit bounds the connection history kept per client; 0 keeps none.
var historyLimit atomic.Int64

func init() { historyLimit.Store(5) }

// SetClientHistoryLimit sets how many connections the history of each client
// keeps; 0 keeps none.
func SetClientHistoryLimit(n int) { historyLimit.Store(int64(max(n, 0))) }

func connectionHistoryLimit() int { return int(historyLimit.Load()) }

func (h *ConnectionHistory) trimLocked(limit int) {
	if limit == 0 {
		h.events = nil
		return
	}
	if len(h.events) > limit {
		h.events = append([]ConnectionEvent(nil), h.events[len(h.events)-limit:]...)
	}
}

func (h *ConnectionHistory) record(online bool, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	limit := connectionHistoryLimit()
	h.trimLocked(limit)
	if limit == 0 {
		h.online = false
		return
	}
	if h.online == online {
		return
	}
	h.online = online
	if online {
		h.events = append(h.events, ConnectionEvent{OnlineTime: now.Format("2006-01-02 15:04:05")})
	} else if len(h.events) > 0 {
		h.events[len(h.events)-1].OfflineTime = now.Format("2006-01-02 15:04:05")
	}
	h.trimLocked(limit)
}

func (h *ConnectionHistory) MarshalJSON() ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.trimLocked(connectionHistoryLimit())
	return json.Marshal(h.events)
}

func (h *ConnectionHistory) UnmarshalJSON(b []byte) error {
	// Accept the initial event-only format deployed before paired sessions.
	var stored []struct {
		OnlineTime, OfflineTime, Time string
		Online                        bool
	}
	if err := json.Unmarshal(b, &stored); err != nil {
		return err
	}
	events := make([]ConnectionEvent, 0, len(stored))
	for _, e := range stored {
		if e.OnlineTime != "" {
			events = append(events, ConnectionEvent{e.OnlineTime, e.OfflineTime})
		} else if e.Time != "" {
			if e.Online {
				events = append(events, ConnectionEvent{OnlineTime: e.Time})
			} else if len(events) > 0 {
				events[len(events)-1].OfflineTime = e.Time
			}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = events
	h.trimLocked(connectionHistoryLimit())
	// Never fill an old session's missing offline time after a server restart.
	h.online = false
	return nil
}

// RecordConnection records a connection or its end in the history and counts
// both as the client being seen.
func (s *Client) RecordConnection(online bool, now time.Time) {
	if s.Id <= 0 {
		return
	}
	s.MarkSeen(now)
	if s.ConnectionHistory == nil {
		return
	}
	s.ConnectionHistory.record(online, now)
}

const lastSeenLayout = "2006-01-02 15:04:05"

// LastSeenTime snapshots the legacy last-online value without changing its meaning.
func (s *Client) LastSeenTime() string {
	s.RLock()
	defer s.RUnlock()
	return s.LastOnlineTime
}

// MarkSeen updates the legacy last-online value used by full and live lists.
// The value only moves forward: an earlier time, as a clock set back gives,
// leaves it as it is.
func (s *Client) MarkSeen(now time.Time) {
	s.KeepSeen(now.Format(lastSeenLayout))
}

// KeepSeen moves the last-online value to seen if that is later. Replacing a
// client with an older copy, or loading an older file over a running one,
// uses it to keep the later of the two.
func (s *Client) KeepSeen(seen string) {
	s.Lock()
	defer s.Unlock()
	s.LastOnlineTime = laterSeen(s.LastOnlineTime, seen)
}

// laterSeen returns the later of two last-online values; a value that is not
// a time loses against one that is.
func laterSeen(a, b string) string {
	ta, ea := time.ParseInLocation(lastSeenLayout, a, time.Local)
	tb, eb := time.ParseInLocation(lastSeenLayout, b, time.Local)
	switch {
	case eb != nil:
		return a
	case ea != nil || tb.After(ta):
		return b
	}
	return a
}
