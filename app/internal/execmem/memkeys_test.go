package execmem

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ContentRemixer/Contentremixer/app/memkeys"
)

// fakeServer stands up a MemKeys-shaped HTTP server: it records the last Store
// body and serves canned Fetch/Search responses so a test asserts the exact wire
// template the port produces (ADR-0006 §3/§5) without a live server.
type fakeServer struct {
	srv         *httptest.Server
	lastStore   map[string]json.RawMessage
	fetchResp   string
	searchCode  int
	searchResp  string
	lastFetchQS string
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	f := &fakeServer{searchCode: http.StatusOK, searchResp: `{"hits":[]}`}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/memory/facts":
			body, _ := io.ReadAll(r.Body)
			f.lastStore = map[string]json.RawMessage{}
			_ = json.Unmarshal(body, &f.lastStore)
			_, _ = io.WriteString(w, `{"fact_id":"f-new","keyed":true,"duplicate":false}`)
		case r.Method == http.MethodGet && r.URL.Path == "/memory/facts":
			f.lastFetchQS = r.URL.RawQuery
			resp := f.fetchResp
			if resp == "" {
				resp = `{"facts":[]}`
			}
			_, _ = io.WriteString(w, resp)
		case r.Method == http.MethodPost && r.URL.Path == "/memory/search":
			w.WriteHeader(f.searchCode)
			_, _ = io.WriteString(w, f.searchResp)
		default:
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeServer) mem() *MemKeys {
	return &MemKeys{
		client: memkeys.NewClient(f.srv.URL, memkeys.StaticToken("tok")),
		now:    func() time.Time { return time.Unix(1_700_000_000, 0).UTC() },
	}
}

