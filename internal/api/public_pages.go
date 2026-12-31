package api

import (
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
)

// visitorLimit is a rate limit with a bounded table. Every group of routes has
// its own, so a crowd on one of them costs the others nothing. When the table is
// full, an entry makes room, so a crowd never locks out the next visitor.
type visitorLimit struct {
	size          int
	burst, perSec float64
	mu            sync.Mutex
	buckets       map[string]bucket
}

func newVisitorLimit(size int, burst, perSec float64) *visitorLimit {
	return &visitorLimit{size: size, burst: burst, perSec: perSec, buckets: map[string]bucket{}}
}

func (l *visitorLimit) allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= l.size {
			l.evict(now)
		}
		b = bucket{at: now, tokens: l.burst}
	}
	b.tokens = min(l.burst, l.refilled(b, now))
	b.at = now
	allowed := b.tokens >= 1
	if allowed {
		b.tokens--
	}
	l.buckets[key] = b
	return allowed
}

// spent reports whether the key has no request left, without using one.
func (l *visitorLimit) spent(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	return ok && l.refilled(b, time.Now()) < 1
}

// refilled may exceed the burst: the excess tells how long an entry is full.
func (l *visitorLimit) refilled(b bucket, now time.Time) float64 {
	return b.tokens + now.Sub(b.at).Seconds()*l.perSec
}

// visitorAddress is the visitor behind the trusted proxy of the access policy,
// or the peer.
func (s *Server) visitorAddress(r *http.Request) (netip.Addr, bool) {
	client, err := netip.ParseAddr(requestIP(r))
	if err != nil {
		return client, false
	}
	if s.Store != nil && s.Auth.DeploymentMode != cluster.DeploymentManagedCloud {
		if policy, _, _, err := s.accessPolicy(r.Context()); err == nil {
			if address, ok := clientAddress(r, policy); ok {
				client = address
			}
		}
	}
	return client.Unmap().WithZone(""), true
}

// visitorKey names who a request counts against. One network usually owns a
// whole IPv6 /64, so its addresses count together.
func (s *Server) visitorKey(r *http.Request) string {
	client, ok := s.visitorAddress(r)
	if !ok {
		return ""
	}
	if client.Is6() {
		return netip.PrefixFrom(client, 64).Masked().String()
	}
	return client.String()
}

// visitorCreator names a visitor in the shared tables by its networks, from a
// whole provider down to one address or IPv6 /64. One IPv6 customer often gets
// a /48, and a provider a /32, so the smallest network alone is no limit.
func (s *Server) visitorCreator(r *http.Request) string {
	client, ok := s.visitorAddress(r)
	if !ok {
		return s.creator("address:")
	}
	sizes := []int{16, 24, 32}
	if client.Is6() {
		sizes = []int{32, 48, 64}
	}
	names := make([]string, len(sizes))
	for i, bits := range sizes {
		names[i] = s.creator("address:" + netip.PrefixFrom(client, bits).Masked().String())
	}
	return strings.Join(names, ".")
}

// evict samples a few entries, because a full scan for every new visitor would
// make a flood expensive. The entry with the most requests left goes: forgetting
// it changes the least. A visitor at the limit keeps its entry, so filling the
// table with other addresses does not give that visitor a new burst.
func (l *visitorLimit) evict(now time.Time) {
	var fullest string
	most := 0.0
	seen := 0
	for key, b := range l.buckets {
		if tokens := l.refilled(b, now); seen == 0 || tokens > most {
			fullest, most = key, tokens
		}
		if seen++; seen == 16 {
			break
		}
	}
	delete(l.buckets, fullest)
}

const (
	statusPageFresh = 10 * time.Second
	statusPagesKept = 128
)

type renderedPage struct {
	body    []byte
	expires time.Time
}

// statusPageCache keeps rendered public pages for a few seconds. Only pages that
// exist are kept. Any change of a page empties it, and the generation keeps a
// read that started before the change from coming back afterwards.
type statusPageCache struct {
	mu         sync.Mutex
	generation uint64
	pages      map[string]renderedPage
}

func (c *statusPageCache) get(slug string) ([]byte, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if page, ok := c.pages[slug]; ok && time.Now().Before(page.expires) {
		return page.body, c.generation
	}
	return nil, c.generation
}

func (c *statusPageCache) put(slug string, body []byte, generation uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.generation {
		return
	}
	now := time.Now()
	if c.pages == nil {
		c.pages = map[string]renderedPage{}
	}
	if _, ok := c.pages[slug]; !ok && len(c.pages) >= statusPagesKept {
		var first string
		for key, page := range c.pages {
			if !now.Before(page.expires) {
				delete(c.pages, key)
			} else if first == "" || page.expires.Before(c.pages[first].expires) {
				first = key
			}
		}
		if len(c.pages) >= statusPagesKept {
			delete(c.pages, first)
		}
	}
	c.pages[slug] = renderedPage{body, now.Add(statusPageFresh)}
}

func (c *statusPageCache) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	c.pages = nil
}
