package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"
)

// A request keeps one of the server's places while its body arrives. At most
// this many requests may wait for body data, so slow uploads always leave room
// for sign-in, status, signed-in pages and work that is already running.
const maxArrivingBodies = 32

// An authenticated caller gets longer than the server's own read timeout.
const bodyArrivalTimeout = 30 * time.Second

// It replaces read errors, whose text contains internal addresses.
var (
	errBodyTimeout  = errors.New("request body did not arrive in time")
	errBodyUnusable = errors.New("request body could not be read")
)

type bodyArrivals struct {
	mu      sync.Mutex
	waiting map[*requestBody]struct{}
}

// requestBody counts while a read waits for the network. arrivals.mu guards the
// second group of fields.
type requestBody struct {
	io.ReadCloser
	length   int64
	read     int64
	arrivals *bodyArrivals
	deadline func(time.Time) error

	sender  bodySender
	started time.Time
	dropped bool
	exempt  bool
}

// bodySender is the person, or the address before sign-in, and the key or
// session in use. A machine key belongs to the person who created it.
type bodySender struct{ identity, key string }

type requestBodyKey struct{}

func (s *Server) limitRequests(next http.Handler) http.Handler {
	places := make(chan struct{}, 64)
	arrivals := &bodyArrivals{waiting: map[*requestBody]struct{}{}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case places <- struct{}{}:
			defer func() { <-places }()
		default:
			problem(w, 503, "busy", "request concurrency limit reached; retry with backoff")
			return
		}
		if r.ContentLength != 0 && r.Body != nil && r.Body != http.NoBody {
			body := &requestBody{ReadCloser: r.Body, length: r.ContentLength, arrivals: arrivals, deadline: http.NewResponseController(w).SetReadDeadline, sender: bodySender{identity: "address " + s.visitorKey(r)}}
			r = r.WithContext(context.WithValue(r.Context(), requestBodyKey{}, body))
			r.Body = body
			w = &bodyResponse{ResponseWriter: w, body: body}
		}
		next.ServeHTTP(w, r)
	})
}

func arrivingBody(r *http.Request) *requestBody {
	body, _ := r.Context().Value(requestBodyKey{}).(*requestBody)
	return body
}

// from names who sends the body, once the credential is known to be valid.
func (b *requestBody) from(identity, key string) {
	if b == nil {
		return
	}
	b.arrivals.mu.Lock()
	defer b.arrivals.mu.Unlock()
	b.sender = bodySender{"identity " + identity, key}
	_ = b.deadline(time.Now().Add(bodyArrivalTimeout))
}

// limitedElsewhere is for handlers with their own small limit and deadline.
func (b *requestBody) limitedElsewhere() {
	if b == nil {
		return
	}
	b.arrivals.mu.Lock()
	defer b.arrivals.mu.Unlock()
	b.exempt = true
}

func (b *requestBody) Read(p []byte) (int, error) {
	if !b.arrivals.wait(b) {
		return 0, errBodyTimeout
	}
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	if !b.arrivals.arrived(b) {
		return 0, errBodyTimeout
	}
	var network net.Error
	switch {
	case errors.As(err, &network) && network.Timeout():
		return n, errBodyTimeout
	case errors.As(err, new(*net.OpError)):
		return n, errBodyUnusable
	}
	return n, err
}

// bodyResponse handles an answer that starts before the body was read. Go then
// first reads what is left of a body below 256 KiB. That wait must count too, or
// a request with an unused body keeps its place until the sender finishes. Small
// answers leave Go's buffer only after the handler, when the place is free.
type bodyResponse struct {
	http.ResponseWriter
	body    *requestBody
	written int
}

const (
	unusedBodyLimit = 256 << 10
	answerBuffer    = 2 << 10
)

func (w *bodyResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *bodyResponse) Write(p []byte) (int, error) {
	if w.written <= answerBuffer {
		if w.written += len(p); w.written > answerBuffer {
			w.body.skipRest()
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *bodyResponse) Flush() {
	w.body.skipRest()
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (b *requestBody) skipRest() {
	if b.length < 0 || b.length-b.read < unusedBodyLimit {
		_, _ = io.CopyN(io.Discard, b, unusedBodyLimit+1)
	}
}

func (a *bodyArrivals) wait(b *requestBody) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if b.dropped {
		return false
	}
	if b.exempt {
		return true
	}
	if b.started.IsZero() {
		b.started = time.Now()
	}
	if len(a.waiting) >= maxArrivingBodies {
		slowest := a.slowest(b.sender)
		slowest.dropped = true
		delete(a.waiting, slowest)
		// Interrupts its read. The deadline of the next request on the same
		// connection is set again by the HTTP server.
		_ = slowest.deadline(time.Unix(1, 0))
	}
	a.waiting[b] = struct{}{}
	return true
}

func (a *bodyArrivals) arrived(b *requestBody) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.waiting, b)
	return !b.dropped
}

// slowest picks the body that has been arriving longest from the person with the
// most waiting bodies, and there from the key with the most. So a few senders
// cannot push out everybody else, and a busy machine key gives way before the
// other keys and sessions of the person who created it.
func (a *bodyArrivals) slowest(newcomer bodySender) *requestBody {
	people, keys := map[string]int{newcomer.identity: 1}, map[bodySender]int{newcomer: 1}
	for b := range a.waiting {
		people[b.sender.identity]++
		keys[b.sender]++
	}
	return slices.MinFunc(slices.Collect(maps.Keys(a.waiting)), func(x, y *requestBody) int {
		return cmp.Or(
			cmp.Compare(people[y.sender.identity], people[x.sender.identity]),
			cmp.Compare(keys[y.sender], keys[x.sender]),
			x.started.Compare(y.started),
		)
	})
}

// slowBody answers when err means that the body stopped arriving.
func slowBody(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, errBodyTimeout) {
		return false
	}
	problem(w, http.StatusRequestTimeout, "body_timeout", "The request body did not arrive in time. Nothing was started. Send the request again.")
	return true
}

// decodeOne reads exactly one JSON value.
func decodeOne(decoder *json.Decoder, value any) error {
	if err := decoder.Decode(value); err != nil {
		if err == io.EOF {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	switch err := decoder.Decode(&struct{}{}); err {
	case io.EOF:
		return nil
	case nil:
		return errors.New("more than one JSON value")
	default:
		return err
	}
}
