package memkeys

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// fakeStorer captures the last envelope a Recorder tried to store, and can
// force a store error to exercise the fail-open path.
type fakeStorer struct {
	last  *Envelope
	calls int
	err   error
}

func (f *fakeStorer) Store(_ context.Context, env Envelope) (*StoreResult, error) {
	f.calls++
	cp := env
	f.last = &cp
	if f.err != nil {
		return nil, f.err
	}
	return &StoreResult{FactID: "fake"}, nil
}

func newTestRecorder(fs *fakeStorer) *Recorder {
	r := NewRecorder(fs, "", nil)
	r.now = func() time.Time { return time.Unix(1700000000, 0).UTC() }
	return r
}

func TestDeliverableMapsToOutcomeAndCarriesContentInBody(t *testing.T) {
	fs := &fakeStorer{}
	r := newTestRecorder(fs)

	r.Deliverable(context.Background(), EventMediaAssetDelivered, Target{
		ContentID: "c-123",
		Run:       "req-9",
		Agent:     "Graphic Designer",
	}, Body{Summary: "delivered illustration", Detail: map[string]any{"asset_url": "/v1/attachments/x"}})

	env := fs.last
	if env == nil {
		t.Fatal("nothing stored")
	}
	if env.Source.Kind != SourceRunSettle {
		t.Errorf("source.kind = %q, want %q", env.Source.Kind, SourceRunSettle)
	}
	if env.Fact.Type != FactOutcome {
		t.Errorf("fact.type = %q, want %q (deliverable→outcome)", env.Fact.Type, FactOutcome)
	}
	if env.Entity.Project != Project {
		t.Errorf("entity.project = %q, want %q", env.Entity.Project, Project)
	}
	if env.Entity.Run != "req-9" {
		t.Errorf("entity.run = %q, want req-9", env.Entity.Run)
	}
	if env.Fact.Subject != EventMediaAssetDelivered+":c-123" {
		t.Errorf("fact.subject = %q, want event:content", env.Fact.Subject)
	}
	// There is no content entity key; content_id must survive in the body.
	body := env.Fact.Body.(map[string]any)
	if body["content_id"] != "c-123" {
		t.Errorf("body.content_id = %v, want c-123", body["content_id"])
	}
	if body["event"] != EventMediaAssetDelivered {
		t.Errorf("body.event = %v", body["event"])
	}
	if body["asset_url"] != "/v1/attachments/x" {
		t.Errorf("body.asset_url = %v, want detail passthrough", body["asset_url"])
	}
	// The envelope must survive a round-trip through the wire shape it will be
	// sent as (catches an unmarshalable body).
	if _, err := json.Marshal(env); err != nil {
		t.Fatalf("envelope not JSON-serializable: %v", err)
	}
}

func TestDecisionAndFeedbackTypes(t *testing.T) {
	fs := &fakeStorer{}
	r := newTestRecorder(fs)

	r.Decision(context.Background(), EventApproved, Target{ContentID: "c-1"}, Body{Summary: "approved"})
	if fs.last.Fact.Type != FactDecision {
		t.Errorf("decision→%q, want %q", fs.last.Fact.Type, FactDecision)
	}

	r.Feedback(context.Background(), EventReviewRequestChanges, Target{ContentID: "c-1"},
		Body{Summary: "sent back", Text: "tighten the intro"})
	if fs.last.Fact.Type != FactObservation {
		t.Errorf("feedback→%q, want %q", fs.last.Fact.Type, FactObservation)
	}
	if fs.last.Fact.Body.(map[string]any)["text"] != "tighten the intro" {
		t.Error("feedback full text not stored verbatim")
	}
}

func TestWingFoldsIntoProject(t *testing.T) {
	fs := &fakeStorer{}
	r := newTestRecorder(fs)
	r.Deliverable(context.Background(), EventPublished, Target{ContentID: "c-1", Wing: "observability"}, Body{})
	if got := fs.last.Entity.Project; got != Project+"/observability" {
		t.Errorf("entity.project = %q, want %q", got, Project+"/observability")
	}
}

func TestBodyFilterRedactsText(t *testing.T) {
	fs := &fakeStorer{}
	r := newTestRecorder(fs)
	r.BodyFilter = func(string) string { return "[redacted]" }
	r.Feedback(context.Background(), EventReviewRequestChanges, Target{ContentID: "c-1"},
		Body{Text: "secret token ghp_xxx"})
	if got := fs.last.Fact.Body.(map[string]any)["text"]; got != "[redacted]" {
		t.Errorf("body.text = %v, want redacted", got)
	}
}

func TestStoreErrorIsSwallowed(t *testing.T) {
	fs := &fakeStorer{err: errors.New("memkeys down")}
	r := newTestRecorder(fs)
	// Must not panic and must not surface the error (fail-open).
	r.Deliverable(context.Background(), EventWriterDraftDelivered, Target{ContentID: "c-1"}, Body{})
	if fs.calls != 1 {
		t.Errorf("Store calls = %d, want 1", fs.calls)
	}
}

func TestNilRecorderIsNoOp(t *testing.T) {
	var r *Recorder
	// A nil recorder (unconfigured deployment) must be a safe no-op.
	r.Deliverable(context.Background(), EventWriterDraftDelivered, Target{ContentID: "c-1"}, Body{})
	r.Decision(context.Background(), EventApproved, Target{}, Body{})
	r.Feedback(context.Background(), EventReviewRequestChanges, Target{}, Body{})
}

func TestRecorderFromEnvNilWhenUnconfigured(t *testing.T) {
	env := map[string]string{} // nothing set
	getenv := func(k string) string { return env[k] }
	if r := RecorderFromEnv(getenv, "operator", nil); r != nil {
		t.Error("want nil recorder when MEMKEYS_* unset")
	}
	env[EnvBaseURL] = "http://memkeys.memkeys.svc:3000"
	env[EnvSecret] = "s"
	env[EnvCompanyID] = "co"
	if r := RecorderFromEnv(getenv, "operator", nil); r == nil {
		t.Error("want a recorder when base/secret/company are set")
	}
}
