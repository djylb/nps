package session

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/djylb/nps/lib/connprofile"
	"github.com/djylb/nps/lib/logevent"
	"github.com/djylb/slogx"
	"github.com/djylb/timeshim"
	"github.com/quic-go/quic-go"
	"github.com/zmuxio/zmux-go"
	"github.com/zmuxio/zmux-go/zmuxquic"
)

// firstConfigWait is how long the pools wait for the first CONFIG, whose
// record decides the mode of every further pipe (§3.2).
const firstConfigWait = 3 * time.Second

func (d *Dialer) multi() bool { return d.cfg.Pipes == connprofile.PipesMulti }

// sessionConfig is the zmux configuration of session s. Resume (§3.8) needs a
// redial source: multi-pipe sessions have MaintainPipes, the others Redial.
func (d *Dialer) sessionConfig(s *clientSession) *zmux.Config {
	cfg := boundBuffers(&zmux.Config{EnableDatagrams: true, MaxIncomingStreams: maxIncomingLinks, MaxLanes: maxLanesOf(d.cfg.MaxLanes), Scheduler: schedulerNamed(d.cfg.Scheduler),
		ResumeTimeout: d.resumeTimeout()})
	cfg.HandshakeShaper = d.joinShape
	cfg.Shaper, cfg.ShapingBudget = s.plan.sessionShaper(s.boot)
	switch {
	case d.multi():
		// Rotating to a preferred kind and adopting a first pipe of an HTTP
		// candidate need room for one pipe more.
		cfg.MaxPipes = max(connprofile.PipeCount(connprofile.MultiGroups(d.cfg.Candidates))+1, 2)
	case cfg.ResumeTimeout > 0:
		cfg.Redial, cfg.RecordPolicy = s.redial, s.redialRecord
		// redial paces itself (redialWait); zmux adds no wait of its own.
		cfg.RedialBackoff = noRedialBackoff
	}
	return cfg
}

const (
	// redialFirst is the full-jitter window of the first redial of a
	// suspension: every client of a server that lost its network redials at
	// once, spread over it rather than in one burst.
	redialFirst = time.Second
	// redialMax caps the window of the later redials, each of which doubles
	// it.
	redialMax = time.Minute
	// recoveryConcurrency is how many recovery carriers the npc process
	// dials at a time (recoveryGate).
	recoveryConcurrency = 128
)

// noRedialBackoff leaves the pacing of Redial to redialWait: zmux's own
// backoff starts with an immediate call and has a ±20 % jitter only.
var noRedialBackoff = zmux.Backoff{Min: time.Nanosecond, Max: time.Nanosecond, Jitter: -1}

// recoveryGate bounds the carriers that recovering sessions dial at once,
// TLS handshake included, over every profile of the process: a server that
// comes back sees the clients it lost in turns, not all of their handshakes
// together.
type recoveryGate struct{ slots chan struct{} }

func newRecoveryGate(n int) *recoveryGate { return &recoveryGate{slots: make(chan struct{}, n)} }

// processRecovery is the gate of the npc process; a Dialer takes it unless a
// test gives it another.
var processRecovery = newRecoveryGate(recoveryConcurrency) //nolint:gochecknoglobals // process-wide budget by design

