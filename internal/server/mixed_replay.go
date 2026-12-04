package server

import (
	"io"
	"net/http"
	"sync"
	"sync/atomic"
)

// mixedReplay lets the mixed-routing loop give every attempt its own reader
// over the request body, and closes the body as soon as no attempt can need it
// again. Closing a spooled body removes its temporary file and returns its
// request spool permit. Without this the permit would be held until the
// handler returns, which for a streamed response is the whole generation.
//
// The body is closed once both hold:
//   - the routing is final: the response to the client has started, so no
//     further attempt can start, or the routing loop has returned;
//   - no attempt is still reading the body.
type mixedReplay struct {
	body *countingBody

	mu      sync.Mutex
	reading int
	final   bool
	closed  bool
}

func newMixedReplay(body *countingBody) *mixedReplay {
	return &mixedReplay{body: body}
}

// reader returns a new reader over the complete request body. It counts as
// reading until it reaches the end or an error, or is closed. The transport
// closes a request body once it has sent it; the routing loop also closes the
// reader when its attempt returns.
func (m *mixedReplay) reader() *mixedReplayReader {
	m.update(func() { m.reading++ })
	return &mixedReplayReader{reader: m.body.replay(), owner: m}
}

// writer wraps the client response writer for one attempt. The first final
// header, body write or flush makes the routing final.
func (m *mixedReplay) writer(w http.ResponseWriter) *mixedReplayWriter {
	return &mixedReplayWriter{ResponseWriter: w, owner: m}
}

// finish records that no further attempt will start.
func (m *mixedReplay) finish() {
	m.update(func() { m.final = true })
}

func (m *mixedReplay) update(change func()) {
	m.mu.Lock()
	change()
	release := m.final && m.reading == 0 && !m.closed
	if release {
		m.closed = true
	}
	m.mu.Unlock()
	if release {
		_ = m.body.Close()
	}
}

type mixedReplayReader struct {
	reader io.Reader
	owner  *mixedReplay
	once   sync.Once
}

func (r *mixedReplayReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if err != nil {
		_ = r.Close()
	}
	return n, err
}

// Close ends this reader's claim on the body. It never fails and may be called
// more than once.
func (r *mixedReplayReader) Close() error {
	r.once.Do(func() { r.owner.update(func() { r.owner.reading-- }) })
	return nil
}

type mixedReplayWriter struct {
	http.ResponseWriter
	owner   *mixedReplay
	started atomic.Bool
}

// responseStarted reports whether this attempt has started the response to
// the client. A later attempt would write a second response, so the routing
// loop must not start one.
func (w *mixedReplayWriter) responseStarted() bool { return w.started.Load() }

func (w *mixedReplayWriter) start() {
	if w.started.CompareAndSwap(false, true) {
		w.owner.finish()
	}
}

func (w *mixedReplayWriter) WriteHeader(status int) {
	// Informational headers other than 101 leave the response open.
	if status < 100 || status > 199 || status == http.StatusSwitchingProtocols {
		w.start()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *mixedReplayWriter) Write(p []byte) (int, error) {
	w.start()
	return w.ResponseWriter.Write(p)
}

func (w *mixedReplayWriter) Flush() {
	_ = w.FlushError()
}

func (w *mixedReplayWriter) FlushError() error {
	w.start()
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *mixedReplayWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
