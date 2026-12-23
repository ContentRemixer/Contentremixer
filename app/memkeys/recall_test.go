package memkeys

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeReader stands in for *Client on the read side. Each op returns a canned
// result or a forced error, and records whether it was called + with what scope.
type fakeReader struct {
	fetchRes    *FetchResult
	searchRes   *SearchResult
	traverseRes *TraverseResult
	fetchErr    error
	searchErr   error
	traverseErr error

	fetchKeys  Keys
	searchQ    Query
	traverseIn TraverseRequest
	calls      map[string]int
}

func (f *fakeReader) note(op string) {
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[op]++
}

func (f *fakeReader) Fetch(_ context.Context, k Keys) (*FetchResult, error) {
	f.note("fetch")
	f.fetchKeys = k
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	if f.fetchRes == nil {
		return &FetchResult{}, nil
	}
	return f.fetchRes, nil
}

func (f *fakeReader) Search(_ context.Context, q Query) (*SearchResult, error) {
	f.note("search")
	f.searchQ = q
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	if f.searchRes == nil {
		return &SearchResult{}, nil
	}
	return f.searchRes, nil
}

func (f *fakeReader) Traverse(_ context.Context, req TraverseRequest) (*TraverseResult, error) {
	f.note("traverse")
	f.traverseIn = req
	if f.traverseErr != nil {
		return nil, f.traverseErr
	}
	if f.traverseRes == nil {
		return &TraverseResult{}, nil
	}
	return f.traverseRes, nil
}

// storedFact builds a StoredFact with a structured B2-shaped body.
func storedFact(id, factType, contentID, summary string, at time.Time) StoredFact {
	body, _ := json.Marshal(map[string]any{
		"event":      "e",
		"content_id": contentID,
		"summary":    summary,
	})
	return StoredFact{Fact: FactRecord{ID: id, Type: factType, Body: body, EventTime: at}}
}

func TestRecallRendersSectionsByType(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC()
	fr := &fakeReader{
		fetchRes: &FetchResult{Facts: []StoredFact{
			storedFact("f1", FactObservation, "c-1", "tighten the intro", at),
			storedFact("f2", FactDecision, "c-1", "ship as a how-to, not a listicle", at),
			storedFact("f3", FactOutcome, "c-9", "published kubernetes RBAC explainer", at),
		}},
	}
	r := NewRecaller(fr, "", nil)

	block := r.Recall(context.Background(), Target{ContentID: "c-1"}, "write about RBAC")

	for _, want := range []string{
		"## Memory: prior work for this content",
		"### Reviewer feedback",
		"tighten the intro",
		"### Prior decisions",
		"ship as a how-to",
		"### Already delivered for this DevRel",
		"published kubernetes RBAC explainer",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("block missing %q\n---\n%s", want, block)
		}
	}
	// The content-specific feedback is tagged for THIS content.
	if !strings.Contains(block, "tighten the intro [this content]") {
		t.Errorf("content-specific feedback not tagged:\n%s", block)
	}
	// A different content's deliverable is tagged with its id (dedup surface).
	if !strings.Contains(block, "[content c-9]") {
		t.Errorf("cross-content deliverable not tagged:\n%s", block)
	}
	// The semantic query must reach Search, scoped to the project.
	if fr.searchQ.Query != "write about RBAC" || fr.searchQ.Project != Project {
		t.Errorf("search not scoped: %+v", fr.searchQ)
	}
}

func TestRecallFailOpenReturnsEmpty(t *testing.T) {
	// Every read errors: Recall must still return "" and never panic/propagate.
	fr := &fakeReader{
		fetchErr:    errors.New("boom"),
		searchErr:   &APIError{Code: CodeFeatureDisabled},
		traverseErr: errors.New("no edges"),
	}
	r := NewRecaller(fr, "", nil)
	if got := r.Recall(context.Background(), Target{ContentID: "c-1"}, "q"); got != "" {
		t.Errorf("fail-open should yield empty block, got %q", got)
	}
}

func TestRecallNilRecallerIsNoOp(t *testing.T) {
	var r *Recaller
	if got := r.Recall(context.Background(), Target{ContentID: "c-1"}, "q"); got != "" {
		t.Errorf("nil recaller should be a no-op, got %q", got)
	}
}

// serverWireKinds is the fixed set the MemKeys server's from_wire_kind accepts
// for Traverse start.kind (NodeKind, #[serde(rename_all = "snake_case")], plus
// the labels.<k> dynamic form). The server rejects anything else as an unknown
// variant, so the dedup-consult Traverse must emit one of these. Dotted kinds
// (e.g. "entity.project") silently fail-open the consult to a no-op (ISI-8532).
var serverWireKinds = map[string]bool{
	"entity_project": true,
	"entity_issue":   true,
	"entity_pr":      true,
	"entity_agent":   true,
	"entity_run":     true,
	"fact":           true,
	"a2a_hint":       true,
}

// TestProjectKindIsServerAccepted guards against recall.go diverging back to a
// dotted kind the server rejects. This is independent of nodeKindProject's own
// value (unlike TestRecallFoldsWingIntoProjectAndTraversesIt, which compares to
// the constant itself): it pins the emitted kind to the server contract.
func TestProjectKindIsServerAccepted(t *testing.T) {
	if !serverWireKinds[nodeKindProject] {
		t.Fatalf("nodeKindProject=%q is not a server-accepted Traverse start.kind %v", nodeKindProject, serverWireKinds)
	}
}

func TestRecallFoldsWingIntoProjectAndTraversesIt(t *testing.T) {
	fr := &fakeReader{}
	r := NewRecaller(fr, "", nil)
	_ = r.Recall(context.Background(), Target{ContentID: "c-1", Wing: "devrel-x"}, "q")

	want := Project + "/devrel-x"
	if fr.fetchKeys.Project != want {
		t.Errorf("fetch project = %q, want %q", fr.fetchKeys.Project, want)
	}
	if fr.traverseIn.Start.ID != want || fr.traverseIn.Start.Kind != nodeKindProject {
		t.Errorf("traverse start = %+v, want id=%q kind=%q", fr.traverseIn.Start, want, nodeKindProject)
	}
	if len(fr.traverseIn.Edges) != 1 || fr.traverseIn.Edges[0] != edgeDeliverable {
		t.Errorf("traverse edges = %v, want [%q]", fr.traverseIn.Edges, edgeDeliverable)
	}
}

func TestRecallDedupesAcrossReadsAndTraverse(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC()
	shared := storedFact("dup", FactOutcome, "c-1", "the one deliverable", at)
	traverseNode, _ := json.Marshal(shared)
	fr := &fakeReader{
		fetchRes:    &FetchResult{Facts: []StoredFact{shared}},
		searchRes:   &SearchResult{Hits: []Hit{{Fact: shared}}},
		traverseRes: &TraverseResult{Nodes: []json.RawMessage{traverseNode}},
	}
	r := NewRecaller(fr, "", nil)
	block := r.Recall(context.Background(), Target{ContentID: "c-1"}, "q")

	if n := strings.Count(block, "the one deliverable"); n != 1 {
		t.Errorf("fact id=dup seen via 3 reads should render once, rendered %d times:\n%s", n, block)
	}
}

func TestRecallEmptyWhenNothingStored(t *testing.T) {
	r := NewRecaller(&fakeReader{}, "", nil)
	if got := r.Recall(context.Background(), Target{ContentID: "c-1"}, "q"); got != "" {
		t.Errorf("no facts should yield empty block, got %q", got)
	}
}
