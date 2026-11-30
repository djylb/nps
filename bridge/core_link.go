package bridge

import (
	"context"
	"errors"
	"math"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/djylb/byterate"
	"github.com/djylb/holepunch"
	"github.com/djylb/holepunch/coord"
	"github.com/djylb/nps/internal/coreproto/coreapi"
	"github.com/djylb/nps/lib/conn"
	"github.com/djylb/nps/lib/logevent"
	"github.com/djylb/nps/lib/model"
	"github.com/djylb/nps/lib/netaddr"
	"github.com/djylb/nps/lib/proxy"
	"github.com/djylb/nps/lib/servercfg"
	"github.com/djylb/slogx"
)

// accessGuessBurst and accessGuessPerSecond bound the wrong access keys a
// client may try: past the burst its guesses are refused unchecked and not
// logged, so neither guessing nor the audit line scales with what it sends.
const (
	accessGuessBurst     = 20
	accessGuessPerSecond = 1
)

// guessBucket is one client's allowance of wrong access keys.
type guessBucket struct {
	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func (b *guessBucket) refill(now time.Time) {
	b.tokens = min(accessGuessBurst, b.tokens+now.Sub(b.last).Seconds()*accessGuessPerSecond)
	b.last = now
}

// guessesLeft reports whether client may try another access key.
func (s *Bridge) guessesLeft(client int) bool {
	v, ok := s.accessGuesses.Load(client)
	if !ok {
		return true
	}
	b := v.(*guessBucket)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(time.Now())
	return b.tokens >= 1
}

// spendGuess takes one wrong key off client's allowance.
func (s *Bridge) spendGuess(client int) {
	v, _ := s.accessGuesses.LoadOrStore(client, &guessBucket{tokens: accessGuessBurst, last: time.Now()})
	b := v.(*guessBucket)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(time.Now())
	b.tokens--
}

func accessRefused(client int, src netip.AddrPort, extra ...any) {
	args := append([]any{"src_ip", src.Addr().Unmap().String(), "src_port", int(src.Port()), "role", "secret", "client", client}, extra...)
	slogx.Emit(context.Background(), log, &logevent.AuthFailed, args...)
}

// coreResolveLink authorizes a visitor's LINK by its proof of the task's
// password (§9.1). It is the one place the core protocol reads a secret task;
// the task is checked again on every PIPE and PUNCH through the grant's Valid.
func (s *Bridge) coreResolveLink(client int, r coreapi.LinkResolve) (*coreapi.LinkGrant, error) {
	refused := coreapi.LinkNotAllowed()
	if len(r.AccessID) == 0 || !s.guessesLeft(client) {
		return nil, refused
	}
	accessID := slices.Clone(r.AccessID)
	find := func() *model.Tunnel {
		t := s.store.GetTaskByAccessID(accessID)
		if t == nil || t.View().Mode != "secret" {
			return nil
		}
		return t
	}
	t := find()
	if t == nil || !r.Verify([]byte(t.View().Password)) {
		s.spendGuess(client)
		accessRefused(client, r.Source, "reason", "bad_key")
		return nil, refused
	}
	if !t.Status || t.Client == nil {
		accessRefused(client, r.Source, "tunnel", t.Id, "route", t.LogRoute(), "reason", "disabled")
		return nil, refused
	}
	feature := servercfg.Current().Feature
	p := proxy.NewSecretPolicy(t, t.Route().Target, feature.AllowLocalProxy)
	// The server is the exit when the tunnel is served by it, or when the
	// visitor asked for it and the tunnel lets visitors (proxy to local).
	// A visitor asking without that goes to the provider.
	exit := p.LocalProxy || r.ServerExit && p.AllowLocal
	if r.ServerExit && !exit {
		log.Debug("local_proxy ignored: the tunnel does not proxy to local", "tunnel", t.Id, "client", client)
	}
	server := proxy.NewSecretServer(s, t, p, feature.AllowLocalProxy)
	// The LINK is admitted as a link would be; each PIPE then holds its slot.
	// A spent traffic quota leaves a provider link only the direct path,
	// which is counted, never limited.
	quotaOnly := !exit && (flowTraffic(t.Flow) || flowTraffic(t.Client.Flow)) && !flowExpired(t.Flow) && !flowExpired(t.Client.Flow)
	if !quotaOnly {
		release, err := server.AcquireForwarding(t.Client, t.ControlGroup())
		if err != nil {
			return nil, refused
		}
		release()
	}
	id := t.Id
	return &coreapi.LinkGrant{
		Tunnel:     t.Id,
		Provider:   t.Client.Id,
		ServerExit: exit,
		Policy:     linkPolicyOf(p),
		Valid: func() bool {
			c := find()
			if c == nil || c.Id != id || !c.Status || c.Client == nil {
				return false
			}
			// A spent traffic quota stops only the relay (RelayAllowed).
			return !flowExpired(c.Flow) && !flowExpired(c.Client.Flow)
		},
		RelayAllowed: func() bool {
			c := find()
			if c == nil || c.Client == nil {
				return true // Valid refuses it
			}
			return !c.View().NoRelay && !flowTraffic(c.Flow) && !flowTraffic(c.Client.Flow)
		},
		WatchRelay: func(changed func()) func() {
			// Tunnel edits revoke the link (RevokeSecretTunnel); the flows
			// change in place.
			a, b := t.Flow.Watch(changed), t.Client.Flow.Watch(changed)
			return func() { a(); b() }
		},
		ServeExit: func(_ context.Context, c net.Conn, network, target string, ack func() error) error {
			lk := conn.NewLink(exitLinkType(network), target, false, false, c.RemoteAddr().String(), true)
			lk.Option.NeedAck = true
			err := server.Serve(c, lk, func(net.Conn, time.Duration) error { return ack() })
			if errors.Is(err, proxy.ErrSecretDestDenied) || errors.Is(err, proxy.ErrSecretLinkRefused) || errors.Is(err, proxy.ErrForwardingRefused) {
				return coreapi.LinkNotAllowed()
			}
			return err
		},
		Admit: func(stop func()) (func(), error) {
			release, err := server.AcquireForwarding(t.Client, t.ControlGroup())
			if err != nil {
				return nil, err
			}
			unwatch := watchExpiry(stop, t.Flow, t.Client.Flow)
			return func() { unwatch(); release() }, nil
		},
		AddDirect: func(in, out uint64) { t.Flow.AddDirect(clampInt64(in), clampInt64(out)) },
		Limiters: func() (coreapi.Limiter, coreapi.Limiter) {
			g := t.ControlGroup()
			flows := []*model.Flow{t.Flow, t.Client.Flow}
			// The directions are the visitor's: its PIPE stands where the
			// connection to an npc stands in a relay.
			return newPipeLimiter(g.Writes(), flows, true), newPipeLimiter(g.Reads(), flows, false)
		},
	}, nil
}

// clampInt64 is n as the int64 a Flow counts in.
func clampInt64(n uint64) int64 { return int64(min(n, math.MaxInt64)) }

func flowExpired(f *model.Flow) bool {
	_, expired := f.Over()
	return expired
}

func flowTraffic(f *model.Flow) bool {
	traffic, _ := f.Over()
	return traffic
}

// watchExpiry calls stop when one of flows expires, until the function it
// returns is called.
func watchExpiry(stop func(), flows ...*model.Flow) func() {
	var stops []func() bool
	for _, f := range flows {
		if b := f.Budget(); b != nil {
			stops = append(stops, b.AfterExpiry(stop))
		}
	}
	return func() {
		for _, s := range stops {
			s()
		}
	}
}

// pipeLimiter is the rate limits, the quota and the counting of a relay
// (conn.CopyWaitGroup) for bytes the protocol forwards itself: reserved
// before they pass and counted at once, less what is given back, so a long
// PIPE counts while it runs.
type pipeLimiter struct {
	limit    byterate.Reserver
	counters []*byterate.Counter
	inbound  bool
}

func newPipeLimiter(rate byterate.Limiter, flows []*model.Flow, inbound bool) *pipeLimiter {
	limiters := []byterate.Limiter{rate}
	l := &pipeLimiter{inbound: inbound}
	for _, f := range flows {
		if b := f.Budget(); b != nil {
			limiters = append(limiters, b)
			l.counters = append(l.counters, f.Traffic())
		}
	}
	l.limit = byterate.NewHierarchy(limiters...)
	return l
}

func (l *pipeLimiter) Acquire(ctx context.Context, minBytes, maxBytes int64) (int64, error) {
	n, err := l.limit.Acquire(ctx, minBytes, maxBytes)
	l.count(n)
	return n, err
}

func (l *pipeLimiter) TryAcquire(minBytes, maxBytes int64) (int64, error) {
	n, err := l.limit.TryAcquire(minBytes, maxBytes)
	l.count(n)
	return n, err
}

// MaxBurstBytes is -1: Acquire takes the burst when it is less than minBytes.
func (l *pipeLimiter) MaxBurstBytes() int64 { return -1 }

func (l *pipeLimiter) Refund(n int64) {
	if n <= 0 {
		return
	}
	l.limit.Refund(n)
	l.count(-n)
}

// count adds n bytes, negative when given back, to the traffic counters.
func (l *pipeLimiter) count(n int64) {
	if n == 0 {
		return
	}
	for _, c := range l.counters {
		if l.inbound {
			c.Add(0, n)
		} else {
			c.Add(n, 0)
		}
	}
}

func exitLinkType(network string) string {
	switch network {
	case coreapi.NetworkUDP:
		return conn.LinkUDP
	case coreapi.NetworkUDP5:
		return conn.LinkUDP5
	}
	return conn.LinkTCP
}

// linkPolicyOf is p as the provider receives it (§9.1, §9.5).
func linkPolicyOf(p *proxy.SecretPolicy) coreapi.LinkPolicy {
	out := coreapi.LinkPolicy{NameDest: p.NameDest}
	switch p.TargetType {
	case model.TargetTCP:
		out.TargetType = coreapi.NetworkTCP
	case model.TargetUDP:
		out.TargetType = coreapi.NetworkUDP
	}
	for line := range strings.Lines(p.Targets) {
		if t := strings.TrimSpace(line); t != "" {
			out.Targets = append(out.Targets, netaddr.FormatAddress(t))
		}
	}
	out.Scope = scopeOfACL(p.DestAclMode, p.DestAclRules)
	return out
}

// scopeOfACL writes a task's destination list as rule text (§9.5).
func scopeOfACL(mode int, rules string) string {
	if mode != model.AclWhitelist && mode != model.AclBlacklist {
		return ""
	}
	var b strings.Builder
	for line := range strings.Lines(rules) {
		r := strings.TrimSpace(line)
		if r == "" || strings.HasPrefix(r, "#") {
			continue
		}
		if mode == model.AclBlacklist {
			b.WriteString("deny ")
		}
		b.WriteString(r)
		b.WriteByte('\n')
	}
	if b.Len() == 0 {
		if mode == model.AclWhitelist {
			return "deny *\n"
		}
		return ""
	}
	return b.String()
}

// coreCoordinate runs one punch of the core protocol over its control
// streams, which the core session already secures, on the same host as the
// old protocol's.
func (s *Bridge) coreCoordinate(ctx context.Context, p coreapi.PunchPair) {
	svc := s.p2p.Load()
	if svc == nil {
		_ = p.Visitor.Close()
		_ = p.Provider.Close()
		return
	}
	l := p2pLabels{tunnel: p.Tunnel, visitor: p.VisitorID, server: p.ProviderID}
	// visitorSig is the visitor's signal: Host.Open consumes (closes) it on
	// every outcome, so from the call on the host owns it; until then this
	// function.
	visitorSig := holepunch.StreamSignal(p.Visitor)
	visitorOwned := false
	defer func() {
		if !visitorOwned {
			_ = visitorSig.Close()
		}
	}()
	visitor := coord.Peer{ID: holepunch.PeerID("client:" + strconv.Itoa(p.VisitorID)), Signal: visitorSig,
		Addresses: p2pAddrs(p.Visitor, p.ServerAddr, true)}
	pp, release, err := svc.open(ctx, visitor, "client:"+strconv.Itoa(p.ProviderID), p.Background)
	visitorOwned = true
	if err != nil {
		_ = p.Provider.Close()
		svc.report(l, coord.PairResult{}, err)
		return
	}
	defer release()
	// providerSig is consumed (closed) by PendingPair.Join; until the call
	// this function owns it.
	providerSig := holepunch.StreamSignal(p.Provider)
	providerOwned := false
	defer func() {
		if !providerOwned {
			_ = providerSig.Close()
		}
	}()
	res, err := pp.Join(providerSig, coord.JoinOptions{Addresses: p2pAddrs(p.Provider, "", true)})
	providerOwned = true
	svc.report(l, res, err)
}
