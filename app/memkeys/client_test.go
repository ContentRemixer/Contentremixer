package memkeys

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// capture records what the mock server saw so a test can assert on the request.
type capture struct {
	method string
	path   string
	rawURL string
	auth   string
	body   []byte
}

func mock(t *testing.T, status int, resp string, cap *capture) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cap != nil {
			cap.method = r.Method
			cap.path = r.URL.Path
			cap.rawURL = r.URL.String()
			cap.auth = r.Header.Get("Authorization")
			cap.body, _ = io.ReadAll(r.Body)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, resp)
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, StaticToken("tok-123"))
}

func TestStore(t *testing.T) {
	var cap capture
	c := mock(t, http.StatusOK,
		`{"fact_id":"f1","keyed":true,"entity_keys_resolved":{"project":"contentremixer"},"duplicate":false}`, &cap)

	res, err := c.Store(context.Background(), Envelope{
		Source: Source{Kind: SourceRunSettle, EmittedAt: time.Unix(1000, 0)},
		Entity: Entity{Project: "contentremixer", Run: "r-7"},
		Fact:   Fact{Type: FactOutcome, Body: "shipped B1 client"},
	})
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	if res.FactID != "f1" || !res.Keyed || res.Duplicate {
		t.Fatalf("unexpected result: %+v", res)
	}
	if cap.method != http.MethodPost || cap.path != "/memory/facts" {
		t.Fatalf("wrong request line: %s %s", cap.method, cap.path)
	}
	if cap.auth != "Bearer tok-123" {
		t.Fatalf("missing/wrong auth header: %q", cap.auth)
	}
	// provenance must never be on the wire; entity must be nested.
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(cap.body, &sent); err != nil {
		t.Fatalf("body not json: %v (%s)", err, cap.body)
	}
	if _, ok := sent["provenance"]; ok {
		t.Fatalf("provenance must be absent from the envelope: %s", cap.body)
	}
	if !strings.Contains(string(cap.body), `"run":"r-7"`) {
		t.Fatalf("entity not nested as expected: %s", cap.body)
	}
}

func TestStoreValidation(t *testing.T) {
	c := NewClient("http://unused", StaticToken("x"))
	cases := map[string]Envelope{
		"no kind":           {Source: Source{EmittedAt: time.Unix(1, 0)}, Fact: Fact{Body: "b"}},
		"no emitted_at":     {Source: Source{Kind: SourceRunSettle}, Fact: Fact{Body: "b"}},
		"no body":           {Source: Source{Kind: SourceRunSettle, EmittedAt: time.Unix(1, 0)}},
		"supersede no subj": {Source: Source{Kind: SourceRunSettle, EmittedAt: time.Unix(1, 0)}, Fact: Fact{Body: "b", Supersedes: "old"}},
	}
	for name, env := range cases {
		if _, err := c.Store(context.Background(), env); err == nil {
			t.Errorf("%s: expected validation error", name)
		} else if Retriable(err) {
			t.Errorf("%s: validation error must not be retriable", name)
		}
	}
}

func TestFetchKeyedQuery(t *testing.T) {
	var cap capture
	c := mock(t, http.StatusOK, `{"facts":[{"fact":{"id":"f1","type":"outcome","body":"hi"}}],"applicable_linters":[]}`, &cap)

	asOf := time.Unix(2000, 0).UTC()
	res, err := c.Fetch(context.Background(), Keys{Issue: "ISI-8449", Project: "contentremixer", Type: FactOutcome, Valid: "all", AsOf: &asOf, Limit: 5})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(res.Facts) != 1 || res.Facts[0].Fact.ID != "f1" {
		t.Fatalf("unexpected facts: %+v", res.Facts)
	}
	for _, want := range []string{"entity.issue=ISI-8449", "entity.project=contentremixer", "type=outcome", "valid=all", "limit=5", "as_of="} {
		if !strings.Contains(cap.rawURL, want) {
			t.Errorf("query missing %q: %s", want, cap.rawURL)
		}
	}
	// Body of a returned fact decodes losslessly from RawMessage.
	var body string
	if err := json.Unmarshal(res.Facts[0].Fact.Body, &body); err != nil || body != "hi" {
		t.Fatalf("body decode: %v (%q)", err, body)
	}
}

