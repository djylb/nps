package session

import (
	"bytes"

	"sync"
	"sync/atomic"

	"github.com/djylb/shapebundle"

	"github.com/djylb/nps/internal/coreproto/wire"
	"github.com/zmuxio/zmux-go"
	"github.com/zmuxio/zmux-go/seal"
	"github.com/zmuxio/zmux-go/shaping"
	"github.com/zmuxio/zmux-go/shaping/bundle"
)

// shapingPlan is a parsed bundle with the shapers of every carrier kind made
// (shapebundle.Profile), and its raw bytes, which npc receives as they are. It
// is immutable.
type shapingPlan struct {
	raw       []byte
	profile   *shapebundle.Profile
	handshake shaping.HandshakeShaper // by HandshakeView.Kind
}

func newShapingPlan(raw []byte) (*shapingPlan, error) {
	b, err := bundle.Parse(raw, bundle.ParseOptions{})
	if err != nil {
		return nil, err
	}
	// Every kind is compiled now: the factory runs under the session lock.
	pr, err := shapebundle.NewProfile(shapebundle.ProfileOptions{}, b)
	if err != nil {
		return nil, err
	}
	return &shapingPlan{raw: bytes.Clone(raw), profile: pr, handshake: pr.Handshake()}, nil
}

// sessionPolicy is the shaping policy of a session in role: the records of
// each pipe follow its own kind, the handshakes their kind's entry, and the
// budget the session_budget of the direction role sends. A nil p is no
// shaping.
func (p *shapingPlan) sessionPolicy(role zmux.Role) *zmux.ShapingPolicy {
	if p == nil {
		return nil
	}
	return p.profile.Policy(role)
}

// nestedPolicy is the policy of a nested session: the entry of its direct
// paths, and nothing on a relay, whose stream the outer session shapes. A nil
// p is no shaping.
func (p *shapingPlan) nestedPolicy(role zmux.Role) *zmux.ShapingPolicy {
	pol := p.sessionPolicy(role)
	if pol == nil {
		return nil
	}
	f, h := pol.Factory, pol.Handshake
	pol.Factory = func(sp zmux.ShapedPipe) shaping.Shaper {
		if !isDirectCarrier(sp.Carrier) {
			return nil
		}
		return f(sp)
	}
	// A handshake on a relay is no direct path's: planned by none.
	pol.Handshake = func(v *shaping.HandshakeView, u *shaping.UnitPlan) bool {
		return v.Kind != zmux.CarrierQUIC.String() || h(v, u)
	}
	return pol
}

// SetShaping replaces the bundle used with the clients whose switch is on, nil
// for none, and brings their sessions in line. A bundle that does not parse is
// ignored.
func (a *Acceptor) SetShaping(b []byte) {
	var p *shapingPlan
	if len(b) > 0 {
		var err error
		if p, err = newShapingPlan(b); err != nil {
			log.Warn("shaping bundle not applied", "err", err)
			return
		}
	}
	a.shaping.Store(p)
	a.mu.Lock()
	var all []*serverSession
	for _, l := range a.sess {
		all = append(all, l...)
	}
	a.mu.Unlock()
	for _, s := range all {
		s.kick()
	}
}

// shapingOn is the bundle of a client with switch on, before its capabilities
// are known.
func (a *Acceptor) shapingOn(on bool) *shapingPlan {
	if !on {
		return nil
	}
	return a.shaping.Load()
}

// shapingFor is the bundle of an admitted client: its switch is on and it
// advertised the capability (§13).
func (a *Acceptor) shapingFor(t *ticket, on bool) *shapingPlan {
	if !t.hello.HasCap(wire.CapShaping) {
		return nil
	}
	return a.shapingOn(on)
}

// follow makes p the session's shaping, if it is not already.
func (s *serverSession) follow(p *shapingPlan) {
	if s.t.plan.Swap(p) == p {
		return
	}
	if err := s.zc.SetShaper(p.sessionPolicy(zmux.RoleServer)); err != nil {
		log.Debug("shaping not applied", "err", err)
	}
}

// sessionConfig is zmux.ListenerConfig.SessionConfig: base, shaped from the
// first record when the client is to be.
func (a *Acceptor) sessionConfig(base *zmux.Config, admitted any) *zmux.Config {
	peer, ok := admitted.(*seal.Peer)
	if !ok {
		return nil
	}
	t, ok := peer.Value.(*ticket)
	if !ok {
		return nil
	}
	var p *shapingPlan
	if e := a.table.get(t.client); e != nil {
		p = a.shapingFor(t, e.Shaping)
	}
	t.plan.Store(p)
	cfg := base.Clone()
	cfg.Shaping = p.sessionPolicy(zmux.RoleServer)
	return cfg
}

