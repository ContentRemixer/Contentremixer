package content

import (
	"context"
	"fmt"
	"sort"
)

// activeruns.go is the Phase-2 WS0 foundation (ISI-8310): one source of truth
// for "an agent is working" that every Phase-2 surface consumes. "Working" is an
// in-flight AgentRequest (booth.illustration_requests) — a row whose lifecycle
// status is `requested` (queued, not yet claimed) or `in_progress` (claimed, run
// in flight). Everything else (delivered/accepted/cancelled/failed) is settled
// and does NOT count toward an active run.
//
// Why the lifecycle status — not the substrate actor Phase — is the source of
// truth: the substrate actor exposes a finer phase (spawning/working/flushing/…,
// app/internal/substrate.Phase) but that is EPHEMERAL — it is polled only during
// the in_progress window and never persisted on the request row. The durable,
// queryable signal for "is an agent working on this draft" is the request
// lifecycle, and ClaimRequest flips requested → in_progress at exactly the
// moment the consumer picks the work up, so the status already carries the
// queued-vs-running distinction WS3's comment chip needs. We expose that as a
// coarse ActivePhase rather than leaking the internal status enum to the FE.

// ActivePhase is the coarse, UI-facing phase of an in-flight agent run (ISI-8310
// / ISI-8260 §5). It is the queued-vs-running distinction the Phase-2 comment
// chip renders as "Assigned" vs "Agent working…", derived from the request
// lifecycle. It is deliberately coarser (two values) than the substrate actor
// Phase so the FE contract is stable and decoupled from the internal lifecycle
// enum and from the transient substrate progress markers.
type ActivePhase string

const (
	// PhaseQueued — the request is assigned but the fulfillment consumer has not
	// claimed it yet (status `requested`). UX: "Assigned".
	PhaseQueued ActivePhase = "queued"
	// PhaseRunning — the consumer claimed the request and the run is in flight
	// (status `in_progress`). UX: "Agent working…".
	PhaseRunning ActivePhase = "running"
)

// IsActiveRun reports whether a request status counts as an in-flight agent run
// (ISI-8310): requested (queued) or in_progress (running). Every other status is
// settled and never counts toward "an agent is working". This is THE predicate
// all Phase-2 aggregates share, so the definition of "working" lives in one place.
func IsActiveRun(s IllustrationStatus) bool {
	return s == IllustrationRequested || s == IllustrationInProgress
}

// ActiveRunPhase maps a request status to its coarse ActivePhase, or "" for a
// status that is not an in-flight run. WS3 reads a single request (GET
// /v1/agent-requests/{id}) and calls this to pick the Assigned-vs-Working chip
// without re-deriving the mapping — the shared contract for the per-thread chip.
func ActiveRunPhase(s IllustrationStatus) ActivePhase {
	switch s {
	case IllustrationRequested:
		return PhaseQueued
	case IllustrationInProgress:
		return PhaseRunning
	default:
		return ""
	}
}

// ActiveRunDoc is one live document in the active-runs aggregate (ISI-8310): a
// draft with at least one in-flight agent run, with the run count split by
// ActivePhase. It carries the title + owner so the tenant-wide popover can name
// the doc ("what/where") without a second lookup, and doubles as the per-document
// aggregate the content-list badge indexes by ContentID (Total). Running + Queued
// == Total by construction.
type ActiveRunDoc struct {
	ContentID string `json:"contentId"`
	Title     string `json:"title"`
	Owner     string `json:"owner"`
	Total     int    `json:"total"`
	Queued    int    `json:"queued"`
	Running   int    `json:"running"`
}

// ActiveRunsSummary is the tenant-wide active-runs aggregate (ISI-8310) that
// feeds the global "agents working" popover AND the per-document content-list
// badges in one payload (single source of truth). Total/Queued/Running are the
// tenant-wide totals; Docs is the live-doc list (each draft with ≥1 active run),
// most-active first. A content-list consumer indexes Docs by ContentID for its
// per-row badge; the popover reads the top-level totals + Docs. Docs is never nil
// (empty slice when nothing is running) so it JSON-encodes as [] not null.
type ActiveRunsSummary struct {
	Total   int            `json:"total"`
	Queued  int            `json:"queued"`
	Running int            `json:"running"`
	Docs    []ActiveRunDoc `json:"docs"`
}

