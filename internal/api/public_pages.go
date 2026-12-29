package api

import (
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/hakopod/hakopod/internal/cluster"
)

// visitorLimit is a rate limit for routes that anyone can call. Its callers
// share nothing with sign-in and the API. When it is full, the longest idle of a
// few entries makes room, so a crowd never locks out the next visitor.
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
			l.evict()
		}
		b = bucket{at: now, tokens: l.burst}
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.perSec)
	b.at = now
	allowed := b.tokens >= 1
	if allowed {
		b.tokens--
	}
	l.buckets[key] = b
	return allowed
}

// visitorKey names who a public request counts against: the visitor behind the
// trusted proxy of the access policy, or the peer. One network usually owns a
// whole IPv6 /64, so its addresses count together.
func (s *Server) visitorKey(r *http.Request) string {
	client, err := netip.ParseAddr(requestIP(r))
	if err != nil {
		return ""
	}
	if s.Auth.DeploymentMode != cluster.DeploymentManagedCloud {
		if policy, _, _, err := s.accessPolicy(r.Context()); err == nil {
			if address, ok := clientAddress(r, policy); ok {
				client = address
			}
		}
	}
	if client = client.Unmap().WithZone(""); client.Is6() {
		return netip.PrefixFrom(client, 64).Masked().String()
	}
	return client.String()
}

// evict samples a few entries, because a full scan for every new visitor would
// make a flood expensive.
func (l *visitorLimit) evict() {
	var oldest string
	var at time.Time
	seen := 0
	for key, b := range l.buckets {
		if seen == 0 || b.at.Before(at) {
			oldest, at = key, b.at
		}
		if seen++; seen == 16 {
			break
		}
	}
	delete(l.buckets, oldest)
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