// storeString pulls a dotted field out of the captured envelope, flattening the
// nested {source,entity,fact} blocks for terse assertions.
func (f *fakeServer) storeField(t *testing.T, block, key string) string {
	t.Helper()
	raw, ok := f.lastStore[block]
	if !ok {
		t.Fatalf("store envelope missing block %q: %v", block, f.lastStore)
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("block %q not an object: %v", block, err)
	}
	v, ok := m[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	return string(v)
}

func TestRecordCheckpointWire(t *testing.T) {
	f := newFakeServer(t)
	m := f.mem()
	ref, err := m.Record(context.Background(),
		Scope{Session: "sess-42", WorkItem: WorkItem{Project: "contentremixer"}},
		Entry{Kind: KindCheckpoint, Actor: "planner", Body: map[string]any{"step": 3}})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if ref != "f-new" {
		t.Fatalf("ref = %q, want f-new", ref)
	}
	if got := f.storeField(t, "source", "kind"); got != memkeys.SourceTelemetryLearning {
		t.Errorf("source.kind = %q, want %q", got, memkeys.SourceTelemetryLearning)
	}
	if got := f.storeField(t, "fact", "type"); got != memkeys.FactContext {
		t.Errorf("fact.type = %q, want %q", got, memkeys.FactContext)
	}
	if got := f.storeField(t, "fact", "subject"); got != "exec:planner:checkpoint" {
		t.Errorf("fact.subject = %q, want exec:planner:checkpoint", got)
	}
	// Checkpoint rides the relaunch-stable session → entity.service anchor.
	if got := f.storeField(t, "entity", "service"); got != "sess-42" {
		t.Errorf("entity.service = %q, want sess-42", got)
	}
	if got := f.storeField(t, "entity", "project"); got != "contentremixer" {
		t.Errorf("entity.project = %q, want contentremixer", got)
	}
	// A checkpoint must NOT carry a run anchor.
	if got := f.storeField(t, "entity", "run"); got != "" {
		t.Errorf("entity.run = %q, want empty for checkpoint", got)
	}
}

func TestRecordProgressWire(t *testing.T) {
	f := newFakeServer(t)
	m := f.mem()
	_, err := m.Record(context.Background(),
		Scope{Session: "sess-42", Run: "actor-7", WorkItem: WorkItem{Issue: "9"}},
		Entry{Kind: KindProgress, Actor: "media", Body: "spawned"})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if got := f.storeField(t, "source", "kind"); got != memkeys.SourceGatewayFlush {
		t.Errorf("source.kind = %q, want %q", got, memkeys.SourceGatewayFlush)
	}
	if got := f.storeField(t, "fact", "subject"); got != "exec:media:progress" {
		t.Errorf("fact.subject = %q, want exec:media:progress", got)
	}
	// Progress anchors on the ephemeral run, never the session.
	if got := f.storeField(t, "entity", "run"); got != "actor-7" {
		t.Errorf("entity.run = %q, want actor-7", got)
	}
	if got := f.storeField(t, "entity", "service"); got != "" {
		t.Errorf("entity.service = %q, want empty for progress", got)
	}
	if got := f.storeField(t, "entity", "issue"); got != "9" {
		t.Errorf("entity.issue = %q, want 9 (work-item enrichment)", got)
	}
}

func TestRecordSettleWire(t *testing.T) {
	f := newFakeServer(t)
	_, err := f.mem().Record(context.Background(),
		Scope{Run: "actor-7"},
		Entry{Kind: KindSettle, Actor: "media", Body: map[string]any{"state": "succeeded"}})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if got := f.storeField(t, "source", "kind"); got != memkeys.SourceRunSettle {
		t.Errorf("source.kind = %q, want %q", got, memkeys.SourceRunSettle)
	}
	if got := f.storeField(t, "fact", "type"); got != memkeys.FactOutcome {
		t.Errorf("fact.type = %q, want %q", got, memkeys.FactOutcome)
	}
}

// TestResumeRecoversNewest is the load-bearing claim: Resume returns the newest
// checkpoint on the session anchor, skipping non-checkpoint context facts even
// when they sort newer (ADR-0006 §5).
func TestResumeRecoversNewest(t *testing.T) {
	f := newFakeServer(t)
	// Newest-first order as the server returns it: a progress fact (newer) then
	// the checkpoint. Resume must skip the progress and return the checkpoint.
	f.fetchResp = `{"facts":[
	  {"fact":{"id":"p1","type":"context","subject":"exec:planner:progress","body":"scan","confidence":0,"event_time":"2026-12-28T10:00:00Z"},"entity":{"service":"sess-42"}},
	  {"fact":{"id":"c1","type":"context","subject":"exec:planner:checkpoint","body":{"step":3},"confidence":0,"event_time":"2026-12-28T09:00:00Z"},"entity":{"service":"sess-42"}}
	]}`
	cp, err := f.mem().Resume(context.Background(), Scope{Session: "sess-42"}, "planner")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if cp == nil {
		t.Fatal("Resume returned nil, want checkpoint c1")
	}
	if cp.Ref != "c1" {
		t.Errorf("checkpoint ref = %q, want c1", cp.Ref)
	}
	if string(cp.Body) != `{"step":3}` {
		t.Errorf("checkpoint body = %s, want {\"step\":3}", cp.Body)
	}
	// It must have fetched on the service anchor with the context type.
	if qs := f.lastFetchQS; qs == "" ||
		!strings.Contains(qs, "entity.service=sess-42") || !strings.Contains(qs, "type=context") {
		t.Errorf("fetch query = %q, want service+type filters", qs)
	}
}

func TestResumeAcceptsLegacyTaskState(t *testing.T) {
	f := newFakeServer(t)
	f.fetchResp = `{"facts":[
	  {"fact":{"id":"t1","type":"context","subject":"task_state:planner","body":{"n":1},"confidence":0,"event_time":"2026-12-28T09:00:00Z"},"entity":{"service":"sess-42"}}
	]}`
	cp, err := f.mem().Resume(context.Background(), Scope{Session: "sess-42"}, "planner")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if cp == nil || cp.Ref != "t1" {
		t.Fatalf("legacy task_state checkpoint not recovered: %+v", cp)
	}
}

func TestResumeNoneWhenNoMatch(t *testing.T) {
	f := newFakeServer(t)
	f.fetchResp = `{"facts":[
	  {"fact":{"id":"p1","type":"context","subject":"exec:coder:progress","body":"x","event_time":"2026-12-28T09:00:00Z"},"entity":{"service":"sess-42"}}
	]}`
	cp, err := f.mem().Resume(context.Background(), Scope{Session: "sess-42"}, "planner")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if cp != nil {
		t.Errorf("Resume = %+v, want nil (no planner checkpoint)", cp)
	}
	// No session => no fetch, nil result.
	cp, err = f.mem().Resume(context.Background(), Scope{}, "planner")
	if err != nil || cp != nil {
		t.Errorf("Resume with empty session = (%v,%v), want (nil,nil)", cp, err)
	}
}

func TestSearchUnsupportedFailsClosed(t *testing.T) {
	f := newFakeServer(t)
	f.searchCode = http.StatusNotImplemented
	f.searchResp = `{"code":"feature_disabled","retriable":false,"detail":"semantic off"}`
	_, err := f.mem().Search(context.Background(), Scope{}, "query text", 5)
	if err != ErrUnsupported {
		t.Fatalf("Search err = %v, want ErrUnsupported", err)
	}
}

func TestRecallFiltersByActor(t *testing.T) {
	f := newFakeServer(t)
	f.fetchResp = `{"facts":[
	  {"fact":{"id":"a","type":"outcome","subject":"exec:planner:settle","body":"ok","event_time":"2026-12-28T10:00:00Z"}},
	  {"fact":{"id":"b","type":"outcome","subject":"exec:coder:settle","body":"ok","event_time":"2026-12-28T09:00:00Z"}}
	]}`
	got, err := f.mem().Recall(context.Background(), Query{
		Scope: Scope{WorkItem: WorkItem{Project: "contentremixer"}},
		Kind:  KindSettle,
		Actor: "planner",
	})
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if len(got) != 1 || got[0].Actor != "planner" || got[0].Topic != "settle" {
		t.Fatalf("Recall = %+v, want only planner settle", got)
	}
}

// --- ISI-8627 regression: the LIVE flat/dotted wire -------------------------
//
// The cases above feed the nested {"fact":{…}} shape, which the deployed
// memkeys-server does NOT emit — that fiction is exactly why ISI-8606 passed
// while Resume silently recovered nothing against the real server. These cases
// pin the wire the server actually returns: a FLAT keyed read (fact fields and
// entity_* keys top-level, body a JSON-encoded string) and a DOTTED search hit.

// TestResumeRecoversNewestFlatWire is the direct regression guard: the exact
// flat GET /memory/facts shape must drive Resume to the checkpoint, with the
// structured body unwrapped from its JSON-string encoding.
func TestResumeRecoversNewestFlatWire(t *testing.T) {
	f := newFakeServer(t)
	f.fetchResp = `{"facts":[
	  {"id":"p1","fact_type":"context","subject":"exec:planner:progress","body":"scan","confidence":null,"event_time":"2026-12-28T10:00:00Z","entity_service":"sess-42","keyed":true,"provenance_principal":"agent"},
	  {"id":"c1","fact_type":"context","subject":"exec:planner:checkpoint","body":"{\"step\":3}","confidence":null,"event_time":"2026-12-28T09:00:00Z","entity_service":"sess-42","keyed":true,"provenance_principal":"agent"}
	]}`
	cp, err := f.mem().Resume(context.Background(), Scope{Session: "sess-42"}, "planner")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if cp == nil {
		t.Fatal("Resume returned nil on the live flat wire — the ISI-8627 regression")
	}
	if cp.Ref != "c1" {
		t.Errorf("checkpoint ref = %q, want c1", cp.Ref)
	}
	if string(cp.Body) != `{"step":3}` {
		t.Errorf("checkpoint body = %s, want {\"step\":3} (JSON-string body not unwrapped)", cp.Body)
	}
}

// TestRecallFiltersByActorFlatWire re-runs the actor filter against the flat
// wire so storedToEntry reads subject/body/event_time off the real shape.
func TestRecallFiltersByActorFlatWire(t *testing.T) {
	f := newFakeServer(t)
	f.fetchResp = `{"facts":[
	  {"id":"a","fact_type":"outcome","subject":"exec:planner:settle","body":"ok","event_time":"2026-12-28T10:00:00Z"},
	  {"id":"b","fact_type":"outcome","subject":"exec:coder:settle","body":"ok","event_time":"2026-12-28T09:00:00Z"}
	]}`
	got, err := f.mem().Recall(context.Background(), Query{
		Scope: Scope{WorkItem: WorkItem{Project: "contentremixer"}},
		Kind:  KindSettle,
		Actor: "planner",
	})
	if err != nil {
		t.Fatalf("Recall: %v", err)
	}
	if len(got) != 1 || got[0].Actor != "planner" || got[0].Topic != "settle" {
		t.Fatalf("Recall = %+v, want only planner settle", got)
	}
}

// TestSearchParsesDottedWire pins the live op-4 hit shape: the record spread
// across top-level dotted keys with a nested entity map and top-level score/via.
func TestSearchParsesDottedWire(t *testing.T) {
	f := newFakeServer(t)
	f.searchResp = `{"hits":[
	  {"fact.id":"s1","score":0.9,"fact.type":"learning","fact.subject":"exec:planner:learning","fact.body":"{\"lesson\":\"pin deps\"}","entity":{"service":"sess-42"},"event_time":"2026-12-28T09:00:00Z","provenance":"agent","via":"fact"}
	]}`
	got, err := f.mem().Search(context.Background(), Scope{WorkItem: WorkItem{Project: "contentremixer"}}, "past outages", 5)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("Search returned %d hits, want 1 (dotted wire not parsed)", len(got))
	}
	if got[0].Score != 0.9 {
		t.Errorf("hit score = %v, want 0.9", got[0].Score)
	}
	if got[0].Entry.Actor != "planner" || got[0].Entry.Topic != "learning" {
		t.Errorf("hit entry = %+v, want planner/learning", got[0].Entry)
	}
	body, ok := got[0].Entry.Body.(json.RawMessage)
	if !ok || string(body) != `{"lesson":"pin deps"}` {
		t.Errorf("hit body = %v (%T), want unwrapped object json.RawMessage", got[0].Entry.Body, got[0].Entry.Body)
	}
}