// acquire waits for a slot until ctx ends; release gives it back.
func (g *recoveryGate) acquire(ctx context.Context) (release func(), err error) {
	select {
	case g.slots <- struct{}{}:
		return func() { <-g.slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// recoveryDial is dialCarrier for a recovering session, under the gate.
func (d *Dialer) recoveryDial(ctx context.Context, c connprofile.Candidate) (carrier, error) {
	release, err := d.recovery.acquire(ctx)
	if err != nil {
		return carrier{}, err
	}
	defer release()
	return d.dialCarrier(ctx, c)
}

// redialWait is the wait before the next redial of s and counts it: the
// first of a suspension is in [0, redialFirst), each after a failure in a
// window twice the last, up to redialMax; redialDone starts over.
func (s *clientSession) redialWait() time.Duration {
	s.redialMu.Lock()
	n := s.redialTries
	s.redialTries++
	s.redialMu.Unlock()
	w := redialFirst
	for i := 0; i < n && w < redialMax; i++ {
		w *= 2
	}
	return time.Duration(s.d.jitter() * float64(min(w, redialMax)))
}

// redial gives zmux a new carrier for the only pipe of a session, the
// candidates in the order of Dial. zmux joins it right away with the mode of
// redialRecord, and calls again when that fails: a carrier that connected but
// did not join makes way for the candidate after it.
func (s *clientSession) redial(ctx context.Context, _ zmux.Direction) (zmux.PipeIO, error) {
	d := s.d
	if err := timeshim.Sleep(ctx, d.clock, s.redialWait()); err != nil {
		return zmux.PipeIO{}, err
	}
	d.mu.Lock()
	cands := d.attempts(d.cfg.Candidates)
	d.mu.Unlock()
	s.redialMu.Lock()
	tried := s.redialKey
	s.redialMu.Unlock()
	if i := slices.IndexFunc(cands, func(c connprofile.Candidate) bool { return c.Key() == tried }); i >= 0 {
		cands = append(cands[i+1:], cands[:i+1]...)
	}
	errs := []error{errors.New("no candidate can carry a pipe")}
	for _, c := range cands {
		dctx, cancel := context.WithTimeout(ctx, d.attemptTimeout(c))
		ca, err := d.recoveryDial(dctx, c)
		cancel()
		if err == nil {
			s.planRedial(c, ca)
			return ca.pipe, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	return zmux.PipeIO{}, errors.Join(errs...)
}

// planRedial picks the mode of §3.2 for a carrier about to be joined. A join
// shows its result only by zmux calling redial again, so an attempt in Bound
// that may fall back is followed, on that candidate and network, by one in
// Sealed.
func (s *clientSession) planRedial(c connprofile.Candidate, ca carrier) {
	key := c.Key() + "|" + ca.network
	s.redialMu.Lock()
	failed := s.redialBound[key]
	s.redialMu.Unlock()
	d := s.d
	d.mu.Lock()
	p := choose(d.record, ca.secure, failed || d.boundFailedLocked(key))
	d.mu.Unlock()
	s.redialMu.Lock()
	defer s.redialMu.Unlock()
	s.redialKey, s.redialMode = c.Key(), p.mode
	if p.mode == zmux.RecordBound && p.fallback {
		if s.redialBound == nil {
			s.redialBound = map[string]bool{}
		}
		s.redialBound[key] = true
	} else {
		delete(s.redialBound, key)
	}
}

// redialRecord is zmux.Config.RecordPolicy of a session that redials.
func (s *clientSession) redialRecord(zmux.RecordPolicyInput) zmux.RecordMode {
	s.redialMu.Lock()
	defer s.redialMu.Unlock()
	return s.redialMode
}

// redialDone is the end of a suspension: the candidate of the carrier that
// resumed the session is the last good one.
func (s *clientSession) redialDone() {
	s.redialMu.Lock()
	key := s.redialKey
	s.redialKey, s.redialBound, s.redialTries = "", nil, 0
	s.redialMu.Unlock()
	if key != "" {
		s.d.mu.Lock()
		s.d.last = key
		s.d.mu.Unlock()
	}
}

// event reports the suspensions of the session (zmux.Conn.HandleEvents: one
// at a time); one that comes once the session's callbacks drain is dropped.
func (s *clientSession) event(ev zmux.Event) {
	task, err := s.scope.Enter()
	if err != nil {
		return
	}
	defer task.End()
	switch ev.Kind {
	case zmux.EventSessionSuspended:
		s.suspendSince = time.Now()
		slogx.Emit(s.ctx, log, &logevent.SessionSuspended, "server", s.d.Server(), "carrier", s.carrier)
	case zmux.EventSessionResumed:
		s.redialDone()
		slogx.Emit(s.ctx, log, &logevent.SessionResumed, "server", s.d.Server(), "carrier", s.carrier, "dur_ms", time.Since(s.suspendSince).Milliseconds())
	default: // the pipe events are not logged here
	}
}

// schedulerNamed is the scheduler of a name of connprofile.Schedulers; any
// other name is affinity.
func schedulerNamed(name string) zmux.Scheduler {
	switch name {
	case connprofile.SchedulerSessionAffinity:
		return zmux.SchedulerSessionAffinity()
	case connprofile.SchedulerSpreadETA:
		return zmux.SchedulerSpreadETA()
	case connprofile.SchedulerSpreadRoundRobin:
		return zmux.SchedulerSpreadRoundRobin()
	case connprofile.SchedulerSpreadRateWeighted:
		return zmux.SchedulerSpreadRateWeighted()
	}
	return zmux.SchedulerAffinity()
}

// pipeOptions are the options of the pipes of c: the tier as a priority
// counted from the best tier in use, the weight, and standby: in both
// directions for a standby candidate, else in the direction c does not
// prefer, which the pipe still carries when no other pipe can.
func pipeOptions(c connprofile.Candidate, best int) zmux.PipeOptions {
	tier := uint64(max(c.Tier-best, 0))
	o := zmux.PipeOptions{Label: c.Key(), SendPriority: zmux.Set(tier), ReceivePriority: zmux.Set(tier)}
	if c.Weight > 0 {
		o.Weight = zmux.Set(uint64(c.Weight))
	}
	switch {
	case c.Standby:
		o.SendStandby, o.ReceiveStandby = zmux.Set(true), zmux.Set(true)
	case c.Dirs.Prefers() == connprofile.DirUp:
		o.ReceiveStandby = zmux.Set(true)
	case c.Dirs.Prefers() == connprofile.DirDown:
		o.SendStandby = zmux.Set(true)
	}
	return o
}

func bestTier(members []connprofile.Candidate) int {
	best, have := 0, false
	for _, m := range members {
		if !m.Standby && (!have || m.Tier < best) {
			best, have = m.Tier, true
		}
	}
	return best
}

// maintain keeps the pipes of every group up until the session ends: one
// pool per group (connprofile.MultiGroups), Count pipes over one candidate
// of it at a time. The group the session started on starts on the candidate
// it started on; the others pick theirs by rank (joinGroup). The first pipe
// belongs to the pool of its group, so that its loss is replaced like any
// other.
func (s *clientSession) maintain(ctx context.Context, boot connprofile.Candidate) {
	t := time.NewTimer(firstConfigWait)
	defer t.Stop()
	select {
	case <-s.configured:
	case <-t.C:
	case <-ctx.Done():
		return
	}
	for _, p := range planPools(connprofile.MultiGroups(s.d.cfg.Candidates), boot) {
		if p.kind == poolHTTP {
			s.maintainHTTP(ctx, p.m, p.o, p.booted)
			continue
		}
		s.maintainGroup(ctx, p, boot)
	}
}

// Kinds of pipe pool (poolPlan).
const (
	poolGroup = iota // over the candidates of a group by rank (maintainGroup)
	poolHTTP         // of one http candidate, zmux choosing the kind (maintainHTTP)
)

// poolPlan is the pool of one group.
type poolPlan struct {
	m      connprofile.Candidate // the candidate it starts on: the boot one, else the group's first
	g      []connprofile.Candidate
	o      zmux.PipeOptions
	kind   int
	booted bool // the session started on g, over m
}

// planPools returns the pool of each group. An http candidate the session
// started on, or written as such, has the pool of maintainHTTP; every other
// group, one candidate or the candidates of a type=auto address, picks
// among its own (poolGroup), starting on boot when the session started on it.
func planPools(groups [][]connprofile.Candidate, boot connprofile.Candidate) []poolPlan {
	heads := make([]connprofile.Candidate, len(groups))
	for i, g := range groups {
		heads[i] = g[0]
	}
	best := bestTier(heads)
	out := make([]poolPlan, 0, len(groups))
	for _, g := range groups {
		p := poolPlan{g: g, m: g[0]}
		if i := slices.IndexFunc(g, func(c connprofile.Candidate) bool { return c.Group == boot.Group && c.Raw == boot.Raw }); i >= 0 {
			p.m, p.booted = g[i], true
		}
		if p.m.HTTPCarrier() && (p.booted || !p.m.Auto) {
			p.kind = poolHTTP
		}
		p.o = pipeOptions(p.m, best)
		out = append(out, p)
	}
	return out
}

// maintainGroup keeps the pipes of the group of p.
func (s *clientSession) maintainGroup(ctx context.Context, p poolPlan, boot connprofile.Candidate) {
	sel := &groupPick{cands: p.g}
	var first atomic.Bool
	if p.booted {
		sel.cur = boot.Raw
		first.Store(true)
	}
	pool := zmux.PipePool{Count: p.m.Count, Options: p.o}
	pool.Join = func(ctx context.Context, _ *zmux.Conn, o zmux.PipeOptions) ([]*zmux.Pipe, error) {
		if first.CompareAndSwap(true, false) {
			pipes, err := s.adoptFirst(o)
			if err == nil {
				s.track(ctx, sel, pipes[0], autoKey(boot.Raw, s.d.network()))
			}
			return pipes, err
		}
		return s.joinGroup(ctx, sel, o)
	}
	s.wg.Go(func() {
		if err := s.zc.MaintainPipes(ctx, pool); err != nil && ctx.Err() == nil {
			log.Debug("pipe pool ended", "carrier", p.m.Carrier, "err", err)
		}
	})
}

// groupPick is the candidate a group's pool is on and the pipes it joined.
type groupPick struct {
	cur   string // Raw of the candidate in use, "" for none yet
	cands []connprofile.Candidate
	live  []*livePipe
	mu    sync.Mutex
}

// pipeView is what a group reads of its pipes (*zmux.Pipe).
type pipeView interface {
	Stats() (zmux.PipeStats, bool)
	Done() <-chan struct{}
}

// pipeHealth is whether a pipe is alive and usable, by the rules
// zmux.PipePool counts its members by (maintain.go pipeState): a pool keeps
// an alive pipe that is not usable and joins another beside it.
func pipeHealth(st *zmux.PipeStats) (alive, usable bool) {
	if st.Outbound == zmux.OutboundNone {
		return st.Inbound == zmux.InboundOpen || st.Inbound == zmux.InboundJoining, st.PeerAttached && st.Inbound == zmux.InboundOpen
	}
	return st.Outbound != zmux.OutboundFailed && st.Outbound != zmux.OutboundClosed,
		st.PeerAttached && st.Outbound == zmux.OutboundActive && st.ProbationUntil.IsZero()
}

// unusableGrace is how long a new pipe may take to become usable before it
// counts as failing.
const unusableGrace = 10 * time.Second

// pipeCheck is how often track looks at the state of a pipe.
const pipeCheck = 5 * time.Second

// livePipe is a pipe of a group whose failure is recorded once: its end, or
// its turning unusable within dropWindow of joining while the pool, which
// keeps it, joins another.
type livePipe struct {
	start   time.Time
	p       pipeView
	key     string
	ended   atomic.Bool
	usable  atomic.Bool // seen usable
	flagged atomic.Bool // counted as a quick failure
}

// check records what the state of l shows and reports whether it ended;
// closing is an end by the session.
func (l *livePipe) check(d *Dialer, closing bool) bool {
	if l.ended.Load() {
		return true
	}
	select {
	case <-l.p.Done():
		l.end(d, closing)
		return true
	default:
	}
	st, ok := l.p.Stats()
	alive, usable := false, false
	if ok {
		alive, usable = pipeHealth(&st)
	}
	if !alive {
		l.end(d, closing)
		return true
	}
	if usable {
		l.usable.Store(true)
		return false
	}
	age := d.now().Sub(l.start)
	if age < dropWindow && (l.usable.Load() || age >= unusableGrace) && l.flagged.CompareAndSwap(false, true) {
		d.noteQuickFail(l.key)
	}
	return false
}

// end records the end of l once; a pipe already counted as a quick failure
// adds nothing more, not even its uptime, which was not of use.
func (l *livePipe) end(d *Dialer, closing bool) {
	if l.ended.CompareAndSwap(false, true) && !l.flagged.Load() {
		d.noteEnded(l.key, d.now().Sub(l.start), closing)
	}
}

// track records the life of pipe p of key (livePipe.check), every pipeCheck
// and at each join of the group (reap), and a run of stableReset that clears
// its failures. An end by the session's is uptime only.
func (s *clientSession) track(ctx context.Context, sel *groupPick, p pipeView, key string) {
	d := s.d
	l := &livePipe{start: d.now(), p: p, key: key}
	sel.mu.Lock()
	sel.live = append(sel.live, l)
	sel.mu.Unlock()
	s.wg.Go(func() {
		stable := timeshim.NewTimer(d.clock, stableReset)
		defer stable.Stop()
		tick := timeshim.NewTicker(d.clock, pipeCheck)
		defer tick.Stop()
		for {
			select {
			case <-p.Done():
				l.end(d, ctx.Err() != nil)
				return
			case <-ctx.Done():
				l.end(d, true)
				return
			case <-tick.C:
				if l.check(d, ctx.Err() != nil) {
					return
				}
			case <-stable.C:
				if l.usable.Load() && !l.flagged.Load() {
					d.noteStable(key)
				}
			}
		}
	})
}

// reap records the state of the pipes of sel and forgets those that ended.
func (s *clientSession) reap(ctx context.Context, sel *groupPick) {
	sel.mu.Lock()
	defer sel.mu.Unlock()
	sel.live = slices.DeleteFunc(sel.live, func(l *livePipe) bool { return l.check(s.d, ctx.Err() != nil) })
}

// joinGroup joins one pipe of a group: its candidates in the order of
// pickLocked, each attempt of one before the next, skipping those cooling
// down. The one that joins is the group's candidate from then on; each that
// fails counts in its record and cools down, so the next pipe goes to the
// candidate after it. The pipes already up stay.
//
// When every candidate is cooling down, the join waits for the first
// cooldown to end and tries that candidate: slow, never stopped. A session
// with no pipe at all does not wait (connectivity first): it tries them in
// the order their cooldowns end.
//
// This pacing is on top of the pool's own backoff (zmux.PipePool.Backoff),
// which grows only with failed joins and starts over at a join that works:
// a carrier that joins and soon drops would be redialed at once by it alone.
func (s *clientSession) joinGroup(ctx context.Context, sel *groupPick, o zmux.PipeOptions) ([]*zmux.Pipe, error) {
	d := s.d
	s.reap(ctx, sel)
	network := d.network()
	sel.mu.Lock()
	cur := sel.cur
	sel.mu.Unlock()
	usable, wait := d.nextTry(sel.cands, cur, network, len(s.zc.Pipes()) > 0)
	if wait > 0 {
		if err := timeshim.Sleep(ctx, d.clock, wait); err != nil {
			return nil, err
		}
	}
	var errs []error
	for _, c := range usable {
		key := autoKey(c.Raw, network)
		d.mu.Lock()
		attempts := d.attempts([]connprofile.Candidate{c})
		d.mu.Unlock()
		for _, a := range attempts {
			ao := o
			ao.Label = a.Key()
			p, err := s.joinOne(ctx, a, ao)
			if err == nil {
				d.noteTry(key, true)
				sel.mu.Lock()
				if sel.cur != c.Raw && sel.cur != "" {
					log.Info("pipe group moved to another carrier", "from", sel.cur, "to", c.Raw)
				}
				sel.cur = c.Raw
				sel.mu.Unlock()
				s.track(ctx, sel, p, key)
				return []*zmux.Pipe{p}, nil
			}
			if ctx.Err() != nil {
				return nil, err
			}
			errs = append(errs, fmt.Errorf("%s: %w", a.Key(), err))
		}
		d.noteTry(key, false)
	}
	err := errors.Join(errs...)
	log.Debug("pipe join failed", "group", sel.cands[0].Group, "err", err)
	return nil, err
}

// adoptFirst gives the pipe the session started on the settings its pool
// would have given it.
func (s *clientSession) adoptFirst(o zmux.PipeOptions) ([]*zmux.Pipe, error) {
	pipes := s.zc.Pipes()
	if len(pipes) == 0 {
		return nil, errors.New("no first pipe")
	}
	p := pipes[0]
	_ = p.Update(zmux.PipeUpdate{SendPriority: o.SendPriority, ReceivePriority: o.ReceivePriority, Weight: o.Weight, SendStandby: o.SendStandby, ReceiveStandby: o.ReceiveStandby})
	return []*zmux.Pipe{p}, nil
}

// nextTry returns the candidates of a group to try for its next pipe, in
// order, and how long to wait first (joinGroup): those not cooling down by
// pickLocked; with all cooling, the one whose cooldown ends first once it
// has, or with no pipe in the session (havePipes false) all of them now, by
// the end of their cooldowns.
func (d *Dialer) nextTry(cands []connprofile.Candidate, cur, network string, havePipes bool) ([]connprofile.Candidate, time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	order := d.pickLocked(cands, cur, network)
	now := d.now()
	until := func(c connprofile.Candidate) time.Time { return d.peekLocked(autoKey(c.Raw, network), now).coolUntil }
	usable := slices.DeleteFunc(slices.Clone(order), func(c connprofile.Candidate) bool { return until(c).After(now) })
	if len(usable) > 0 {
		return usable, 0
	}
	slices.SortStableFunc(order, func(a, b connprofile.Candidate) int { return until(a).Compare(until(b)) })
	if havePipes {
		return order[:1], until(order[0]).Sub(now)
	}
	return order, 0
}

// joinOne is dialCandidate for a further pipe: the mode of §3.2 per candidate
// and network, and Sealed on a new carrier after a failing Bound.
func (s *clientSession) joinOne(ctx context.Context, m connprofile.Candidate, o zmux.PipeOptions) (*zmux.Pipe, error) {
	d := s.d
	ctx, cancel := context.WithTimeout(ctx, d.cfg.Timeout)
	defer cancel()
	ca, err := d.recoveryDial(ctx, m)
	if err != nil {
		return nil, err
	}
	key := m.Key() + "|" + ca.network
	d.mu.Lock()
	pl := choose(d.record, ca.secure, d.boundFailedLocked(key))
	d.mu.Unlock()
	o.RecordMode = zmux.Set(pl.mode)
	if pl.mode != zmux.RecordBound {
		return s.zc.AddPipe(ctx, ca.pipe, o)
	}
	bctx, bcancel := context.WithTimeout(ctx, boundLimit)
	p, err := s.zc.AddPipe(bctx, ca.pipe, o)
	bcancel()
	if err == nil || !pl.fallback || ctx.Err() != nil {
		return p, err
	}
	log.Debug("bound failed on a join, trying sealed", "carrier", m.Carrier, "err", err)
	if ca, err = d.recoveryDial(ctx, m); err != nil {
		return nil, err
	}
	o.RecordMode = zmux.Set(zmux.RecordSealed)
	if p, err = s.zc.AddPipe(ctx, ca.pipe, o); err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.noteBoundFailedLocked(key)
	d.mu.Unlock()
	return p, nil
}

// dialQUIC opens a QUIC connection of its own for one carrier; the connection
// ends with its pipe.
// dialQUICConn opens a QUIC connection, keeping -local_ip.
func (d *Dialer) dialQUICConn(ctx context.Context, addr string, t *tls.Config, q *quic.Config) (*quic.Conn, error) {
	if d.cfg.DialQUIC != nil {
		return d.cfg.DialQUIC(ctx, addr, t, q)
	}
	return quic.DialAddr(ctx, addr, t, q)
}

func (d *Dialer) dialQUIC(ctx context.Context, c connprofile.Candidate, t *tls.Config) (carrier, error) {
	q := zmuxquic.QUICConfig(&quic.Config{KeepAlivePeriod: 10 * time.Second, MaxIdleTimeout: 30 * time.Second})
	qc, err := d.dialQUICConn(ctx, c.Addr, t, q)
	if err != nil {
		return carrier{}, err
	}
	p, err := zmuxquic.ConnPipe(ctx, qc)
	if err != nil {
		_ = qc.CloseWithError(0, "")
		return carrier{}, err
	}
	p.R = &quicPipeReader{r: p.R, qc: qc}
	return carrier{pipe: p, secure: true, network: networkOf(qc.LocalAddr())}, nil
}

// quicPipeReader closes the QUIC connection of a pipe with the pipe, which
// the stream's own close does not. The other methods are the capabilities of
// the reading half.
type quicPipeReader struct {
	r  io.ReadCloser
	qc *quic.Conn
}

func (r *quicPipeReader) Read(p []byte) (int, error) { return r.r.Read(p) }

func (r *quicPipeReader) Close() error {
	err := r.r.Close()
	_ = r.qc.CloseWithError(0, "")
	return err
}

func (r *quicPipeReader) CarrierConn() any {
	if c, ok := r.r.(interface{ CarrierConn() any }); ok {
		return c.CarrierConn()
	}
	return nil
}

func (r *quicPipeReader) SetReadDeadline(t time.Time) error {
	if d, ok := r.r.(interface{ SetReadDeadline(time.Time) error }); ok {
		return d.SetReadDeadline(t)
	}
	return nil
}
