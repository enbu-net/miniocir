package miniocir

import (
	"io"
	"net/http"
	"time"
)

// slices per second: a throttled body moves in tenths of its bandwidth.
const slicesPerSecond = 10

// throttle paces bytes at bps for the length of one request.
type throttle struct {
	bps int
	r   *http.Request
}

func (t throttle) chunk() int { return max(1, t.bps/slicesPerSecond) }

// pass waits as long as n bytes take; false means the request ended.
func (t throttle) pass(n int) bool {
	return sleep(t.r, time.Duration(n)*time.Second/time.Duration(t.bps))
}

type slowBody struct {
	io.ReadCloser

	t throttle
}

func (b *slowBody) Read(p []byte) (int, error) {
	if len(p) > b.t.chunk() {
		p = p[:b.t.chunk()]
	}
	n, err := b.ReadCloser.Read(p)
	if n > 0 && !b.t.pass(n) {
		return n, b.t.r.Context().Err()
	}
	return n, err
}

type slowWriter struct {
	http.ResponseWriter

	t throttle
}

func (w *slowWriter) Write(p []byte) (int, error) {
	written := 0
	rc := http.NewResponseController(w.ResponseWriter)
	for len(p) > 0 {
		// Wait before writing, so the last byte arrives when the
		// bandwidth allows it.
		part := p[:min(len(p), w.t.chunk())]
		if !w.t.pass(len(part)) {
			return written, w.t.r.Context().Err()
		}
		n, err := w.ResponseWriter.Write(part)
		written += n
		if err != nil {
			return written, err
		}
		_ = rc.Flush()
		p = p[n:]
	}
	return written, nil
}

// Unwrap lets http.ResponseController reach the connection's writer.
func (w *slowWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
