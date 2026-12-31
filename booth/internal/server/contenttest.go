package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/ContentRemixer/Contentremixer/booth/internal/contenttest"
)

// mountContentTest wires the interactive content-test + persona-validate routes
// (ISI-7359, plan §5). Both are behind the auth Middleware and reach the domain
// ONLY through the §6.3-gating contenttest.Store. A nil store (Booth built
// without the review DSN or a LiteLLM gateway) leaves the routes unmounted.
func (s *Server) mountContentTest(mux *http.ServeMux) {
	if s.contentTest == nil {
		return
	}
	mux.Handle("POST /v1/content-test", s.protect(s.runContentTest))
	mux.Handle("GET /v1/devrelpersonas/{name}/style-profile", s.protect(s.getStyleProfile))
	mux.Handle("POST /v1/devrelpersonas/{name}/validate", s.protect(s.validatePersona))

	// Style-profile synthesis (ISI-7361 D6, O6→O7). Mounted only when a LiteLLM
	// gateway is wired (CanSynthesize); the GET read route above is always
	// available so a previously-synthesized profile stays reviewable even on a
	// Booth built without the gateway.
	if s.contentTest.CanSynthesize() {
		mux.Handle("POST /v1/devrelpersonas/{name}/style-profile/synthesize", s.protect(s.synthesizeStyleProfile))
	}
}

func (s *Server) synthesizeStyleProfile(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	// Style synthesis is a minutes-long LLM call on the demo gateway; detach from
	// the request so a client/proxy disconnect cannot cancel it mid-flight
	// (ISI-8718/ISI-8722 "context canceled" root cause).
	ctx, cancel := detachLLMOp(r)
	defer cancel()
	sp, err := s.contentTest.Synthesize(ctx, sess, r.PathValue("name"))
	if err != nil {
		s.writeContentTestErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sp)
}

func (s *Server) getStyleProfile(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	sp, err := s.contentTest.GetProfile(r.Context(), sess, r.PathValue("name"))
	if err != nil {
		s.writeContentTestErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sp)
}

func (s *Server) runContentTest(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	var req contenttest.TestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// Interactive content test is an LLM call; detach so a disconnect cannot
	// cancel it mid-flight (ISI-8718/ISI-8722).
	ctx, cancel := detachLLMOp(r)
	defer cancel()
	out, err := s.contentTest.RunTest(ctx, sess, req)
	if err != nil {
		s.writeContentTestErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) validatePersona(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	sp, err := s.contentTest.Validate(r.Context(), sess, r.PathValue("name"))
	if err != nil {
		s.writeContentTestErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sp)
}

// writeContentTestErr maps the content-test gate's sentinels to HTTP codes:
// ErrForbidden → 403, ErrNotFound → 404, ErrBadRequest → 400, ErrRateLimited →
// 429, ErrStatusWrite → 503, anything else → 500 (logged — an LLM/DB fault, not
// a caller error).
func (s *Server) writeContentTestErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, contenttest.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, contenttest.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, contenttest.ErrStatusWrite):
		// The §6.3 gate admitted the caller, but the persona status write hit a
		// Kubernetes RBAC denial or transient apiserver fault the caller cannot
		// fix (ISI-7554/ISI-7568). Surface a clear, actionable 503 — NOT the bare
		// 500 the scrape leg emitted before ISI-7434 — so the UI shows "retry"
		// rather than "internal error".
		s.log.Warn("booth persona status write unavailable", slog.Any("err", err))
		writeError(w, http.StatusServiceUnavailable, "could not mark persona validated — a permission or transient backend error; please retry shortly")
	case errors.Is(err, contenttest.ErrNoExemplars):
		writeError(w, http.StatusConflict, "no accepted exemplars to synthesize a style from yet")
	case errors.Is(err, contenttest.ErrUpstream):
		writeError(w, http.StatusBadGateway, "style synthesis upstream error; try again shortly")
	case contenttest.IsRateLimited(err):
		writeError(w, http.StatusTooManyRequests, "rate limit exceeded; try again shortly")
	case contenttest.IsBadRequest(err):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.log.Error("booth content-test error", slog.Any("err", err))
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}
