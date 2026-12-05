package bridge

import (
	"sync"
	"testing"
	"time"

	"github.com/djylb/nps/lib/model"
)

// A link that arrives while its client is briefly offline is held until the
// client is back, not refused; a disabled or unknown client, or one offline
// for longer than reconnectGrace, fails at once.
func TestAwaitClient(t *testing.T) {
	db := useTestDb(t)
	on := model.NewClient("await-on", false, false)
	on.Id, on.Status = 11, true
	off := model.NewClient("await-off", false, false)
	off.Id, off.Status = 12, false
	for _, c := range []*model.Client{on, off} {
		if err := db.NewClient(c); err != nil {
			t.Fatal(err)
		}
	}
	b := NewTunnel(db, &sync.Map{}, Options{CoreEntry: stubEntry{}, DisconnectTime: 30})
	sentinel := &Client{Id: on.Id}
	b.droppedAt.Store(on.Id, time.Now())

	t.Run("comes back", func(t *testing.T) {
		go func() {
			time.Sleep(3 * sourceGonePoll)
			b.Client.Store(on.Id, sentinel)
		}()
		defer b.Client.Delete(on.Id)
		v, ok := b.awaitClient(on.Id, 10*time.Second, nil)
		if !ok || v != sentinel {
			t.Fatalf("got %v, %v; want the client", v, ok)
		}
	})
	t.Run("stays away", func(t *testing.T) {
		if _, ok := b.awaitClient(on.Id, 3*sourceGonePoll, nil); ok {
			t.Fatal("a client that never came back was found")
		}
	})
	t.Run("source gone", func(t *testing.T) {
		start := time.Now()
		if _, ok := b.awaitClient(on.Id, time.Minute, func() bool { return true }); ok {
			t.Fatal("found a client")
		}
		if time.Since(start) > 10*time.Second {
			t.Fatal("did not stop when the source left")
		}
	})
	t.Run("offline long ago", func(t *testing.T) {
		b.droppedAt.Store(on.Id, time.Now().Add(-2*reconnectGrace))
		defer b.droppedAt.Store(on.Id, time.Now())
		start := time.Now()
		if _, ok := b.awaitClient(on.Id, time.Minute, nil); ok || time.Since(start) > time.Second {
			t.Fatal("waited for a client offline for long")
		}
	})
	for _, id := range []int{off.Id, 999} {
		start := time.Now()
		if _, ok := b.awaitClient(id, time.Minute, nil); ok {
			t.Fatalf("client %d: found", id)
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("client %d: waited for a client that may not connect", id)
		}
	}
}
