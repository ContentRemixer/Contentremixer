package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/booth/internal/content"
)

// mountContent wires the content-collaboration routes (plan §3.2 B3). All are
// behind the auth Middleware; every handler reaches the domain ONLY through
// the §6.3-gating content.Store. A nil store (a server built without
// Postgres) leaves the routes unmounted rather than panicking.
func (s *Server) mountContent(mux *http.ServeMux) {
	if s.content == nil {
		return
	}
	mux.Handle("GET /v1/content", s.protect(s.listContents))
	// ISI-8063: recycle pipeline runs that never deposited a draft (hard
	// failures / in-flight), merged with deposited drafts by the Requests view.
	mux.Handle("GET /v1/pipeline-runs", s.protect(s.listPipelineRuns))
	// ISI-8310 (Phase-2 WS0): the active-agent-runs aggregate — tenant-wide
	// total + live-doc list (with per-doc queued/running split). WS1/WS2 index
	// `docs[]` by contentId for the content-list badge; the global popover reads
	// the top-level totals + docs. WS3's per-thread chip maps a single request's
	// `status` to a phase via appcontent.ActiveRunPhase.
	mux.Handle("GET /v1/active-runs", s.protect(s.activeRuns))
	mux.Handle("POST /v1/content", s.protect(s.createContent))
	mux.Handle("GET /v1/content/{id}", s.protect(s.getContent))
	mux.Handle("PUT /v1/content/{id}", s.protect(s.updateContent))
	mux.Handle("DELETE /v1/content/{id}", s.protect(s.deleteContent))
	mux.Handle("POST /v1/content/{id}/findings/waive", s.protect(s.waiveFinding))
	// ISI-8179 S1: Google-Docs-style revision history for a draft.
	// ISI-8455 (WS B4): read-only MemKeys work-done history for this draft.
	mux.Handle("GET /v1/content/{id}/prior-work", s.protect(s.contentPriorWork))
	mux.Handle("GET /v1/content/{id}/revisions", s.protect(s.listRevisions))
	mux.Handle("GET /v1/content/{id}/revisions/{revId}", s.protect(s.getRevision))
	mux.Handle("POST /v1/content/{id}/revisions/{revId}/restore", s.protect(s.restoreRevision))
	mux.Handle("GET /v1/content/{id}/comments", s.protect(s.listComments))
	mux.Handle("POST /v1/content/{id}/comments", s.protect(s.createComment))
	mux.Handle("POST /v1/content/{id}/comments/{commentId}/resolve", s.protect(s.resolveComment))
	mux.Handle("POST /v1/content/{id}/comments/{commentId}/assign", s.protect(s.assignComment))
	mux.Handle("GET /v1/content/{id}/reviews", s.protect(s.listReviews))
	mux.Handle("POST /v1/content/{id}/reviews", s.protect(s.createReview))
	mux.Handle("POST /v1/content/{id}/reviews/{threadId}/resolve", s.protect(s.resolveReview))
	// ISI-8280: per-reviewer persisted ship/no-ship verdicts (spec §9 item 4).
	mux.Handle("GET /v1/content/{id}/verdicts", s.protect(s.listVerdicts))
	mux.Handle("POST /v1/content/{id}/verdicts", s.protect(s.submitVerdict))
	// Agent-request work queue (ISI-7820). The /v1/agent-requests names are the
	// generalized surface; the /v1/illustration-requests names are kept as
	// back-compat aliases to the same handlers so the existing illustration
	// flow and any in-flight clients keep working.
	for _, prefix := range []string{"/v1/agent-requests", "/v1/illustration-requests"} {
		mux.Handle("GET "+prefix, s.protect(s.listIllustrationRequests))
		mux.Handle("POST "+prefix, s.protect(s.createIllustrationRequest))
		mux.Handle("GET "+prefix+"/{id}", s.protect(s.getIllustrationRequest))
		mux.Handle("PATCH "+prefix+"/{id}", s.protect(s.updateIllustrationRequest))
	}
	// ISI-8207 (Phase 1 BE): serve a delivered design asset's bytes by URL. The
	// asset is stored as a blob (booth.attachments), NOT base64-inlined into a
	// comment — so a delivered design is retrievable without parsing prose.
	mux.Handle("GET /v1/attachments/{id}", s.protect(s.getAttachment))
}

