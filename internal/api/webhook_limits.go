package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// webhookLimits bounds what an anonymous sender can cost. A Git provider is only
// known by its signature, and behind some proxies it shares an address with
// everyone else. So the signature is checked first, and only a delivery that
// fails the check counts against its address.
type webhookLimits struct {
	failures *visitorLimit
	// signed bounds one connection whose secret has many senders.
	signed *visitorLimit
	// checks is the lane for an address that used up its failures. Its
	// deliveries are still checked, but only a few at a time.
	checks  chan struct{}
	reads   singleflight.Group
	mu      sync.Mutex
	secrets map[string]webhookSecret
}

type webhookSecret struct {
	data    map[string][]byte
	expires time.Time
}

func (l *webhookLimits) reset() {
	l.failures = newVisitorLimit(4096, 60, 3)
	l.signed = newVisitorLimit(4096, 600, 30)
	l.checks = make(chan struct{}, 2)
}

// checkWebhook waits for the caller's turn to have a signature checked. The
// caller must call done after the check, before it does any other work.
func (s *Server) checkWebhook(w http.ResponseWriter, r *http.Request) (done func(), ok bool) {
	if !s.webhooks.failures.spent(s.visitorKey(r)) {
		return func() {}, true
	}
	wait := time.NewTimer(3 * time.Second)
	defer wait.Stop()
	select {
	case s.webhooks.checks <- struct{}{}:
		return func() { <-s.webhooks.checks }, true
	case <-r.Context().Done():
	case <-wait.C:
	}
	webhookLimited(w)
	return nil, false
}

// refuseWebhook answers a delivery that was not proven to come from the provider.
func (s *Server) refuseWebhook(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	if !s.webhooks.failures.allow(s.visitorKey(r)) {
		webhookLimited(w)
		return
	}
	problem(w, status, code, message)
}

func webhookLimited(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	problem(w, 429, "rate_limit", "too many webhook deliveries; retry with backoff")
}

// defaultWebhookSecret keeps the secret of a default connection for a few
// seconds. It lives in Kubernetes, and an anonymous delivery must not be able to
// cause a cluster read each time.
func (s *Server) defaultWebhookSecret(ctx context.Context, provider string) (map[string][]byte, error) {
	l := &s.webhooks
	l.mu.Lock()
	kept, ok := l.secrets[provider]
	l.mu.Unlock()
	if ok && time.Now().Before(kept.expires) {
		return kept.data, nil
	}
	v, err, _ := l.reads.Do(provider, func() (any, error) {
		// One sender that hangs up must not fail the others that wait.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		all, err := s.sourceCredentials(ctx, provider)
		if err != nil {
			return nil, err
		}
		data := map[string][]byte{"webhook-secret": all["webhook-secret"]}
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.secrets == nil {
			l.secrets = map[string]webhookSecret{}
		}
		l.secrets[provider] = webhookSecret{data, time.Now().Add(5 * time.Second)}
		return data, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(map[string][]byte), nil
}

func (s *Server) forgetWebhookSecret(provider string) {
	s.webhooks.mu.Lock()
	delete(s.webhooks.secrets, provider)
	s.webhooks.mu.Unlock()
}

// githubSignatureOf reads the signature header. A header that cannot be a
// signature is refused before anything is looked up for it.
func githubSignatureOf(r *http.Request) ([]byte, bool) {
	value, ok := strings.CutPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256=")
	signature, err := hex.DecodeString(value)
	return signature, ok && err == nil && len(signature) == sha256.Size
}

func validGitHubSignature(secret, body, signature []byte) bool {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(signature, mac.Sum(nil))
}
