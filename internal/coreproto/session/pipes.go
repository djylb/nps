package session

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/djylb/nps/lib/connprofile"
	"github.com/djylb/nps/lib/logevent"
	"github.com/djylb/slogx"
	"github.com/quic-go/quic-go"
	"github.com/zmuxio/zmux-go"
	"github.com/zmuxio/zmux-go/zmuxquic"
)

// The pipes of a client session are kept by a zmux.SessionController
// (pipeKeeper): it joins the pipes the target asks for, picks their
// candidates by the Dialer's CarrierCache, which also cools the carriers
// that fail or drop soon, repairs a session that lost its pipes (resume,
// §3.8), and replaces a member by a much better candidate. What is left to
// npc is the target: one group per address (connprofile.MultiGroups),
// Count pipes over its carriers, and the record mode of each join (§3.2).

// firstConfigWait is how long a session waits for the first CONFIG, whose
// record decides the mode of every further pipe (§3.2), before it grows to
// its groups.
const firstConfigWait = 3 * time.Second

// recoveryConcurrency is how many carriers the npc process dials at a time
// for its controllers (recoveryGate).
const recoveryConcurrency = 128

func (d *Dialer) multi() bool { return d.cfg.Pipes == connprofile.PipesMulti }

// sessionPolicy is the capacity of a session of up to pipes pipes, whose joins
// authorize decides (nil: all are let in). zmux adds headroom for the pipes a
// replacement needs beside the one it replaces.
func sessionPolicy(authorize zmux.JoinAuthorizer, pipes int) zmux.SessionPolicy {
	return zmux.SessionPolicy{AuthorizeJoin: authorize, Limits: zmux.CapacityLimits{SteadyAttachments: max(pipes, 1)}}
}

// sessionConfig is the zmux configuration of session s. Every join takes its
// record mode from recordMode; joinReport learns how it went.
func (d *Dialer) sessionConfig(s *clientSession) *zmux.Config {
	cfg := boundBuffers(&zmux.Config{EnableDatagrams: true, MaxIncomingStreams: maxIncomingLinks, MaxLanes: maxLanesOf(d.cfg.MaxLanes), Scheduler: schedulerNamed(d.cfg.Scheduler),
		ResumeTimeout: d.resumeTimeout(), ClockDomain: d.domain, RecordPolicy: s.recordMode, JoinReport: s.joinReport, PeerQuality: true})
	cfg.Shaping = s.plan.sessionPolicy(zmux.RoleClient)
	if d.multi() {
		// Replacing a member by a better candidate needs room for one pipe
		// more.
		cfg.SessionPolicy = sessionPolicy(nil, max(connprofile.PipeCount(connprofile.MultiGroups(d.cfg.Candidates))+1, 2))
	}
	return cfg
}

// recoveryGate bounds the carriers that the sessions of the process dial at
// once, TLS handshake included, over every profile: a server that comes back
// sees the clients it lost in turns, not all of their handshakes together.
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

// recoveryDial is dialCarrier for a session's controller, under the gate.
func (d *Dialer) recoveryDial(ctx context.Context, c connprofile.Candidate) (carrier, error) {
	release, err := d.recovery.acquire(ctx)
	if err != nil {
		return carrier{}, err
	}
	defer release()
	return d.dialCarrier(ctx, c)
}

// event reports the suspensions of the session (zmux.Conn.HandleEvents: one
// at a time); one that comes once the session's callbacks drain is dropped.
// The controller repairs a suspended session.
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