// getAttachment streams one stored asset's bytes with its content type (ISI-8207).
// §6.3 is enforced through the gate on the owning draft; the bytes are written
// raw, never base64-encoded back into JSON.
//
// It serves through http.ServeContent so a Range request is honoured with a 206
// Partial Content response (ISI-8365) — required for <video> seeking/streaming
// of a stored video/mp4 blob. A full GET (no Range) still returns the whole blob
// as a 200, so existing image/* assets are served byte-identically.
func (s *Server) getAttachment(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	a, err := s.content.GetAttachment(r.Context(), sess, r.PathValue("id"))
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	mime := a.Mime
	if mime == "" {
		mime = "application/octet-stream"
	}
	// Set Content-Type first so ServeContent serves the STORED mime (e.g.
	// video/mp4) rather than re-sniffing the bytes.
	w.Header().Set("Content-Type", mime)
	// Immutable blob (id is content-derived), so it is safe to cache hard.
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	// ServeContent adds Accept-Ranges, satisfies a Range header (206 +
	// Content-Range, or 416 when unsatisfiable), and honours If-Range /
	// If-Modified-Since against the blob's immutable created_at. An empty name
	// skips extension-based content sniffing (we already set the type).
	http.ServeContent(w, r, "", a.CreatedAt, bytes.NewReader(a.Bytes))
}

