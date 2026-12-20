package server

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/ContentRemixer/Contentremixer/app/memkeys"
)

func storedFact(id, factType string, when time.Time, body map[string]any, agent string) memkeys.StoredFact {
	raw, _ := json.Marshal(body)
	sf := memkeys.StoredFact{
		Fact: memkeys.FactRecord{ID: id, Type: factType, Body: raw, EventTime: when},
	}
	if agent != "" {
		sf.Entity = map[string]string{"agent": agent}
	}
	return sf
}

func TestPriorWorkItems(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	facts := []memkeys.StoredFact{
		// Older deliverable for our content.
		storedFact("f1", memkeys.FactOutcome, t0, map[string]any{
			"content_id": "c-123", "event": "writer_draft_delivered",
			"summary": "Draft done", "text": "the prose", "status": "delivered",
		}, "writer"),
		// Another content's fact — must be filtered out.
		storedFact("f2", memkeys.FactObservation, t0.Add(time.Hour), map[string]any{
			"content_id": "c-999", "event": "review_request_changes", "summary": "nope",
		}, "henrik"),
		// Newer feedback for our content.
		storedFact("f3", memkeys.FactObservation, t0.Add(2*time.Hour), map[string]any{
			"content_id": "c-123", "event": "review_request_changes",
			"summary": "fix the intro", "text": "too long",
		}, "henrik"),
		// Fact with no body at all — must not panic, filtered (no content_id).
		{Fact: memkeys.FactRecord{ID: "f4", Type: memkeys.FactOutcome}},
	}

	items := priorWorkItems("c-123", facts)

	if len(items) != 2 {
		t.Fatalf("want 2 items for c-123, got %d: %+v", len(items), items)
	}
	// Newest-first: f3 (feedback) before f1 (deliverable).
	if items[0].ID != "f3" || items[1].ID != "f1" {
		t.Fatalf("want newest-first [f3 f1], got [%s %s]", items[0].ID, items[1].ID)
	}
	if items[0].Kind != "feedback" || items[0].Type != memkeys.FactObservation {
		t.Errorf("f3: want kind=feedback type=observation, got kind=%s type=%s", items[0].Kind, items[0].Type)
	}
	if items[1].Kind != "deliverable" {
		t.Errorf("f1: want kind=deliverable, got %s", items[1].Kind)
	}
	if items[1].Summary != "Draft done" || items[1].Text != "the prose" || items[1].Agent != "writer" {
		t.Errorf("f1: summary/text/agent not mapped: %+v", items[1])
	}
	// detail carries extra body keys but never the reserved ones.
	if items[1].Detail["status"] != "delivered" {
		t.Errorf("f1: want detail.status=delivered, got %v", items[1].Detail["status"])
	}
	for _, reserved := range []string{"content_id", "event", "summary", "text"} {
		if _, ok := items[1].Detail[reserved]; ok {
			t.Errorf("f1: reserved key %q leaked into detail", reserved)
		}
	}
	// f3 has no extra keys → nil detail.
	if items[0].Detail != nil {
		t.Errorf("f3: want nil detail, got %v", items[0].Detail)
	}
}

func TestPriorWorkItemsEmpty(t *testing.T) {
	if got := priorWorkItems("c-1", nil); got == nil || len(got) != 0 {
		t.Fatalf("want non-nil empty slice, got %+v", got)
	}
}

func TestConceptualKind(t *testing.T) {
	cases := map[string]string{
		memkeys.FactOutcome:     "deliverable",
		memkeys.FactDecision:    "decision",
		memkeys.FactObservation: "feedback",
		"learning":              "learning", // unknown passes through
	}
	for in, want := range cases {
		if got := conceptualKind(in); got != want {
			t.Errorf("conceptualKind(%q)=%q, want %q", in, got, want)
		}
	}
}