// activeRunRow is one grouped (content, status) tally from the aggregate query —
// the raw shape aggregateActiveRuns folds into the summary. Kept unexported: it
// is the SQL↔Go seam, not part of the consumer contract.
type activeRunRow struct {
	ContentID string
	Title     string
	Owner     string
	Status    IllustrationStatus
	Count     int
}

// aggregateActiveRuns folds the grouped (content, status, count) tallies into the
// tenant-wide summary: one ActiveRunDoc per content_id with the per-phase split,
// plus the rolled-up tenant totals. Rows with a non-active status are ignored
// (defence in depth — the query already filters to active statuses). Docs is
// sorted most-active first (running desc, then total desc, then contentId asc)
// for a stable, useful popover order. Pure function so the fold is unit-tested
// without a database.
func aggregateActiveRuns(rows []activeRunRow) ActiveRunsSummary {
	byContent := make(map[string]*ActiveRunDoc)
	var out ActiveRunsSummary
	for _, r := range rows {
		phase := ActiveRunPhase(r.Status)
		if phase == "" || r.Count <= 0 {
			continue
		}
		d := byContent[r.ContentID]
		if d == nil {
			d = &ActiveRunDoc{ContentID: r.ContentID, Title: r.Title, Owner: r.Owner}
			byContent[r.ContentID] = d
		}
		d.Total += r.Count
		out.Total += r.Count
		switch phase {
		case PhaseQueued:
			d.Queued += r.Count
			out.Queued += r.Count
		case PhaseRunning:
			d.Running += r.Count
			out.Running += r.Count
		}
	}
	out.Docs = make([]ActiveRunDoc, 0, len(byContent))
	for _, d := range byContent {
		out.Docs = append(out.Docs, *d)
	}
	sort.Slice(out.Docs, func(i, j int) bool {
		a, b := out.Docs[i], out.Docs[j]
		if a.Running != b.Running {
			return a.Running > b.Running
		}
		if a.Total != b.Total {
			return a.Total > b.Total
		}
		return a.ContentID < b.ContentID
	})
	return out
}

// ActiveRunsSummary returns the tenant-wide active-runs aggregate (ISI-8310) for
// the given owner filter: "" for every owner (the Admin / tenant-wide popover),
// or a subject to scope to the drafts that subject owns (a DevRel). The scope is
// the CONTENT owner — the same tenancy ListContents applies — so the Docs list
// lines up 1:1 with the drafts the caller can see and its per-doc counts back the
// content-list badge directly.
//
// It is ONE grouped query joined to contents (no N+1): the active-run tallies per
// (content, status) are rolled up in Go by the pure aggregateActiveRuns. Only
// in-flight statuses (requested/in_progress) are counted.
func (s *Store) ActiveRunsSummary(ctx context.Context, ownerFilter string) (ActiveRunsSummary, error) {
	q := `
SELECT ir.content_id, c.title, c.owner_subject, ir.status, count(*)
  FROM booth.illustration_requests ir
  JOIN booth.contents c ON c.id = ir.content_id
 WHERE ir.status IN ($1, $2)`
	args := []any{string(IllustrationRequested), string(IllustrationInProgress)}
	if ownerFilter != "" {
		args = append(args, ownerFilter)
		q += fmt.Sprintf(" AND c.owner_subject = $%d", len(args))
	}
	q += " GROUP BY ir.content_id, c.title, c.owner_subject, ir.status"
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return ActiveRunsSummary{}, fmt.Errorf("content: summarize active runs: %w", err)
	}
	defer rows.Close()
	var tallies []activeRunRow
	for rows.Next() {
		var r activeRunRow
		var status string
		if err := rows.Scan(&r.ContentID, &r.Title, &r.Owner, &status, &r.Count); err != nil {
			return ActiveRunsSummary{}, fmt.Errorf("content: scan active run tally: %w", err)
		}
		r.Status = IllustrationStatus(status)
		tallies = append(tallies, r)
	}
	if err := rows.Err(); err != nil {
		return ActiveRunsSummary{}, fmt.Errorf("content: iterate active run tallies: %w", err)
	}
	return aggregateActiveRuns(tallies), nil
}