// handshake plans the reply of the Establish whose Handle Resolve saw; a
// client's capabilities come in the message after it.
func (g *gate) handshake(v *shaping.HandshakeView, u *shaping.UnitPlan) bool {
	if g.entry == nil {
		return false
	}
	p := g.a.shapingOn(g.entry.Shaping)
	return p != nil && p.handshake(v, u)
}

// planSlot holds, for this process only, the latest bundle of a server and
// key, and the nested sessions that follow it: a first connection has none,
// the later ones start with it.
type planSlot struct {
	plan atomic.Pointer[shapingPlan]

	mu     sync.Mutex // serializes changes of plan and nested
	nested map[*nestedShaping]struct{}
}

var planSlots sync.Map // string -> *planSlot

func planSlotOf(key string) *planSlot {
	v, _ := planSlots.LoadOrStore(key, &planSlot{nested: map[*nestedShaping]struct{}{}})
	return v.(*planSlot)
}

func (d *Dialer) plan() *shapingPlan { return d.plans.plan.Load() }

func (d *Dialer) keepPlan(p *shapingPlan) { d.plans.keep(p) }

// keep makes p the bundle, and that of every nested session.
func (s *planSlot) keep(p *shapingPlan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.plan.Store(p)
	for n := range s.nested {
		n.follow(p)
	}
}

// handshake plans the handshake messages of nested sessions: those on a direct
// path, by the bundle at hand. true otherwise, so that none counts as
// unplanned.
func (s *planSlot) handshake(v *shaping.HandshakeView, u *shaping.UnitPlan) bool {
	if v.Kind != zmux.CarrierQUIC.String() {
		return true
	}
	if p := s.plan.Load(); p != nil {
		return p.handshake(v, u)
	}
	return true
}

// nestedShaping ties one nested session to the bundle of its end of the link.
type nestedShaping struct {
	slot *planSlot
	used atomic.Pointer[shapingPlan] // the bundle the session has
	zc   *zmux.Conn                  // set by attach; under slot.mu
	role zmux.Role                   // the nested session's: the visitor dials, the provider serves
}

func (d *Dialer) nestedShaping(role zmux.Role) *nestedShaping {
	return &nestedShaping{slot: d.plans, role: role}
}

// configure shapes the session cfg starts from its first record.
func (n *nestedShaping) configure(cfg *zmux.Config) *zmux.Config {
	p := n.slot.plan.Load()
	n.used.Store(p)
	cfg.Shaping = p.nestedPolicy(n.role)
	return cfg
}

// attach makes the started session follow the bundle, a change since configure
// included.
func (n *nestedShaping) attach(zc *zmux.Conn) {
	n.slot.mu.Lock()
	defer n.slot.mu.Unlock()
	n.zc = zc
	n.slot.nested[n] = struct{}{}
	n.follow(n.slot.plan.Load())
}

func (n *nestedShaping) detach() {
	n.slot.mu.Lock()
	defer n.slot.mu.Unlock()
	delete(n.slot.nested, n)
}

// follow makes p the session's bundle, with slot.mu held and the session
// attached.
func (n *nestedShaping) follow(p *shapingPlan) {
	if n.used.Swap(p) == p {
		return
	}
	if err := n.zc.SetShaper(p.nestedPolicy(n.role)); err != nil {
		log.Debug("nested shaping not applied", "err", err)
	}
}

// establishShape is the Shaper of the next Establish, nil without a bundle.
func establishShape(p *shapingPlan) shaping.HandshakeShaper {
	if p == nil {
		return nil
	}
	return p.handshake
}

// applyShaping follows the snapshot's shaping section; a bundle that does not
// parse is ignored, the session going on as it was.
func (s *clientSession) applyShaping(raw []byte) {
	var next *shapingPlan
	if len(raw) > 0 {
		if cur := s.d.plan(); cur != nil && bytes.Equal(raw, cur.raw) {
			next = cur
		} else {
			var err error
			if next, err = newShapingPlan(raw); err != nil {
				log.Warn("shaping bundle not applied", "err", err)
				return
			}
		}
	}
	s.d.keepPlan(next)
	if next == s.plan {
		return
	}
	s.plan = next
	if err := s.zc.SetShaper(next.sessionPolicy(zmux.RoleClient)); err != nil {
		log.Debug("shaping not applied", "err", err)
	}
}
