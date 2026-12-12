package miniocir

import (
	"maps"
	"net/http"
	"sync"
	"time"
)

// Fault is a failure injected into requests that Match.
type Fault struct {
	// Match picks the requests. Nil matches every request.
	Match func(*http.Request) bool
	// Delay holds a matching request before it is answered or passed on.
	Delay time.Duration
	// Status answers a matching request with this status instead of passing
	// it on. Zero passes it on (after Delay).
	Status int
	// Header and Body go with Status.
	Header http.Header
	Body   []byte
	// Times limits how many requests the fault hits. Zero means no limit.
	Times int
}

// Faults is the set of failures a Server injects. The first fault that
// matches a request applies to it.
type Faults struct {
	mu    sync.Mutex
	rules []*rule
}

type rule struct {
	Fault

	hits int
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

func (fs *Faults) pick(r *http.Request) *Fault {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, x := range fs.rules {
		if x.Times > 0 && x.hits >= x.Times {
			continue
		}
		if x.Match != nil && !x.Match(r) {
			continue
		}
		x.hits++
		f := x.Fault
		return &f
	}
	return nil
}

func (fs *Faults) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f := fs.pick(r)
		if f == nil {
			next.ServeHTTP(w, r)
			return
		}
		if f.Delay > 0 {
			select {
			case <-time.After(f.Delay):
			case <-r.Context().Done():
				return
			}
		}
		if f.Status == 0 {
			next.ServeHTTP(w, r)
			return
		}
		maps.Copy(w.Header(), f.Header)
		w.WriteHeader(f.Status)
		_, _ = w.Write(f.Body)
	})
}
