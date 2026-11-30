package client

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/djylb/nps/internal/coreproto/coreapi"
	"github.com/djylb/timeshim"
)

func fixedReconnect() (*Reconnect, *timeshim.Fake) {
	c := timeshim.NewFake(time.Unix(1000, 0))
	return &Reconnect{clock: c, rnd: fracRand(0.5)}, c
}

func TestReconnectBackoff(t *testing.T) {
	r, c := fixedReconnect()
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	for _, w := range want {
		if d := r.Delay(); d != w {
			t.Fatalf("delay %v, want %v", d, w)
		}
	}
	for range 20 {
		r.Delay()
	}
	if d := r.Delay(); d != reconnectMax {
		t.Fatalf("delay %v, want the cap %v", d, reconnectMax)
	}

	// A session that ends quickly is a failure; the drain of one does not
	// skip the wait either.
	r.up()
	c.Advance(reconnectStable - time.Second)
	r.ended(fmt.Errorf("%w: x", coreapi.ErrDrained))
	if d := r.Delay(); d != reconnectMax {
		t.Fatalf("delay after a short session %v, want %v", d, reconnectMax)
	}

	// A stable session resets the backoff.
	r.up()
	c.Advance(reconnectStable)
	r.ended(errors.New("lost"))
	if d := r.Delay(); d != time.Second {
		t.Fatalf("delay after a stable session %v, want 1s", d)
	}

	// The drain of a stable session is redialed within the drain window,
	// fully jittered (0.5 of it here).
	r.up()
	c.Advance(reconnectStable)
	r.ended(fmt.Errorf("%w: x", coreapi.ErrDrained))
	if d := r.Delay(); d != reconnectDrainWindow/2 {
		t.Fatalf("delay after a drain %v, want %v", d, reconnectDrainWindow/2)
	}
	if d := r.Delay(); d != time.Second {
		t.Fatalf("delay after the drain's redial failed %v, want 1s", d)
	}
}

func TestReconnectJitter(t *testing.T) {
	r, _ := fixedReconnect()
	r.rnd = fracRand(0)
	if d := r.Delay(); d != 800*time.Millisecond {
		t.Fatalf("delay %v, want 800ms", d)
	}
}

func TestReconnectWaitEndsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if NewReconnect().Wait(ctx) {
		t.Fatal("Wait went on after the context ended")
	}
}

// TestReconnectDrainFullJitter checks the bounds of the wait after a drain:
// [0, reconnectDrainWindow).
func TestReconnectDrainFullJitter(t *testing.T) {
	for _, j := range []float64{0, 0.25, 0.999999} {
		r, c := fixedReconnect()
		r.rnd = fracRand(j)
		r.up()
		c.Advance(reconnectStable)
		r.ended(coreapi.ErrDrained)
		d := r.Delay()
		if d < 0 || d >= reconnectDrainWindow || d != time.Duration(j*float64(reconnectDrainWindow)) {
			t.Fatalf("jitter %v: delay %v, want %v in [0, %v)", j, d, time.Duration(j*float64(reconnectDrainWindow)), reconnectDrainWindow)
		}
	}
}

// fracRand draws the fraction it is of every range.
type fracRand float64

func (f fracRand) Int64N(n int64) int64 { return int64(float64(f) * float64(n)) }

// refusedDialer dials sessions that end at once with err, as a server that
// refuses the client after the handshake does.
type refusedDialer struct {
	err   error
	dials chan struct{}
}

type endedSession struct{ err error }

func (s endedSession) Carrier() string { return "tcp" }
func (s endedSession) Done() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}
func (s endedSession) Err() error   { return s.err }
func (s endedSession) Close() error { return nil }

func (d *refusedDialer) Dial(context.Context) (coreapi.ClientSession, error) {
	d.dials <- struct{}{}
	return endedSession{d.err}, nil
}
func (d *refusedDialer) Server() string { return "test" }

// A session the server refuses right after the dial is a failed connect: the
// next dial waits the backoff of the failures in a row, and does not follow
// at once.
func TestRunCoreRefusedSessionBacksOff(t *testing.T) {
	for name, cause := range map[string]error{
		"auth":    fmt.Errorf("%w: x", coreapi.ErrAuthClosed),
		"refused": fmt.Errorf("%w: x", coreapi.ErrRefused),
	} {
		t.Run(name, func(t *testing.T) {
			r, c := fixedReconnect()
			d := &refusedDialer{err: cause, dials: make(chan struct{}, 16)}
			ctx, cancel := context.WithCancel(WithReconnect(context.Background(), r))
			done := make(chan error, 1)
			go func() { done <- runCore(ctx, d, true, nil, nil) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			next := func() {
				t.Helper()
				select {
				case <-d.dials:
				case <-time.After(3 * time.Second):
					t.Fatal("no dial")
				}
			}
			next()
			select {
			case <-d.dials:
				t.Fatal("redialed at once after a refused session")
			case <-time.After(200 * time.Millisecond):
			}
			// Each failure doubles the wait: 1s, 2s, 4s.
			for _, w := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
				waitCore(t, "waiting", func() bool { return c.Pending() > 0 })
				c.Advance(w - time.Millisecond)
				select {
				case <-d.dials:
					t.Fatalf("redialed before %v", w)
				case <-time.After(100 * time.Millisecond):
				}
				c.Advance(time.Millisecond)
				next()
			}
		})
	}
}
