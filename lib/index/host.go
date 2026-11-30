package index

import (
	"slices"
	"strings"

	"github.com/djylb/portmux/hostmatch"
)

// DomainIndex maps host patterns to the ids of the entries that carry them.
type DomainIndex struct {
	m hostmatch.Map[[]int]
}

func NewDomainIndex() *DomainIndex { return &DomainIndex{} }

// hostPatterns returns the patterns under which an entry named host is
// indexed. Host entries may carry the legacy "*example.com", which stands for
// the domain and its subdomains; a name no pattern can express is not indexed.
func hostPatterns(host string) []string {
	ps, err := hostmatch.RewriteLegacyPattern(strings.ToLower(strings.TrimSpace(host)))
	if err != nil {
		return nil
	}
	return ps
}

func (x *DomainIndex) Add(host string, id int) {
	ps := hostPatterns(host)
	if len(ps) == 0 {
		return
	}
	_ = x.m.TryEdit(func(b *hostmatch.MapBuilder[[]int]) {
		for _, p := range ps {
			b.Update(p, func(old []int, _ bool) []int {
				if slices.Contains(old, id) {
					return old
				}
				return append(slices.Clip(old), id)
			})
		}
	})
}

func (x *DomainIndex) Remove(host string, id int) {
	ps := hostPatterns(host)
	if len(ps) == 0 {
		return
	}
	_ = x.m.TryEdit(func(b *hostmatch.MapBuilder[[]int]) {
		for _, p := range ps {
			old, ok := b.Get(p)
			if !ok || !slices.Contains(old, id) {
				continue
			}
			if rest := slices.DeleteFunc(slices.Clone(old), func(v int) bool { return v == id }); len(rest) > 0 {
				b.Set(p, rest)
			} else {
				b.Delete(p)
			}
		}
	})
}

// Lookup returns the ids of the entries whose pattern matches host.
func (x *DomainIndex) Lookup(host string) []int {
	var out []int
	snap := x.m.Load()
	host = strings.TrimSpace(host)
	if host == "" {
		// A request without a name still reaches an entry for "*".
		out = slices.Clone(mustGet(snap, "*"))
	}
	for _, ids := range snap.Matches(host) {
		for _, id := range ids {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out
}

func (x *DomainIndex) Destroy() {
	_ = x.m.TryEdit(func(b *hostmatch.MapBuilder[[]int]) {
		for p := range x.m.Load().All() {
			b.Delete(p)
		}
	})
}

func mustGet(s *hostmatch.Snapshot[[]int], pattern string) []int {
	ids, _ := s.Get(pattern)
	return ids
}
