package api

import (
	"io"
	"net/http"
	"strconv"
	"time"
)

// logged writes a line about each request. Secrets are never logged: they are
// only in headers, which are left out.
func (s *Server) logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		l := &loggedWriter{ResponseWriter: w, idle: s.IdleTimeout}
		next.ServeHTTP(l, r)
		operation := r.Pattern // which has the names of things left out
		if operation == "" {
			operation = "none"
		}
		s.events().Requests.Observe(time.Since(start), operation, strconv.Itoa(l.status))
		line := []any{"method", r.Method, "path", r.URL.Path, "status", l.status, "account", l.account, "identity", l.method,
			"remote", r.RemoteAddr, "sent", l.sent, "ms", time.Since(start).Milliseconds()}
		if l.why != "" {
			line = append(line, "why", l.why)
		}
		s.Log.Info("request", line...)
	})
}

// loggedWriter notes what was sent. It also ends a download that has stopped
// making progress, by moving the deadline forward only as long as it does.
type loggedWriter struct {
	http.ResponseWriter
	idle    time.Duration
	status  int
	sent    int64
	account string
	method  string // of proving it
	why     string // it was refused, as the client was told
}

func (l *loggedWriter) WriteHeader(status int) {
	if l.status == 0 {
		l.status = status
	}
	l.ResponseWriter.WriteHeader(status)
}

func (l *loggedWriter) Write(p []byte) (int, error) {
	if l.status == 0 {
		l.status = http.StatusOK
	}
	if l.idle > 0 {
		// Before sending a refusal, the server may spend up to idle reading the
		// rest of a request. There must be time left to send it after that.
		_ = http.NewResponseController(l.ResponseWriter).SetWriteDeadline(time.Now().Add(2 * l.idle))
	}
	n, err := l.ResponseWriter.Write(p)
	l.sent += int64(n)
	return n, err
}

func (l *loggedWriter) Unwrap() http.ResponseWriter { return l.ResponseWriter }

// body reads an upload, ending it if no content arrives for too long.
type body struct {
	r    *http.Request
	c    *http.ResponseController
	idle time.Duration
}

func (b *body) Read(p []byte) (int, error) {
	if b.idle > 0 {
		_ = b.c.SetReadDeadline(time.Now().Add(b.idle))
	}
	n, err := b.r.Body.Read(p)
	if err == io.EOF {
		// Checking and storing a large file takes time, during which the
		// client rightly sends nothing.
		_ = b.c.SetReadDeadline(time.Time{})
	}
	return n, err
}