// pathPreferences are the preferences of the pipes of c in a profile whose
// best tier is best: the tier as a priority counted from it, the weight, and
// standby: in both directions for a standby candidate, else in the
// direction c does not prefer (dirs), which the pipe still carries when no
// other pipe can.
func pathPreferences(c connprofile.Candidate, best int) (send, receive *zmux.PathPreference) {
	tier := uint64(max(c.Tier-best, 0))
	weight := uint64(1)
	if c.Weight > 0 {
		weight = uint64(c.Weight)
	}
	send = &zmux.PathPreference{Tier: tier, Weight: weight}
	receive = &zmux.PathPreference{Tier: tier, Weight: weight}
	switch {
	case c.Standby:
		send.Standby, receive.Standby = true, true
	case c.Dirs.Prefers() == connprofile.DirUp:
		receive.Standby = true
	case c.Dirs.Prefers() == connprofile.DirDown:
		send.Standby = true
	}
	return send, receive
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

// carrierKind is the zmux kind of the carriers of attempt c, the Kind of its
// controller candidate and the kind dialCarrier gives its pipes.
func carrierKind(c connprofile.Candidate) zmux.CarrierKind {
	switch c.Carrier {
	case "quic":
		return zmux.CarrierQUIC
	case "ws", "wss":
		return zmux.CarrierWebSocket
	case "http", "https":
		switch c.Kinds[0] {
		case connprofile.KindHTTP3:
			return zmux.CarrierHTTP3
		case connprofile.KindSplit:
			return zmux.CarrierSplit
		case connprofile.KindExchange:
			return zmux.CarrierExchange
		}
		return zmux.CarrierStream
	}
	return zmux.CarrierRaw
}

// cacheKey is the CarrierCache key of attempt c on network: one per attempt,
// since two attempts of an http candidate may share a kind (streaming over
// HTTP/1.1 and over h2).
func cacheKey(c connprofile.Candidate, network string) string { return c.Key() + "|" + network }

// controllerSeq numbers the controllers of the process: a controller's
// domain is unique in it.
var controllerSeq atomic.Uint64 //nolint:gochecknoglobals // zmux binds one controller per domain, process-wide

// pipeKeeper keeps the pipes of one session through its controller.
type pipeKeeper struct {
	s     *clientSession
	ctl   *zmux.SessionController
	sc    *zmux.SessionControl                       // nil until manage binds the session; under mu
	byID  map[zmux.CandidateID]connprofile.Candidate // the attempts the controller starts pipes on
	cands map[zmux.CandidateID]zmux.Candidate
	// per attempt key: the network and end-to-end TLS of its last carrier,
	// and the state of its Bound tries (recordMode); under mu
	nets    map[string]string
	secure  map[string]bool
	bound   map[string]int
	network string
	atts    []connprofile.Candidate
	groups  [][]connprofile.Candidate // of a multi-pipe session; nil for one pipe
	mu      sync.Mutex
}

// newKeeper makes the controller of the session started on boot: the
// attempts of the profile (of its multi-pipe members in multi mode) and boot,
// each a candidate that starts one pipe in both directions.
func newKeeper(s *clientSession, boot connprofile.Candidate) (*pipeKeeper, error) {
	d := s.d
	d.mu.Lock()
	pool := d.cfg.Candidates
	if d.multi() {
		pool = connprofile.MultiMembers(pool)
	}
	atts := d.attempts(pool)
	d.mu.Unlock()
	if !slices.ContainsFunc(atts, func(c connprofile.Candidate) bool { return c.Key() == boot.Key() }) {
		atts = append(atts, boot)
	}
	k := &pipeKeeper{s: s, atts: atts, network: d.network(), byID: map[zmux.CandidateID]connprofile.Candidate{}, cands: map[zmux.CandidateID]zmux.Candidate{},
		nets: map[string]string{}, secure: map[string]bool{}, bound: map[string]int{}}
	if d.multi() {
		k.groups = connprofile.MultiGroups(d.cfg.Candidates)
	}
	cands := make([]zmux.Candidate, len(atts))
	for i, c := range atts {
		id := zmux.CandidateID(c.Key())
		cands[i] = zmux.Candidate{ID: id, CacheKey: cacheKey(c, k.network), Kind: carrierKind(c), Tier: uint64(max(c.Tier, 0)), Standby: c.Standby,
			Attachments: []zmux.AttachmentSpec{{Directions: zmux.Both, Options: zmux.PipeOptions{Label: c.Key()}}}, Open: k.opener(c)}
		k.byID[id], k.cands[id] = c, cands[i]
	}
	ctl, err := zmux.NewSessionController(zmux.ControllerOptions{ClockDomain: d.domain, Cache: d.cache, Domain: "npc/" + d.Server() + "#" + strconv.FormatUint(controllerSeq.Add(1), 10),
		Candidates: cands, Limits: zmux.ControllerLimits{AttemptTimeout: d.cfg.Timeout}, Choice: zmux.ChoiceD160})
	if err != nil {
		return nil, err
	}
	k.ctl = ctl
	return k, nil
}

// onePipe is the target of a session of one pipe, over any attempt, and of
// a multi-pipe one until its first CONFIG: one pipe of the group of boot,
// over its attempts. A lost pipe is repaired over them by their rank.
func (k *pipeKeeper) onePipe(boot connprofile.Candidate) zmux.SessionTarget {
	q := zmux.MemberQuota{ID: "pipe", Count: 1, Directions: zmux.Both}
	for _, a := range k.atts {
		if k.groups == nil || a.Group == boot.Group {
			q.Candidates = append(q.Candidates, zmux.TargetCandidate{ID: zmux.CandidateID(a.Key())})
		}
	}
	return zmux.SessionTarget{Revision: 1, Groups: []zmux.GroupTarget{{ID: "pipe", Quotas: []zmux.MemberQuota{q}}}}
}

// groupTarget is the target of a multi-pipe session: per group Count pipes
// over the attempts of its candidates, by the preferences of the address;
// an auto group's pipes are not counted per carrier.
func (k *pipeKeeper) groupTarget() zmux.SessionTarget {
	heads := make([]connprofile.Candidate, len(k.groups))
	for i, g := range k.groups {
		heads[i] = g[0]
	}
	best := bestTier(heads)
	t := zmux.SessionTarget{Revision: 2}
	for _, g := range k.groups {
		q := zmux.MemberQuota{ID: "pipes", Count: g[0].Count, Directions: zmux.Both}
		send, receive := pathPreferences(g[0], best)
		for _, a := range k.atts {
			if a.Group == g[0].Group {
				q.Candidates = append(q.Candidates, zmux.TargetCandidate{ID: zmux.CandidateID(a.Key()), Send: send, Receive: receive})
			}
		}
		if len(q.Candidates) > 0 {
			t.Groups = append(t.Groups, zmux.GroupTarget{ID: zmux.GroupID("g" + strconv.Itoa(g[0].Group)), Quotas: []zmux.MemberQuota{q}})
		}
	}
	return t
}

// manage binds the session to the controller as soon as the server
// confirmed its first pipe, with that pipe (a member of boot) as its target,
// so that its loss is repaired from then on; a multi-pipe session grows to
// its groups once the first CONFIG has told the record mode (§3.2).
func (k *pipeKeeper) manage(ctx context.Context, boot connprofile.Candidate) {
	s := k.s
	sc := k.bind(ctx, boot)
	if sc == nil {
		return
	}
	k.mu.Lock()
	k.sc = sc
	k.mu.Unlock()
	if k.groups == nil {
		return
	}
	t := time.NewTimer(firstConfigWait)
	defer t.Stop()
	select {
	case <-s.configured:
	case <-t.C:
	case <-ctx.Done():
		return
	}
	target := k.groupTarget()
	if err := sc.SetTarget(target); err != nil {
		if ctx.Err() == nil {
			log.Warn("session pipes not grown", "carrier", boot.Carrier, "err", err)
		}
		return
	}
	k.watchQuality(ctx, sc, target)
}

// bind binds the session to the controller as soon as it can: once the
// server confirmed the first pipe, with it as a member of boot; once the
// first pipe carries nothing any more unconfirmed, without it, and the
// controller repairs the session at once. nil: the session or ctx ended first.
func (k *pipeKeeper) bind(ctx context.Context, boot connprofile.Candidate) *zmux.SessionControl {
	var last error
	for ctx.Err() == nil {
		v, err := k.s.zc.Capacity()
		if err != nil {
			return nil
		}
		confirmed := slices.ContainsFunc(v.Members, func(m zmux.MemberSnapshot) bool { return m.Complete && !m.Draining })
		lost := !slices.ContainsFunc(v.Members, func(m zmux.MemberSnapshot) bool { return m.Covered != 0 })
		if confirmed || lost {
			var opts []zmux.ManageOptions
			if confirmed {
				opts = []zmux.ManageOptions{{BootstrapCandidate: zmux.CandidateID(boot.Key())}}
			}
			sc, err := k.ctl.Manage(k.s.zc, k.onePipe(boot), opts...)
			if err == nil {
				return sc
			}
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			last = err // the members changed under it: look again
		}
		select {
		case <-v.Changed:
		case <-ctx.Done():
		}
	}
	if last != nil {
		log.Warn("session pipes not kept up", "carrier", boot.Carrier, "err", last)
	}
	return nil
}

// control is the binding of the session, nil until manage made it.
func (k *pipeKeeper) control() *zmux.SessionControl {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.sc
}

// close ends the controller: the session ended.
func (k *pipeKeeper) close() { _ = k.ctl.Close() }

// opener is the zmux.CarrierOpener of attempt c: a carrier, dialed under the
// gate of the process; zmux joins it (recordMode).
func (k *pipeKeeper) opener(c connprofile.Candidate) zmux.CarrierOpener {
	return func(ctx context.Context, _ zmux.OpenRequest) ([]zmux.PipeIO, error) {
		d := k.s.d
		dctx, cancel := context.WithTimeout(ctx, d.attemptTimeout(c))
		defer cancel()
		ca, err := d.recoveryDial(dctx, c)
		if err != nil {
			return nil, err
		}
		k.mu.Lock()
		k.nets[c.Key()], k.secure[c.Key()] = ca.network, ca.secure
		k.mu.Unlock()
		ca.pipe.Label = c.Key()
		return []zmux.PipeIO{ca.pipe}, nil
	}
}

// States of a Bound try of a join (pipeKeeper.bound).
const (
	boundTried  = 1 // Bound asked for, with Sealed to follow if it fails
	boundSealed = 2 // Sealed asked for after a Bound that did not join
)

// recordMode is zmux.Config.RecordPolicy: the mode of the first pipe, and for
// a join the mode of §3.2 per attempt and network, Sealed on a new carrier
// after a Bound that did not join, which shows only as the next join of
// that attempt.
func (s *clientSession) recordMode(in zmux.RecordPolicyInput) zmux.RecordMode {
	k := s.keep
	if in.IsFirstPipe || k == nil {
		return s.mode
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	secure, ok := k.secure[in.Label]
	if !ok {
		secure = in.Secure
	}
	d := s.d
	d.mu.Lock()
	failed := k.bound[in.Label] == boundTried || d.boundFailedLocked(in.Label+"|"+k.nets[in.Label])
	p := choose(d.record, secure, failed)
	d.mu.Unlock()
	switch {
	case p.mode == zmux.RecordBound && p.fallback:
		k.bound[in.Label] = boundTried
	case k.bound[in.Label] == boundTried:
		k.bound[in.Label] = boundSealed
	default:
		delete(k.bound, in.Label)
	}
	return p.mode
}

// joinReport is zmux.Config.JoinReport: a pipe that joined makes its
// attempt the last good one, and after a Bound that did not join records
// that Bound fails there.
func (s *clientSession) joinReport(c *zmux.Conn, r zmux.JoinReport) {
	pipe, err := r.Pipe, r.Err
	k := s.keep
	if err != nil || k == nil {
		return
	}
	p, ok := c.Pipe(pipe)
	if !ok {
		return
	}
	st, ok := p.Stats()
	if !ok || st.Label == "" {
		return
	}
	k.mu.Lock()
	state, network := k.bound[st.Label], k.nets[st.Label]
	delete(k.bound, st.Label)
	k.mu.Unlock()
	d := s.d
	d.mu.Lock()
	defer d.mu.Unlock()
	d.last = st.Label
	if state == boundSealed {
		d.noteBoundFailedLocked(st.Label + "|" + network)
	}
}

// dialQUICConn opens a QUIC connection, keeping -local_ip.
func (d *Dialer) dialQUICConn(ctx context.Context, addr string, t *tls.Config, q *quic.Config) (*quic.Conn, error) {
	if d.cfg.DialQUIC != nil {
		return d.cfg.DialQUIC(ctx, addr, t, q)
	}
	return quic.DialAddr(ctx, addr, t, q)
}

// dialQUIC opens a QUIC connection of its own for one carrier; the connection
// ends with its pipe.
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