func TestFetchNeedsAKey(t *testing.T) {
	c := NewClient("http://unused", StaticToken("x"))
	if _, err := c.Fetch(context.Background(), Keys{Type: FactOutcome}); err == nil {
		t.Fatal("expected error when no entity key is set")
	}
}

// TestFetchDecodesFlatWire pins the shape the DEPLOYED server actually returns
// on GET /memory/facts (ISI-8627): fact fields and entity_* keys are top-level,
// not nested under "fact"/"entity", and body is a JSON-encoded string. Decoding
// this into the plain struct tags left StoredFact.Fact zero — the defect that
// made Resume/Recall silently recover nothing. The decoder must recover the id,
// subject, resolved entity keys, and unwrap the structured body.
func TestFetchDecodesFlatWire(t *testing.T) {
	c := mock(t, http.StatusOK, `{"facts":[
	  {"id":"c1","fact_type":"context","subject":"exec:planner:checkpoint","body":"{\"step\":3}","confidence":null,"event_time":"2026-12-28T09:00:00Z","entity_service":"sess-42","entity_project":"contentremixer","keyed":true,"provenance_principal":"agent"}
	]}`, nil)

	res, err := c.Fetch(context.Background(), Keys{Service: "sess-42", Type: FactContext})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(res.Facts) != 1 {
		t.Fatalf("flat wire not decoded: %+v", res.Facts)
	}
	sf := res.Facts[0]
	if sf.Fact.ID != "c1" || sf.Fact.Type != FactContext || sf.Fact.Subject != "exec:planner:checkpoint" {
		t.Fatalf("flat fields lost: %+v", sf.Fact)
	}
	if sf.Entity["service"] != "sess-42" || sf.Entity["project"] != "contentremixer" {
		t.Errorf("resolved entity keys lost: %+v", sf.Entity)
	}
	var b struct {
		Step int `json:"step"`
	}
	if err := json.Unmarshal(sf.Fact.Body, &b); err != nil || b.Step != 3 {
		t.Fatalf("structured body not unwrapped from its JSON string: %v (%s)", err, sf.Fact.Body)
	}
}

