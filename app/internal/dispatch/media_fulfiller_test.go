package dispatch

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
)

func newMediaFulfiller(baseURL string) MediaFulfiller {
	return MediaFulfiller{
		Dispatcher:     NewInhouseDispatcher(NewSubstrateClient(baseURL)),
		Image:          "ghcr.io/contentremixer/media-actor@sha256:abc",
		WorkerSelector: map[string]string{"node.kubernetes.io/instance-type": "media"},
		TokenSecretRef: &SecretRef{Name: "repo-pat", Key: "token"},
		PollInterval:   time.Millisecond,
	}
}

func designOrder() FulfillmentOrder {
	return FulfillmentOrder{
		RequestID:     "req-9",
		ContentID:     "content-42",
		ThreadID:      "thread-7",
		Kind:          appcontent.KindDesign,
		AssignedAgent: "Graphic Designer",
		Brief:         "A hero banner for the launch post.",
		Anchor:        &appcontent.Anchor{Start: 0, End: 5, Quote: "launch"},
	}
}

// TestMediaFulfiller_HappyPath is AC1/AC5: a claimed design order runs the
// substrate media actor and the asset URL it reports is captured into the
// Deliverable (no prose, no PR).
func TestMediaFulfiller_HappyPath(t *testing.T) {
	s := &subServer{states: []actorState{stateRunning, stateSucceeded}, assetURL: "https://cdn/x/illustration.png"}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	d, err := newMediaFulfiller(srv.URL).Fulfill(context.Background(), designOrder())
	if err != nil {
		t.Fatalf("Fulfill() = %v, want nil", err)
	}
	if d.AssetURL != "https://cdn/x/illustration.png" {
		t.Errorf("AssetURL = %q, want the actor's reported asset", d.AssetURL)
	}
	if d.Prose != "" {
		t.Errorf("design deliverable must carry no prose, got %q", d.Prose)
	}
}

// TestMediaFulfiller_SpawnBodyMapping proves the design order maps to a
// media-template spawn with no repo/issue (review requests are not git-shaped),
// the brief+anchor folded into notes, the default graphic skill, and the PAT
// carried only as a tokenSecretRef.
func TestMediaFulfiller_SpawnBodyMapping(t *testing.T) {
	s := &subServer{states: []actorState{stateSucceeded}, assetURL: "https://cdn/a.png"}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	if _, err := newMediaFulfiller(srv.URL).Fulfill(context.Background(), designOrder()); err != nil {
		t.Fatalf("Fulfill() = %v", err)
	}
	got := s.spawnDecode

	if got.ActorTemplate != contentremixerv1alpha1.ActorTemplateMedia {
		t.Errorf("ActorTemplate = %q, want media", got.ActorTemplate)
	}
	if got.Skill != defaultMediaSkill {
		t.Errorf("Skill = %q, want %q (default graphic)", got.Skill, defaultMediaSkill)
	}
	if got.WorkOrder.Repo != "" || got.WorkOrder.IssueNumber != 0 {
		t.Errorf("fulfillment spawn must carry no repo/issue, got %q/%d", got.WorkOrder.Repo, got.WorkOrder.IssueNumber)
	}
	if got.WorkOrder.Inputs.SourcePath != "content-42" {
		t.Errorf("SourcePath = %q, want the contentID for provenance", got.WorkOrder.Inputs.SourcePath)
	}
	if !strings.Contains(got.WorkOrder.Inputs.Notes, "hero banner") || !strings.Contains(got.WorkOrder.Inputs.Notes, "launch") {
		t.Errorf("Notes must fold brief+anchor quote, got %q", got.WorkOrder.Inputs.Notes)
	}
	if got.WorkerSelector["node.kubernetes.io/instance-type"] != "media" {
		t.Errorf("WorkerSelector not forwarded: %+v", got.WorkerSelector)
	}
	if got.TokenSecretRef == nil || got.TokenSecretRef.Name != "repo-pat" {
		t.Errorf("TokenSecretRef = %+v, want repo-pat ref", got.TokenSecretRef)
	}
}

