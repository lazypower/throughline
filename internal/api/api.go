// Package api serves throughline's HTTP endpoints. It authenticates every
// request but the health check, bounds every body, decodes and encodes
// through continuity's contract package, and logs requests without headers
// or tokens.
package api

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/lazypower/continuity/throughline"
	"github.com/lazypower/throughline/internal/datadir"
	"github.com/lazypower/throughline/internal/mirror"
)

// Timeouts for the HTTP server: a stalled client cannot hold a connection.
const (
	ReadHeaderTimeout = 10 * time.Second
	ReadTimeout       = 10 * time.Minute
	IdleTimeout       = 2 * time.Minute
)

// NewServer returns an http.Server for addr with throughline's timeouts.
func NewServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		IdleTimeout:       IdleTimeout,
	}
}

type api struct {
	mirror *mirror.Mirror
	dir    *datadir.Dir
	log    *slog.Logger
}

// Handler returns the routes. Requests are logged to log by method, path,
// status, duration, and host_id; never by header or query.
func Handler(m *mirror.Mirror, dir *datadir.Dir, log *slog.Logger) http.Handler {
	a := &api{mirror: m, dir: dir, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+throughline.PathHealthz, a.healthz)
	mux.HandleFunc("POST "+throughline.PathRegister, a.register)
	mux.HandleFunc("POST "+throughline.PathManifest, a.authed(a.manifest))
	mux.HandleFunc("PUT "+throughline.PathMemories, a.authed(a.memories))
	mux.HandleFunc("GET "+throughline.PathMemory, a.authed(a.memory))
	mux.HandleFunc("POST "+throughline.PathTranscriptManifest, a.authed(a.transcriptManifest))
	mux.HandleFunc("PUT "+throughline.PathTranscripts+"{session_id}", a.authed(a.putTranscript))
	mux.HandleFunc("GET "+throughline.PathTranscripts+"{session_id}", a.authed(a.getTranscript))
	mux.HandleFunc("GET "+throughline.PathHosts, a.authed(a.hosts))
	mux.HandleFunc("POST "+throughline.PathSearch, a.authed(a.search))
	return a.logged(mux)
}

// recorder captures the status and the authenticated host for the request log.
type recorder struct {
	http.ResponseWriter
	status int
	hostID string
}

func (r *recorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (a *api) logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		a.log.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration", time.Since(start).Round(time.Millisecond),
			"host_id", rec.hostID,
		)
	})
}

// authed resolves the bearer token to a host before calling next.
func (a *api) authed(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hostID, err := a.mirror.Authenticate(r.Context(), bearer(r))
		if err != nil {
			a.fail(w, r, err)
			return
		}
		if rec, ok := w.(*recorder); ok {
			rec.hostID = hostID
		}
		next(w, r, hostID)
	}
}

func bearer(r *http.Request) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return strings.TrimSpace(token)
}

func (a *api) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "ok")
}

func (a *api) register(w http.ResponseWriter, r *http.Request) {
	enrollment, err := a.dir.EnrollmentToken()
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if token := bearer(r); token == "" || !mirror.TokensEqual(token, enrollment) {
		a.fail(w, r, mirror.ErrUnauthorized)
		return
	}
	var req throughline.RegisterRequest
	if !a.decode(w, r, throughline.MaxManifestBytes, &req) {
		return
	}
	token, err := a.mirror.Register(r.Context(), req.HostID, req.Hostname)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	if rec, ok := w.(*recorder); ok {
		rec.hostID = req.HostID
	}
	a.reply(w, throughline.RegisterResponse{APIToken: token})
}

func (a *api) manifest(w http.ResponseWriter, r *http.Request, hostID string) {
	var req throughline.Manifest
	if !a.decode(w, r, throughline.MaxManifestBytes, &req) {
		return
	}
	resp, err := a.mirror.Reconcile(r.Context(), hostID, req)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.reply(w, resp)
}