func (s *Server) listContents(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	out, err := s.content.ListContents(r.Context(), sess)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	if out == nil {
		out = []appcontent.Content{}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) listPipelineRuns(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	out, err := s.content.ListRuns(r.Context(), sess)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	if out == nil {
		out = []appcontent.RunRecord{}
	}
	writeJSON(w, http.StatusOK, out)
}

// activeRuns serves the Phase-2 WS0 active-agent-runs aggregate (ISI-8310). The
// summary is a single object (never nil): its Docs slice is the per-document
// aggregate the content-list badge indexes by contentId, and the top-level
// totals feed the global "agents working" popover.
func (s *Server) activeRuns(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	out, err := s.content.ActiveRunsSummary(r.Context(), sess)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createContent(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	var req content.CreateContentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	c, err := s.content.CreateContent(r.Context(), sess, req)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) getContent(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	c, err := s.content.GetContent(r.Context(), sess, r.PathValue("id"))
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) updateContent(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	var req content.UpdateContentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	c, err := s.content.UpdateContent(r.Context(), sess, r.PathValue("id"), req)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// waiveFinding records a reviewer's explicit waiver of one scrub finding so it
// stops blocking the approval→publish gate (C4, ISI-7972). The gate predicate
// lives in app/content (UnresolvedFindings); this route persists the human
// decision the publish action then reads.
func (s *Server) waiveFinding(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	var req content.WaiveFindingRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	c, err := s.content.WaiveFinding(r.Context(), sess, r.PathValue("id"), req)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// listRevisions returns a draft's revision history (metadata only, newest-first).
func (s *Server) listRevisions(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	out, err := s.content.ListRevisions(r.Context(), sess, r.PathValue("id"))
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	if out == nil {
		out = []appcontent.Revision{}
	}
	writeJSON(w, http.StatusOK, out)
}

// getRevision returns one snapshot (with its body) by revision number.
func (s *Server) getRevision(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	revNo, err := strconv.Atoi(r.PathValue("revId"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "revision id must be an integer")
		return
	}
	out, err := s.content.GetRevision(r.Context(), sess, r.PathValue("id"), revNo)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// restoreRevision non-destructively restores a snapshot as a new head revision
// and returns the updated draft.
func (s *Server) restoreRevision(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	revNo, err := strconv.Atoi(r.PathValue("revId"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "revision id must be an integer")
		return
	}
	out, err := s.content.RestoreRevision(r.Context(), sess, r.PathValue("id"), revNo)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteContent(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	if err := s.content.DeleteContent(r.Context(), sess, r.PathValue("id")); err != nil {
		s.writeContentErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) listComments(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	out, err := s.content.ListComments(r.Context(), sess, r.PathValue("id"))
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out) // nil marshals as null; the client treats it as []
}

func (s *Server) createComment(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	var req content.CreateCommentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	c, err := s.content.CreateComment(r.Context(), sess, r.PathValue("id"), req)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, c)
}

// resolveComment toggles one inline comment's resolved flag (ISI-7821 P4,
// distinct from the review-THREAD resolve). The optional body {"resolved":bool}
// defaults to resolving; an absent/empty body resolves, and {"resolved":false}
// reopens.
func (s *Server) resolveComment(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	resolved := true
	var req content.ResolveCommentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Resolved != nil {
		resolved = *req.Resolved
	}
	c, err := s.content.ResolveComment(r.Context(), sess, r.PathValue("id"), r.PathValue("commentId"), resolved)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// assignComment sets or clears a comment thread's assignee (ISI-8261 WS1). The
// body is {"assignee": {kind,ref,label}} to assign, or {"assignee": null} (or an
// empty body) to unassign. Only the thread owner or an admin may (re)assign.
func (s *Server) assignComment(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	var req content.AssignCommentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	c, err := s.content.AssignComment(r.Context(), sess, r.PathValue("id"), r.PathValue("commentId"), req.Assignee)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (s *Server) listReviews(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	out, err := s.content.ListReviewThreads(r.Context(), sess, r.PathValue("id"))
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createReview(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	var req content.CreateReviewRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	t, err := s.content.CreateReview(r.Context(), sess, r.PathValue("id"), req)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

func (s *Server) resolveReview(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	t, err := s.content.ResolveReviewThread(r.Context(), sess, r.PathValue("id"), r.PathValue("threadId"))
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// listVerdicts returns the latest verdict per reviewer for a document (ISI-8280).
func (s *Server) listVerdicts(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	out, err := s.content.ListReviewVerdicts(r.Context(), sess, r.PathValue("id"))
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// submitVerdict persists the session reviewer's verdict on a document (ISI-8280)
// and returns the refreshed latest-per-reviewer set.
func (s *Server) submitVerdict(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	var req content.SubmitReviewVerdictRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	out, err := s.content.SubmitReviewVerdict(r.Context(), sess, r.PathValue("id"), req)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) listIllustrationRequests(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	// ?assignee= narrows to one agent's work queue; ?status= to one lifecycle
	// state. Both filter WITHIN the §6.3-visible set the gate computes.
	out, err := s.content.ListIllustrationRequests(r.Context(), sess, r.URL.Query().Get("assignee"), appcontent.IllustrationStatus(r.URL.Query().Get("status")))
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createIllustrationRequest(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	var req content.CreateIllustrationRequestPayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	out, err := s.content.CreateIllustrationRequest(r.Context(), sess, req.ContentID, req)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) getIllustrationRequest(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	out, err := s.content.GetIllustrationRequest(r.Context(), sess, r.PathValue("id"))
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) updateIllustrationRequest(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	var req content.UpdateIllustrationRequestPayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	out, err := s.content.UpdateIllustrationRequest(r.Context(), sess, r.PathValue("id"), req)
	if err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// writeContentErr maps the content gate's sentinel errors to HTTP codes:
// ErrForbidden → 403 (§6.3 denial), ErrNotFound → 404, ErrBadRequest → 400,
// ErrConflict → 409 (optimistic-lock miss; client re-reads and retries),
// anything else → 500 (logged).
func (s *Server) writeContentErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, content.ErrForbidden):
		writeError(w, http.StatusForbidden, "forbidden")
	case errors.Is(err, content.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, content.ErrConflict):
		writeError(w, http.StatusConflict, "conflict: content changed, please retry")
	case errors.Is(err, content.ErrBadRequest):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.log.Error("booth content store error", slog.Any("err", err))
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}
