package substrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// fakeRuntime records calls and lets a test steer Observe/Spawn outcomes.
type fakeRuntime struct {
	spawnErr    error
	teardownErr error
	obsState    ActorState
	obsPhase    Phase
	obsResult   *Result
	spawns      int
	teardowns   int
}

func (f *fakeRuntime) Spawn(_ context.Context, a *Actor) (string, error) {
	f.spawns++
	if f.spawnErr != nil {
		return "", f.spawnErr
	}
	return "actor-" + a.ID, nil
}

func (f *fakeRuntime) Observe(_ context.Context, a *Actor) (ActorState, Phase, *Result, string, error) {
	st := f.obsState
	if st == "" {
		st = a.State
	}
	ph := f.obsPhase
	if ph == "" {
		ph = a.Phase
	}
	return st, ph, f.obsResult, "", nil
}

func (f *fakeRuntime) Teardown(_ context.Context, _ *Actor) error {
	f.teardowns++
	return f.teardownErr
}

func newTestServer(rt Runtime) (*Server, *MemStore) {
	st := NewMemStore()
	return NewServer(st, rt, nil), st
}

func spawnOne(t *testing.T, h http.Handler) string {
	t.Helper()
	body := `{"actorTemplate":"media","image":"ghcr.io/x/media-actor:v1","skill":"video-designer","workOrder":{"repo":"o/r","issueNumber":7,"inputs":{"outputFormat":"demo"}}}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/actors", bytes.NewBufferString(body)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("spawn: want 201, got %d (%s)", rec.Code, rec.Body)
	}
	var resp SpawnResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("spawn: decode: %v", err)
	}
	if resp.ActorID == "" || resp.State != StateRunning {
		t.Fatalf("spawn: bad response %+v", resp)
	}
	return resp.ActorID
}

func TestSpawnPersistsAndRunsRuntime(t *testing.T) {
	rt := &fakeRuntime{}
	srv, st := newTestServer(rt)
	h := srv.Handler()
	id := spawnOne(t, h)

	if rt.spawns != 1 {
		t.Fatalf("runtime.Spawn called %d times, want 1", rt.spawns)
	}
	a, err := st.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("actor not persisted: %v", err)
	}
	if a.JobName == "" {
		t.Fatalf("job name not recorded after spawn")
	}
}

func TestSpawnValidation(t *testing.T) {
	srv, _ := newTestServer(&fakeRuntime{})
	h := srv.Handler()
	for _, body := range []string{`{"image":"x"}`, `{"actorTemplate":"media"}`, `not json`} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/actors", bytes.NewBufferString(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("body %q: want 400, got %d", body, rec.Code)
		}
	}
}

func TestSpawnRuntimeFailureMarksActorFailed(t *testing.T) {
	rt := &fakeRuntime{spawnErr: errors.New("no nodes")}
	srv, st := newTestServer(rt)
	h := srv.Handler()
	body := `{"actorTemplate":"media","image":"img","workOrder":{"repo":"o/r","issueNumber":1}}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/actors", bytes.NewBufferString(body)))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("want 502, got %d", rec.Code)
	}
	// The record must survive as failed (reap-able), not vanish.
	var any bool
	st.mu.Lock()
	for _, a := range st.m {
		any = true
		if a.State != StateFailed {
			t.Fatalf("actor state = %q, want failed", a.State)
		}
	}
	st.mu.Unlock()
	if !any {
		t.Fatalf("failed actor was not persisted")
	}
}

func TestStatusRefreshesFromRuntime(t *testing.T) {
	rt := &fakeRuntime{obsState: StateSucceeded, obsPhase: PhaseDone, obsResult: &Result{PRURL: "http://pr/1"}}
	srv, _ := newTestServer(rt)
	h := srv.Handler()
	id := spawnOne(t, h)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/actors/"+id, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status: want 200, got %d", rec.Code)
	}
	var resp StatusResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.State != StateSucceeded || resp.Phase != PhaseDone || resp.Result == nil || resp.Result.PRURL != "http://pr/1" {
		t.Fatalf("status not refreshed: %+v", resp)
	}
}

