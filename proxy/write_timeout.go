package proxy

import (
	"net/http"
	"time"
)

// withIdleWriteTimeout turns the server's absolute write timeout into an
// inactivity timeout. The server applies WriteTimeout once when the request
// starts; without refreshing it, long-lived streaming responses such as SSE
// are cut off even while data is actively flowing. Resetting the deadline on
// every write or flush keeps active streams alive while still timing out
// clients/backends that stop making progress.
func withIdleWriteTimeout(next http.Handler, timeout time.Duration) http.Handler {
	if timeout <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&idleWriteDeadlineWriter{
			ResponseWriter: w,
			timeout:        timeout,
		}, r)
	})
}

type idleWriteDeadlineWriter struct {
	http.ResponseWriter
	timeout time.Duration
}

func (w *idleWriteDeadlineWriter) refreshDeadline() {
	_ = http.NewResponseController(w.ResponseWriter).SetWriteDeadline(time.Now().Add(w.timeout))
}

func (w *idleWriteDeadlineWriter) Write(p []byte) (int, error) {
	w.refreshDeadline()
	return w.ResponseWriter.Write(p)
}

// FlushError lets http.ResponseController use this writer for streaming
// flushes, refreshing the deadline before flushing to the client.
func (w *idleWriteDeadlineWriter) FlushError() error {
	w.refreshDeadline()
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *idleWriteDeadlineWriter) Flush() {
	_ = w.FlushError()
}

func (w *idleWriteDeadlineWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