// TestMediaFulfiller_RoutesVideoKind (ISI-8360 / WS-2) proves a KindVideo order
// runs on the same MediaFulfiller — the relaxed guard admits it — and spawns the
// video skill ("video-designer") rather than the graphic default, so the actor
// entrypoint dispatches to the video generator.
func TestMediaFulfiller_RoutesVideoKind(t *testing.T) {
	s := &subServer{states: []actorState{stateSucceeded}, assetURL: "https://cdn/x/clip.mp4"}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	o := designOrder()
	o.Kind = appcontent.KindVideo
	o.AssignedAgent = "Video Creator"
	d, err := newMediaFulfiller(srv.URL).Fulfill(context.Background(), o)
	if err != nil {
		t.Fatalf("Fulfill() video = %v, want nil", err)
	}
	if d.AssetURL != "https://cdn/x/clip.mp4" {
		t.Errorf("AssetURL = %q, want the actor's reported asset", d.AssetURL)
	}
	if s.spawnDecode.Skill != defaultVideoSkill {
		t.Errorf("Skill = %q, want %q (video skill)", s.spawnDecode.Skill, defaultVideoSkill)
	}
	if s.spawnDecode.ActorTemplate != contentremixerv1alpha1.ActorTemplateMedia {
		t.Errorf("ActorTemplate = %q, want media", s.spawnDecode.ActorTemplate)
	}
}

// TestMediaFulfiller_ThreadsReworkFeedback (ISI-8232 / WS2) proves a design
// order carrying owner request-changes feedback (ISI-8230 RevisionNotes) folds
// that critique into the actor's work-order notes AFTER the brief+anchor, so the
// Graphic Designer skill regenerates against it. The round-0 case (no notes)
// emits no feedback section, keeping the pre-WS2 notes byte-for-byte.
func TestMediaFulfiller_ThreadsReworkFeedback(t *testing.T) {
	s := &subServer{states: []actorState{stateSucceeded}, assetURL: "https://cdn/a.png"}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	o := designOrder()
	o.RevisionNotes = []appcontent.RevisionNote{
		{Note: "Make it blue", By: "owner"},
		{Note: "  "}, // blank note is dropped
		{Note: "Bigger flames", By: "owner"},
	}
	if _, err := newMediaFulfiller(srv.URL).Fulfill(context.Background(), o); err != nil {
		t.Fatalf("Fulfill() = %v", err)
	}
	notes := s.spawnDecode.WorkOrder.Inputs.Notes
	want := "A hero banner for the launch post.\n\nAnchored span: launch\n\nRevision feedback:\nMake it blue\nBigger flames"
	if notes != want {
		t.Errorf("rework notes =\n%q\nwant\n%q", notes, want)
	}

	// Round 0 (no revision notes) emits no feedback section.
	s0 := &subServer{states: []actorState{stateSucceeded}, assetURL: "https://cdn/a.png"}
	srv0 := httptest.NewServer(s0.handler())
	defer srv0.Close()
	if _, err := newMediaFulfiller(srv0.URL).Fulfill(context.Background(), designOrder()); err != nil {
		t.Fatalf("Fulfill() round-0 = %v", err)
	}
	if strings.Contains(s0.spawnDecode.WorkOrder.Inputs.Notes, "Revision feedback:") {
		t.Errorf("round-0 notes must carry no feedback section, got %q", s0.spawnDecode.WorkOrder.Inputs.Notes)
	}
}