func TestStatusNotFound(t *testing.T) {
	srv, _ := newTestServer(&fakeRuntime{})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/actors/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("want 404, got %d", rec.Code)
	}
}

// postResult issues the actor→control-plane /result callback with a bearer.
func postResult(h http.Handler, id, token, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/actors/"+id+"/result", bytes.NewBufferString(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	h.ServeHTTP(rec, req)
	return rec
}

// Criterion 1 + 6: report → status round-trip. A reported Result is persisted
// and surfaced by a subsequent GET.
func TestResultReportThenStatusRoundTrip(t *testing.T) {
	srv, st := newTestServer(&fakeRuntime{})
	srv.SetResultToken("s3cr3t")
	h := srv.Handler()
	id := spawnOne(t, h)

	rec := postResult(h, id, "s3cr3t", `{"assetUrl":"https://cdn/x.png"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("result: want 200, got %d (%s)", rec.Code, rec.Body)
	}
	a, _ := st.Get(context.Background(), id)
	if a.Result == nil || a.Result.AssetURL != "https://cdn/x.png" {
		t.Fatalf("result not persisted: %+v", a.Result)
	}

	// A subsequent status (running actor, runtime reports nil Result) must still
	// surface the stored Result — it is never overwritten with nil.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/actors/"+id, nil))
	var resp StatusResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Result == nil || resp.Result.AssetURL != "https://cdn/x.png" {
		t.Fatalf("status dropped reported result: %+v", resp)
	}
}

// Criterion 2: a reported Result survives the Succeeded transition (runtime
// returns a nil Result for a real Job, but the stored one must win).
func TestResultPreservedOnSuccess(t *testing.T) {
	rt := &fakeRuntime{obsState: StateSucceeded, obsPhase: PhaseDone} // obsResult nil
	srv, _ := newTestServer(rt)
	srv.SetResultToken("tok")
	h := srv.Handler()
	id := spawnOne(t, h)

	if rec := postResult(h, id, "tok", `{"assetUrl":"https://cdn/final.png"}`); rec.Code != http.StatusOK {
		t.Fatalf("result: want 200, got %d", rec.Code)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/actors/"+id, nil))
	var resp StatusResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.State != StateSucceeded || resp.Result == nil || resp.Result.AssetURL != "https://cdn/final.png" {
		t.Fatalf("result not preserved on success: %+v", resp)
	}
}

// Criterion 3: no result ever reported → status returns an empty Result on
// success (fail-closed → MediaFulfiller → ErrNoAsset; no regression).
func TestNoResultStaysEmptyOnSuccess(t *testing.T) {
	rt := &fakeRuntime{obsState: StateSucceeded, obsPhase: PhaseDone} // obsResult nil
	srv, _ := newTestServer(rt)
	h := srv.Handler()
	id := spawnOne(t, h)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/actors/"+id, nil))
	var resp StatusResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.State != StateSucceeded || resp.Result != nil {
		t.Fatalf("expected empty result on success, got %+v", resp)
	}
}

// Criterion 5: a duplicate report (actor retry) is idempotent — last-writer
// wins, never a 5xx.
func TestResultReReportIsIdempotent(t *testing.T) {
	srv, st := newTestServer(&fakeRuntime{})
	srv.SetResultToken("tok")
	h := srv.Handler()
	id := spawnOne(t, h)

	if rec := postResult(h, id, "tok", `{"assetUrl":"https://cdn/v1.png"}`); rec.Code != http.StatusOK {
		t.Fatalf("report 1: %d", rec.Code)
	}
	if rec := postResult(h, id, "tok", `{"assetUrl":"https://cdn/v2.png"}`); rec.Code != http.StatusOK {
		t.Fatalf("report 2: %d", rec.Code)
	}
	a, _ := st.Get(context.Background(), id)
	if a.Result == nil || a.Result.AssetURL != "https://cdn/v2.png" {
		t.Fatalf("last-writer-wins violated: %+v", a.Result)
	}
}

// Criterion 4: the callback is rejected without the shared credential, and the
// endpoint is fail-closed (403) when no token is configured.
func TestResultRejectsUnauthorized(t *testing.T) {
	// token configured → wrong/missing bearer is 401.
	srv, _ := newTestServer(&fakeRuntime{})
	srv.SetResultToken("right")
	h := srv.Handler()
	id := spawnOne(t, h)
	for _, tok := range []string{"", "wrong"} {
		if rec := postResult(h, id, tok, `{"assetUrl":"x"}`); rec.Code != http.StatusUnauthorized {
			t.Fatalf("token %q: want 401, got %d", tok, rec.Code)
		}
	}

	// no token configured → endpoint disabled (403), even with a bearer.
	srv2, _ := newTestServer(&fakeRuntime{})
	h2 := srv2.Handler()
	id2 := spawnOne(t, h2)
	if rec := postResult(h2, id2, "anything", `{"assetUrl":"x"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("unconfigured: want 403, got %d", rec.Code)
	}
}

// Validation: an empty Result body (neither assetUrl nor prUrl) is a 400, and
// an unknown actor id is a 404 (authz passes first).
func TestResultValidation(t *testing.T) {
	srv, _ := newTestServer(&fakeRuntime{})
	srv.SetResultToken("tok")
	h := srv.Handler()
	id := spawnOne(t, h)
	if rec := postResult(h, id, "tok", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty result: want 400, got %d", rec.Code)
	}
	if rec := postResult(h, "act_nope", "tok", `{"assetUrl":"x"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown actor: want 404, got %d", rec.Code)
	}
}

func TestSuspendThenResumeLifecycle(t *testing.T) {
	rt := &fakeRuntime{}
	srv, st := newTestServer(rt)
	h := srv.Handler()
	id := spawnOne(t, h)

	// suspend
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/actors/"+id+"/suspend", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("suspend: want 200, got %d", rec.Code)
	}
	var sresp SuspendResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &sresp)
	if sresp.State != StateSuspended || sresp.SnapshotID == "" {
		t.Fatalf("suspend response bad: %+v", sresp)
	}
	if rt.teardowns != 1 {
		t.Fatalf("teardown called %d times, want 1", rt.teardowns)
	}
	a, _ := st.Get(context.Background(), id)
	if a.State != StateSuspended {
		t.Fatalf("stored state = %q, want suspended", a.State)
	}

	// resume with a re-ground memoryRef
	spawnsBefore := rt.spawns
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/actors/"+id+"/resume",
		bytes.NewBufferString(`{"memoryRef":{"owner":"o","persona":"p"}}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("resume: want 200, got %d (%s)", rec.Code, rec.Body)
	}
	if rt.spawns != spawnsBefore+1 {
		t.Fatalf("resume did not re-spawn")
	}
	a, _ = st.Get(context.Background(), id)
	if a.State != StateRunning || a.MemoryRef.Persona != "p" {
		t.Fatalf("resume state/regroundid bad: %+v", a)
	}
}

func TestResumeRequiresSuspended(t *testing.T) {
	srv, _ := newTestServer(&fakeRuntime{})
	h := srv.Handler()
	id := spawnOne(t, h) // state=running, not suspended
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/actors/"+id+"/resume", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("want 409, got %d", rec.Code)
	}
}

func TestTerminateIsIdempotent(t *testing.T) {
	rt := &fakeRuntime{}
	srv, _ := newTestServer(rt)
	h := srv.Handler()
	id := spawnOne(t, h)

	for i, want := range []int{http.StatusNoContent, http.StatusNoContent} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/v1/actors/"+id, nil))
		if rec.Code != want {
			t.Fatalf("terminate #%d: want %d, got %d", i, want, rec.Code)
		}
	}
}

func TestReadyzReflectsStore(t *testing.T) {
	srv, _ := newTestServer(&fakeRuntime{})
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("readyz: want 200, got %d", rec.Code)
	}
}
