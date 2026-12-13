package miniocir

import (
	"maps"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"
)

// Fault is a network condition or failure applied to requests that Match.
// Every fault that hits a request applies to it: delays add up, the lowest
// bandwidth wins, and the first fault that drops or answers the request ends
// it. So a slow, jittery link and an occasional outage can be set apart.
type Fault struct {
	// Match picks the requests. Nil matches every request. It runs while
	// the faults are locked, so it must not call Faults methods.
	Match func(*http.Request) bool
	// Probability is the chance that a matching request is hit. Zero, or one
	// and above, hits every matching request.
	Probability float64
	// Times limits how many requests the fault hits. Zero means no limit.
	Times int

	// Delay holds a hit request before it is passed on, as latency does.
	Delay time.Duration
	// Jitter adds a random extra delay below it.
	Jitter time.Duration
	// Bandwidth limits the request and response bodies to this many bytes
	// per second. Zero is unlimited.
	Bandwidth int

	// Drop closes the connection without an answer, as a reset or a lost
	// route does.
	Drop bool
	// Status answers a hit request with this status instead of passing it on.
	// Header and Body go with it.
	Status int
	Header http.Header
	Body   []byte
}

// Faults is the set of network conditions and failures a Server injects.
// Random choices come from one seeded source, so a seed (WithSeed) replays
// the same schedule for the same order of requests.
type Faults struct {
	mu    sync.Mutex
	rules []*rule
	rand  *rand.Rand
}

type rule struct {
	Fault

	hits int
}

// effect is what the faults that hit one request do to it.
type effect struct {
	delay     time.Duration
	bandwidth int
	end       *Fault // drops or answers the request
}

func newFaults(seed uint64) *Faults {
	//nolint:gosec // A reproducible fault schedule, not a secret.
	return &Faults{rand: rand.New(rand.NewPCG(seed, seed))}
}

// Add injects f until the returned function removes it.
func (fs *Faults) Add(f Fault) (remove func()) {
	r := &rule{Fault: f}
	fs.mu.Lock()
	fs.rules = append(fs.rules, r)
	fs.mu.Unlock()
	return func() {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		for i, x := range fs.rules {
			if x == r {
				fs.rules = append(fs.rules[:i], fs.rules[i+1:]...)
				return
			}
		}
	}
}

// Clear removes every fault.
func (fs *Faults) Clear() {
	fs.mu.Lock()
	fs.rules = nil
	fs.mu.Unlock()
}

func (fs *Faults) pick(r *http.Request) effect {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	var e effect
	for _, x := range fs.rules {
		if !fs.hits(x, r) {
			continue
		}
		x.hits++
		e.delay += x.Delay
		if x.Jitter > 0 {
			e.delay += time.Duration(fs.rand.Int64N(int64(x.Jitter)))
		}
		if x.Bandwidth > 0 && (e.bandwidth == 0 || x.Bandwidth < e.bandwidth) {
			e.bandwidth = x.Bandwidth
		}
		if e.end == nil && (x.Drop || x.Status != 0) {
			f := x.Fault
			e.end = &f
		}
	}
	return e
}

func (fs *Faults) hits(x *rule, r *http.Request) bool {
	if x.Times > 0 && x.hits >= x.Times {
		return false
	}
	if x.Match != nil && !x.Match(r) {
		return false
	}
	return x.Probability <= 0 || x.Probability >= 1 || fs.rand.Float64() < x.Probability
}

func (fs *Faults) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e := fs.pick(r)
		if !sleep(r, e.delay) {
			return
		}
		if e.end != nil && e.end.Drop {
			// The server closes the connection without writing an answer.
			panic(http.ErrAbortHandler) //nolint:forbidigo // net/http's way to drop a connection.
		}
		if e.end != nil {
			maps.Copy(w.Header(), e.end.Header)
			w.WriteHeader(e.end.Status)
			_, _ = w.Write(e.end.Body)
			return
		}
		if e.bandwidth > 0 {
			t := throttle{bps: e.bandwidth, r: r}
			r.Body = &slowBody{ReadCloser: r.Body, t: t}
			w = &slowWriter{ResponseWriter: w, t: t}
		}
		next.ServeHTTP(w, r)
	})
}

// sleep waits d unless the request ends first, and reports whether it
// waited the whole time.
func sleep(r *http.Request, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-r.Context().Done():
		return false
	}
}