// TestMediaFulfiller_ForwardsModel (ISI-8302) proves the resolved graphic model
// alias is set on the spawn body as ImageModel, and that a nil Model resolver
// leaves it empty (fail safe → the actor's graphic skill uses the card).
func TestMediaFulfiller_ForwardsModel(t *testing.T) {
	s := &subServer{states: []actorState{stateSucceeded}, assetURL: "https://cdn/a.png"}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()

	f := newMediaFulfiller(srv.URL)
	f.Model = func(context.Context) string { return "  gemini-image  " } // trimmed
	if _, err := f.Fulfill(context.Background(), designOrder()); err != nil {
		t.Fatalf("Fulfill() = %v", err)
	}
	if s.spawnDecode.ImageModel != "gemini-image" {
		t.Errorf("ImageModel = %q, want the resolved alias (trimmed)", s.spawnDecode.ImageModel)
	}

	// nil Model => no model on the spawn body.
	s2 := &subServer{states: []actorState{stateSucceeded}, assetURL: "https://cdn/a.png"}
	srv2 := httptest.NewServer(s2.handler())
	defer srv2.Close()
	if _, err := newMediaFulfiller(srv2.URL).Fulfill(context.Background(), designOrder()); err != nil {
		t.Fatalf("Fulfill() nil-model = %v", err)
	}
	if s2.spawnDecode.ImageModel != "" {
		t.Errorf("ImageModel = %q, want empty when no resolver", s2.spawnDecode.ImageModel)
	}
}

// TestMediaFulfiller_RejectsNonDesign is AC5: a non-design kind is rejected with
// ErrNotDesignKind so the consumer routes it to the ContentFulfiller instead of
// requeuing.
func TestMediaFulfiller_RejectsNonDesign(t *testing.T) {
	o := designOrder()
	o.Kind = appcontent.KindContent
	_, err := newMediaFulfiller("http://x").Fulfill(context.Background(), o)
	if !errors.Is(err, ErrNotDesignKind) {
		t.Fatalf("Fulfill() err = %v, want ErrNotDesignKind", err)
	}
}

// TestMediaFulfiller_FailsClosedOnNoAsset is the AC1 guard: a succeeded actor
// that reports no asset URL yields ErrNoAsset (a blank deliverable must never be
// posted), which the consumer treats as a transient failure and requeues.
func TestMediaFulfiller_FailsClosedOnNoAsset(t *testing.T) {
	s := &subServer{states: []actorState{stateSucceeded}} // assetURL unset
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	_, err := newMediaFulfiller(srv.URL).Fulfill(context.Background(), designOrder())
	if !errors.Is(err, ErrNoAsset) {
		t.Fatalf("Fulfill() err = %v, want ErrNoAsset", err)
	}
}

// TestMediaFulfiller_SurfacesActorFailure is AC4: an actor failure is returned
// verbatim (its detail intact) so the consumer requeues/fails the row.
func TestMediaFulfiller_SurfacesActorFailure(t *testing.T) {
	s := &subServer{states: []actorState{stateFailed}, failErr: "diffusion OOM"}
	srv := httptest.NewServer(s.handler())
	defer srv.Close()
	_, err := newMediaFulfiller(srv.URL).Fulfill(context.Background(), designOrder())
	if err == nil || !strings.Contains(err.Error(), "diffusion OOM") {
		t.Fatalf("Fulfill() err = %v, want the actor failure detail", err)
	}
}

// TestMediaFulfiller_FailsClosedWithoutDispatcherOrImage proves the preconditions:
// an unconfigured fulfiller errors rather than spawning.
func TestMediaFulfiller_FailsClosedWithoutDispatcherOrImage(t *testing.T) {
	if _, err := (MediaFulfiller{Image: "img"}).Fulfill(context.Background(), designOrder()); err == nil {
		t.Error("Fulfill() with nil Dispatcher = nil, want error")
	}
	bad := MediaFulfiller{Dispatcher: NewInhouseDispatcher(NewSubstrateClient("http://x")), Image: ""}
	if _, err := bad.Fulfill(context.Background(), designOrder()); err == nil {
		t.Error("Fulfill() with empty Image = nil, want error")
	}
}