func (a *api) memories(w http.ResponseWriter, r *http.Request, hostID string) {
	var req throughline.MemoryBatch
	if !a.decode(w, r, throughline.MaxMemoryBatchBytes, &req) {
		return
	}
	if err := a.mirror.Put(r.Context(), hostID, req.Memories); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) memory(w http.ResponseWriter, r *http.Request, _ string) {
	uri := r.URL.Query().Get("uri")
	if _, _, err := throughline.ParseQualifiedURI(uri); err != nil {
		a.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	resp, err := a.mirror.Show(r.Context(), uri)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.reply(w, resp)
}

func (a *api) transcriptManifest(w http.ResponseWriter, r *http.Request, hostID string) {
	var req throughline.TranscriptManifest
	if !a.decode(w, r, throughline.MaxManifestBytes, &req) {
		return
	}
	need, err := a.mirror.TranscriptsNeeded(r.Context(), hostID, req)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.reply(w, throughline.TranscriptManifestResponse{Need: need})
}

func (a *api) putTranscript(w http.ResponseWriter, r *http.Request, hostID string) {
	id := r.PathValue("session_id")
	if !throughline.ValidSessionID(id) {
		a.writeError(w, http.StatusBadRequest, "invalid session_id")
		return
	}
	if !a.limit(w, r, throughline.MaxTranscriptBytes) {
		return
	}
	if err := a.mirror.PutTranscript(r.Context(), hostID, id, r.Body); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) getTranscript(w http.ResponseWriter, r *http.Request, _ string) {
	id := r.PathValue("session_id")
	if !throughline.ValidSessionID(id) {
		a.writeError(w, http.StatusBadRequest, "invalid session_id")
		return
	}
	f, err := a.mirror.OpenTranscript(r.Context(), id)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	if _, err := io.Copy(w, f); err != nil {
		a.log.Warn("send transcript", "session_id", id, "error", err)
	}
}

// hosts lists every other registered host; the caller is left out, as it is
// from search.
func (a *api) hosts(w http.ResponseWriter, r *http.Request, hostID string) {
	hosts, err := a.mirror.Hosts(r.Context())
	if err != nil {
		a.fail(w, r, err)
		return
	}
	resp := throughline.HostsResponse{Hosts: make([]throughline.Host, 0, len(hosts))}
	for _, h := range hosts {
		if h.HostID == hostID {
			continue
		}
		resp.Hosts = append(resp.Hosts, throughline.Host{Hostname: h.Hostname, LastSeen: h.LastSeen})
	}
	a.reply(w, resp)
}

func (a *api) search(w http.ResponseWriter, r *http.Request, hostID string) {
	var req throughline.SearchRequest
	if !a.decode(w, r, throughline.MaxManifestBytes, &req) {
		return
	}
	resp, err := a.mirror.Search(r.Context(), hostID, req.Query, req.Limit)
	if err != nil {
		a.fail(w, r, err)
		return
	}
	a.reply(w, resp)
}

// limit answers 413 at once when the declared length is over n, and
// otherwise stops reading the body at n.
func (a *api) limit(w http.ResponseWriter, r *http.Request, n int64) bool {
	if r.ContentLength > n {
		a.writeError(w, http.StatusRequestEntityTooLarge, "body too large")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, n)
	return true
}

func (a *api) decode(w http.ResponseWriter, r *http.Request, n int64, m throughline.Message) bool {
	if !a.limit(w, r, n) {
		return false
	}
	if err := throughline.Decode(r.Body, m); err != nil {
		if tooLarge(err) {
			a.writeError(w, http.StatusRequestEntityTooLarge, "body too large")
		} else {
			a.writeError(w, http.StatusBadRequest, err.Error())
		}
		return false
	}
	return true
}

func tooLarge(err error) bool {
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

func (a *api) reply(w http.ResponseWriter, m throughline.Message) {
	w.Header().Set("Content-Type", "application/json")
	if err := throughline.Encode(w, m); err != nil {
		a.log.Error("encode response", "error", err)
	}
}

// fail maps an error to a status. Unexpected errors are logged and answered
// with a generic message, so internals don't reach the client.
func (a *api) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, mirror.ErrUnauthorized):
		a.writeError(w, http.StatusUnauthorized, "unauthorized")
	case errors.Is(err, mirror.ErrNotFound):
		a.writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, mirror.ErrNotOwner):
		a.writeError(w, http.StatusForbidden, err.Error())
	case tooLarge(err):
		a.writeError(w, http.StatusRequestEntityTooLarge, "body too large")
	default:
		a.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		a.writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func (a *api) writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = throughline.Encode(w, throughline.ErrorResponse{Error: msg})
}