// TestSearchDecodesDottedWire pins the live op-4 hit shape: the record spread
// across top-level dotted keys with a nested "entity" map and top-level
// score/via, body a JSON-encoded string.
func TestSearchDecodesDottedWire(t *testing.T) {
	c := mock(t, http.StatusOK, `{"hits":[
	  {"fact.id":"s1","score":0.75,"fact.type":"learning","fact.subject":"exec:planner:learning","fact.body":"\"pin deps\"","entity":{"service":"sess-42"},"event_time":"2026-12-28T09:00:00Z","provenance":"agent","via":"fact"}
	]}`, nil)

	res, err := c.Search(context.Background(), Query{Query: "past outages", Project: "contentremixer"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Hits) != 1 {
		t.Fatalf("dotted wire not decoded: %+v", res.Hits)
	}
	h := res.Hits[0]
	if h.Score != 0.75 || h.Via != "fact" {
		t.Errorf("hit scalars lost: score=%v via=%q", h.Score, h.Via)
	}
	if h.Fact.Fact.ID != "s1" || h.Fact.Fact.Subject != "exec:planner:learning" {
		t.Fatalf("dotted fact fields lost: %+v", h.Fact.Fact)
	}
	var body string
	if err := json.Unmarshal(h.Fact.Fact.Body, &body); err != nil || body != "pin deps" {
		t.Fatalf("hit body decode: %v (%q)", err, body)
	}
}

func TestSearchScope(t *testing.T) {
	var cap capture
	c := mock(t, http.StatusOK, `{"hits":[{"fact":{"fact":{"id":"f9"}},"score":0.5,"via":"fact"}],"applicable_linters":[]}`, &cap)

	res, err := c.Search(context.Background(), Query{Query: "past outages", Project: "contentremixer", Type: FactLearning, K: 7, Tiers: "auto"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Hits) != 1 || res.Hits[0].Via != "fact" {
		t.Fatalf("unexpected hits: %+v", res.Hits)
	}
	var sent struct {
		Query string            `json:"query"`
		Scope map[string]string `json:"scope"`
		K     int               `json:"k"`
		Tiers string            `json:"tiers"`
	}
	if err := json.Unmarshal(cap.body, &sent); err != nil {
		t.Fatalf("body: %v", err)
	}
	if sent.Query != "past outages" || sent.K != 7 || sent.Tiers != "auto" {
		t.Fatalf("scalar fields wrong: %+v", sent)
	}
	if sent.Scope["entity.project"] != "contentremixer" || sent.Scope["fact.type"] != "learning" {
		t.Fatalf("scope dotted keys wrong: %+v", sent.Scope)
	}
}

func TestSearchNeedsQuery(t *testing.T) {
	c := NewClient("http://unused", StaticToken("x"))
	if _, err := c.Search(context.Background(), Query{Project: "contentremixer"}); err == nil {
		t.Fatal("expected error for empty query")
	}
}

func TestTraversePathAndStart(t *testing.T) {
	var cap capture
	c := mock(t, http.StatusOK, `{"nodes":[],"edges":[{"from":"a","to":"b","edge_type":"supersedes"}],"truncated":false}`, &cap)

	res, err := c.Traverse(context.Background(), TraverseRequest{
		Start:     StartNode{Kind: "entity_issue", ID: "tenant|entity.issue|ISI-8449"},
		Direction: "both", Depth: 2, Hydrate: true,
	})
	if err != nil {
		t.Fatalf("Traverse: %v", err)
	}
	if cap.path != "/memory/graph/traverse" {
		t.Fatalf("traverse must hit /memory/graph/traverse, got %s", cap.path)
	}
	if len(res.Edges) != 1 || res.Edges[0].EdgeType != "supersedes" {
		t.Fatalf("unexpected edges: %+v", res.Edges)
	}

	if _, err := c.Traverse(context.Background(), TraverseRequest{Start: StartNode{Kind: "x"}}); err == nil {
		t.Fatal("expected error for empty start.id")
	}
}

func TestErrorTaxonomy(t *testing.T) {
	c := mock(t, http.StatusUnauthorized, `{"code":"unauthenticated","retriable":false,"detail":"malformed token"}`, nil)
	_, err := c.Fetch(context.Background(), Keys{Issue: "ISI-8449"})
	var ae *APIError
	if err == nil || !errors.As(err, &ae) {
		t.Fatalf("expected *APIError, got %v", err)
	}
	if ae.Code != CodeUnauthenticated || ae.Status != http.StatusUnauthorized || ae.Retriable {
		t.Fatalf("unexpected APIError: %+v", ae)
	}
	if Retriable(err) {
		t.Fatal("unauthenticated must not be retriable")
	}
}

func TestFeatureDisabled(t *testing.T) {
	c := mock(t, http.StatusNotImplemented, `{"code":"feature_disabled","retriable":false,"detail":"semantic off"}`, nil)
	_, err := c.Search(context.Background(), Query{Query: "x"})
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != CodeFeatureDisabled {
		t.Fatalf("expected feature_disabled, got %v", err)
	}
}

func TestNonTaxonomyErrorRetriableOn5xx(t *testing.T) {
	c := mock(t, http.StatusBadGateway, `<html>502 from a proxy</html>`, nil)
	_, err := c.Fetch(context.Background(), Keys{Issue: "ISI-8449"})
	if !Retriable(err) {
		t.Fatalf("5xx proxy error should be retriable: %v", err)
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "unknown" {
		t.Fatalf("expected synthesized unknown APIError, got %v", err)
	}
}

func TestTransportErrorIsRetriable(t *testing.T) {
	// Point at a closed port; the short timeout / refused connection surfaces a
	// transport error, which a best-effort caller treats as retriable.
	c := NewClient("http://127.0.0.1:1", StaticToken("x"), WithTimeout(200*time.Millisecond))
	_, err := c.Fetch(context.Background(), Keys{Issue: "ISI-8449"})
	if err == nil {
		t.Fatal("expected transport error")
	}
	if !Retriable(err) {
		t.Fatalf("transport error should be retriable: %v", err)
	}
}

// Fetch emits each label as an entity.labels.<k> query param, ANDed with the
// fixed keys (ISI-8460 / c2 — S4).
func TestFetchLabelQuery(t *testing.T) {
	var cap capture
	c := mock(t, http.StatusOK, `{"facts":[],"applicable_linters":[]}`, &cap)

	if _, err := c.Fetch(context.Background(), Keys{
		Project: "contentremixer",
		Labels:  map[string]string{"wing": "devrel", "content": "c-42"},
	}); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	for _, want := range []string{"entity.project=contentremixer", "entity.labels.wing=devrel", "entity.labels.content=c-42"} {
		if !strings.Contains(cap.rawURL, want) {
			t.Errorf("query missing %q: %s", want, cap.rawURL)
		}
	}
}

// A label alone satisfies the ≥1-key guard — a fetch keyed solely on a label is
// valid, and blank label keys/values do not count toward the guard.
func TestFetchLabelCountsTowardKeyGuard(t *testing.T) {
	var cap capture
	c := mock(t, http.StatusOK, `{"facts":[],"applicable_linters":[]}`, &cap)

	if _, err := c.Fetch(context.Background(), Keys{Labels: map[string]string{"wing": "devrel"}}); err != nil {
		t.Fatalf("label-only fetch should be valid: %v", err)
	}
	if !strings.Contains(cap.rawURL, "entity.labels.wing=devrel") {
		t.Errorf("label-only query missing the label: %s", cap.rawURL)
	}

	// Blank key or value emits nothing, so the guard still rejects.
	c2 := NewClient("http://unused", StaticToken("x"))
	if _, err := c2.Fetch(context.Background(), Keys{Labels: map[string]string{"  ": "x", "wing": "  "}}); err == nil {
		t.Fatal("expected ≥1-key guard to reject blank-only labels")
	}
}

// Search emits labels into the request scope alongside the fixed dotted keys.
func TestSearchLabelScope(t *testing.T) {
	var cap capture
	c := mock(t, http.StatusOK, `{"hits":[],"applicable_linters":[]}`, &cap)

	if _, err := c.Search(context.Background(), Query{
		Query:  "past work",
		Labels: map[string]string{"wing": "devrel"},
	}); err != nil {
		t.Fatalf("Search: %v", err)
	}
	var sent struct {
		Scope map[string]string `json:"scope"`
	}
	if err := json.Unmarshal(cap.body, &sent); err != nil {
		t.Fatalf("body: %v", err)
	}
	if sent.Scope["entity.labels.wing"] != "devrel" {
		t.Fatalf("scope missing entity.labels.wing: %+v", sent.Scope)
	}
}

// Store carries the Labels map in the entity block under a nested "labels" key.
func TestStoreCarriesLabels(t *testing.T) {
	var cap capture
	c := mock(t, http.StatusOK, `{"fact_id":"f1"}`, &cap)

	if _, err := c.Store(context.Background(), Envelope{
		Source: Source{Kind: SourceRunSettle, EmittedAt: time.Unix(1000, 0).UTC()},
		Entity: Entity{Project: "contentremixer", Labels: map[string]string{"wing": "devrel"}},
		Fact:   Fact{Body: "hi"},
	}); err != nil {
		t.Fatalf("Store: %v", err)
	}
	var sent struct {
		Entity struct {
			Labels map[string]string `json:"labels"`
		} `json:"entity"`
	}
	if err := json.Unmarshal(cap.body, &sent); err != nil {
		t.Fatalf("body: %v", err)
	}
	if sent.Entity.Labels["wing"] != "devrel" {
		t.Fatalf("entity.labels not carried: %+v", sent.Entity.Labels)
	}
}

// LabelNode builds a "labels.<k>" start node (the server's start.kind wire form
// per MemKeys ADR-0005 / ISI-8467; "entity.labels.<k>" would be rejected), trimmed.
func TestLabelNode(t *testing.T) {
	n := LabelNode(" wing ", " devrel ")
	if n.Kind != "labels.wing" || n.ID != "devrel" {
		t.Fatalf("LabelNode = %+v", n)
	}
}
