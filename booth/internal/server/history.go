package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"time"

	"github.com/ContentRemixer/Contentremixer/app/memkeys"
)

// history.go serves the content "Prior work" panel (ISI-8455 WS B4): a
// read-only view of the MemKeys work-done facts recorded for one draft —
// deliverables produced, reviewer feedback, decisions/publishes. See
// docs/design/isi-8455-booth-prior-work-panel.md.

// priorWorkFetchLimit bounds the project-scoped fetch. v1 has no content entity
// key (ISI-8453 / ISI-8460), so facts are keyed by entity.project and filtered
// to this content by body.content_id here — the limit keeps that client-side
// scan bounded until the keyed read lands.
const priorWorkFetchLimit = 500

// PriorWorkItem is one MemKeys fact surfaced in the panel. Type is the canonical
// fact.type; Kind is its conceptual label (deliverable/decision/feedback).
type PriorWorkItem struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	Kind      string         `json:"kind"`
	Event     string         `json:"event"`
	Summary   string         `json:"summary"`
	Text      string         `json:"text,omitempty"`
	Agent     string         `json:"agent,omitempty"`
	Detail    map[string]any `json:"detail,omitempty"`
	EventTime time.Time      `json:"eventTime"`
}

// PriorWorkResponse is the GET /v1/content/{id}/prior-work body. Available is
// false (with empty Items) when MemKeys is unconfigured or the read failed, so
// the panel degrades quietly — memory is augmentation, never the critical path.
type PriorWorkResponse struct {
	Items     []PriorWorkItem `json:"items"`
	Available bool            `json:"available"`
}

func (s *Server) contentPriorWork(w http.ResponseWriter, r *http.Request) {
	sess, ok := session(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}
	id := r.PathValue("id")
	// Authorize with the same owner/admin tenancy rule as viewing the draft; its
	// error maps to the usual 401/403/404.
	if _, err := s.content.GetContent(r.Context(), sess, id); err != nil {
		s.writeContentErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.priorWork(r.Context(), id))
}

// priorWork fetches the project's current facts and filters them to this
// content. It never returns an error: a MemKeys outage degrades to
// Available:false so the panel shows "history unavailable" instead of a 5xx.
func (s *Server) priorWork(ctx context.Context, contentID string) PriorWorkResponse {
	empty := PriorWorkResponse{Items: []PriorWorkItem{}, Available: false}
	if s.memkeys == nil {
		return empty
	}
	res, err := s.memkeys.Fetch(ctx, memkeys.Keys{Project: memkeys.Project, Limit: priorWorkFetchLimit})
	if err != nil {
		if s.log != nil {
			s.log.Warn("memkeys: prior-work fetch failed (panel degrades)",
				slog.String("contentID", contentID),
				slog.Bool("retriable", memkeys.Retriable(err)),
				slog.Any("err", err))
		}
		return empty
	}
	return PriorWorkResponse{Items: priorWorkItems(contentID, res.Facts), Available: true}
}

// priorWorkItems filters facts to contentID (by body.content_id) and maps each
// to a panel item, newest-first. Pure so a unit test needs no live server.
//
// ponytail: O(n) body scan over the project's facts — there is no content entity
// key in v1 (ISI-8453), so the per-content filter cannot be pushed to MemKeys;
// the keyed read arrives with ISI-8460 (content moves to entity.labels).
func priorWorkItems(contentID string, facts []memkeys.StoredFact) []PriorWorkItem {
	items := make([]PriorWorkItem, 0, len(facts))
	for _, sf := range facts {
		var body map[string]any
		if len(sf.Fact.Body) > 0 {
			_ = json.Unmarshal(sf.Fact.Body, &body)
		}
		if asString(body["content_id"]) != contentID {
			continue
		}
		detail := map[string]any{}
		for k, v := range body {
			switch k {
			case "content_id", "event", "summary", "text":
				continue
			}
			detail[k] = v
		}
		if len(detail) == 0 {
			detail = nil
		}
		items = append(items, PriorWorkItem{
			ID:        sf.Fact.ID,
			Type:      sf.Fact.Type,
			Kind:      conceptualKind(sf.Fact.Type),
			Event:     asString(body["event"]),
			Summary:   asString(body["summary"]),
			Text:      asString(body["text"]),
			Agent:     sf.Entity["agent"],
			Detail:    detail,
			EventTime: sf.Fact.EventTime,
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		return items[i].EventTime.After(items[j].EventTime)
	})
	return items
}

// conceptualKind maps the canonical fact.type back to the conceptual label the
// B2 recorder collapsed (facts.go: deliverable→outcome, decision→decision,
// feedback→observation). Unknown types pass through unchanged.
func conceptualKind(t string) string {
	switch t {
	case memkeys.FactOutcome:
		return "deliverable"
	case memkeys.FactDecision:
		return "decision"
	case memkeys.FactObservation:
		return "feedback"
	default:
		return t
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}
