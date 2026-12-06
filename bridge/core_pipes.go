package bridge

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/djylb/nps/internal/coreproto/coreapi"
	"github.com/djylb/nps/lib/model"
)

// ClientLink summarizes how the core sessions of client id are carried now:
// the carriers of their pipes and their record modes. It reads the sessions,
// so it follows pipes joining and leaving. nil when the client has no core
// session.
func (s *Bridge) ClientLink(id int) *model.ClientLink {
	v, ok := s.Client.Load(id)
	if !ok {
		return nil
	}
	var carriers, records []string
	var list []model.PipeStat
	var rejects uint64
	drops := map[string]uint64{}
	found := false
	for _, node := range v.(*Client).nodeList() {
		if cs := node.coreSession(); cs != nil {
			found = true
			for _, p := range cs.Pipes() {
				carriers = append(carriers, p.Carrier)
				list = append(list, pipeStat(p))
			}
			rejects += cs.InjectionRejects()
			for r, n := range cs.DatagramDrops() {
				drops[r] += n
			}
			if r := cs.Record(); !slices.Contains(records, r) {
				records = append(records, r)
			}
		}
	}
	if !found {
		return nil
	}
	slices.Sort(records)
	return &model.ClientLink{Pipes: pipeSummary(carriers), PipeList: list, Records: records, InjectRejects: rejects, DatagramDrops: dropSummary(drops)}
}

// dropSummary lists drops by reason: "queue_overflow 12, expiry 3", the
// most first, ties by name; "" when there are none.
func dropSummary(drops map[string]uint64) string {
	names := make([]string, 0, len(drops))
	for r := range drops {
		names = append(names, r)
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(drops[b], drops[a]), cmp.Compare(a, b))
	})
	parts := make([]string, len(names))
	for i, r := range names {
		parts[i] = fmt.Sprintf("%s %d", r, drops[r])
	}
	return strings.Join(parts, ", ")
}

// pipeStat is p for the web pages: -1 for a loss or peer rate not known.
func pipeStat(p coreapi.PipeInfo) model.PipeStat {
	st := model.PipeStat{Carrier: p.Carrier, RTTMs: p.RTT.Milliseconds(), UpSec: int64(p.Attached.Seconds()),
		Sent: p.Sent, Received: p.Received, Rate: p.Rate, Standby: p.Standby, Health: p.Health, HealthReason: p.HealthReason,
		LossPct: -1, QDelayMs: p.QueueDelay.Milliseconds(), PeerRx: -1, Held: p.Held, IdleSec: int64(p.Idle.Seconds())}
	if p.HasLoss {
		st.LossPct = math.Round(p.Loss*1000) / 10
	}
	if p.HasPeerRx {
		st.PeerRx = int64(min(p.PeerRx, math.MaxInt64))
	}
	return st
}

// pipeSummary counts carriers: "tls×2 + quic", the most used first, ties by
// name.
func pipeSummary(carriers []string) string {
	count := map[string]int{}
	for _, c := range carriers {
		count[c]++
	}
	names := make([]string, 0, len(count))
	for n := range count {
		names = append(names, n)
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(count[b], count[a]), cmp.Compare(a, b))
	})
	parts := make([]string, len(names))
	for i, n := range names {
		if parts[i] = n; count[n] > 1 {
			parts[i] = fmt.Sprintf("%s×%d", n, count[n])
		}
	}
	return strings.Join(parts, " + ")
}
