package memkeys

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"strings"
	"time"
)

// recall.go is the read-side counterpart to facts.go (ISI-8454 / WS B3). Where
// the Recorder writes a fact at a pipeline transition, the Recaller reads prior
// facts back BEFORE a fulfillment generates, so the agent is conditioned on what
// has already been decided, delivered, and critiqued for this DevRel + content —
// instead of starting cold every run.
//
// # What it reads (contract §3 ops; all best-effort / fail-open)
//
//   - Fetch (keyed, GET /memory/facts): the deterministic read — every CURRENT
//     fact for this project (the wing-folded entity.project, ISI-8452 a). Split
//     by fact.type into feedback (observation), decisions (decision), and
//     delivered (outcome). Facts whose body.content_id matches THIS content are
//     surfaced first (the content-specific slice); the rest are DevRel-wide
//     context. This is the "GET /memory/facts?entity.*" half of the issue scope.
//
//   - Search (semantic, POST /memory/search): the brief is the query, scoped to
//     the project, pulling in topically-relevant prior facts the keyed read may
//     rank low. Degrades silently to nothing when the semantic module is off
//     (feature_disabled) — the keyed read still conditions.
//
//   - Traverse (graph, POST /memory/graph/traverse): the dedup consult. Walk the
//     project (DevRel) node over `deliverable` edges = everything shipped for
//     this DevRel, and surface it so the agent does not re-ship a near-duplicate.
//     Fail-open: a server without the edge model yet returns empty and the keyed
//     delivered-slice carries the dedup surface instead.
//
// # Fail-open is the whole contract (§5)
//
// Memory is augmentation, never the critical path. Recall NEVER errors and never
// blocks generation: every read is wrapped, a miss/outage is logged at debug and
// skipped, and the worst case is an empty conditioning block (exactly the
// pre-B3 behavior). A nil *Recaller is a valid no-op, so an unconfigured
// deployment (no MEMKEYS_* env) needs no nil-guard at the call site.

// reader is the subset of *Client the Recaller needs, named so a test can
// substitute a fake without a live server (mirrors facts.go's storer).
type reader interface {
	Fetch(ctx context.Context, keys Keys) (*FetchResult, error)
	Search(ctx context.Context, query Query) (*SearchResult, error)
	Traverse(ctx context.Context, req TraverseRequest) (*TraverseResult, error)
}

// Recall conditioning bounds. Generous but finite so a long history can never
// blow the agent's prompt budget (the payload-size class of bug, ISI-8177).
const (
	// recallFetchLimit caps the keyed read's facts per project.
	recallFetchLimit = 50
	// recallSearchK caps semantic hits folded in.
	recallSearchK = 8
	// recallTraverseDepth bounds the dedup walk (one hop: project → its facts).
	recallTraverseDepth = 1
	// maxPerSection caps rendered entries per section so the block stays small.
	maxPerSection = 6
	// maxEntryChars caps one rendered entry's text.
	maxEntryChars = 400
)

// nodeKindProject is the snake_case wire kind for the entity.project start
// node. The composite start id stays dotted ("<tenant>|entity.project|<value>",
// contract §3), but start.kind deserializes against the server's NodeKind enum
// (#[serde(rename_all = "snake_case")] / from_wire_kind), which accepts only
// the fixed snake_case kinds — a dotted "entity.project" is rejected as an
// unknown variant, killing the fail-open dedup consult silently (ISI-8532).
const nodeKindProject = "entity_project"

// edgeDeliverable is the graph edge the dedup consult walks: project → delivered
// work (contract's deliverable relationship). A server that does not model it
// yet simply returns no edges (fail-open).
const edgeDeliverable = "deliverable"

// Recaller is the typed read side of the contentremixer fact model. Build one
// with NewRecaller; a nil *Recaller is a valid no-op.
type Recaller struct {
	client  reader
	project string
	log     *slog.Logger
}

// NewRecaller builds a Recaller over a MemKeys client. project is the
// entity.project base ("" defaults to Project); log may be nil (no logging).
func NewRecaller(client reader, project string, log *slog.Logger) *Recaller {
	if strings.TrimSpace(project) == "" {
		project = Project
	}
	return &Recaller{client: client, project: project, log: log}
}

// Recall reads prior facts for a target and returns a conditioning block ready to
// inject into the agent's prompt, or "" when there is nothing (or memory is
// unconfigured / unreachable — fail-open). query is the generation instruction
// (the brief) used as the semantic search text; an empty query skips the
// semantic read but still does the keyed read + dedup consult.
//
// The returned block is Markdown, headed so the agent reads it as grounding, not
// as a new instruction. It never errors — a MemKeys problem yields "".
func (r *Recaller) Recall(ctx context.Context, t Target, query string) string {
	if r == nil || r.client == nil {
		return "" // no-op: unconfigured deployment
	}

	project := r.projectFor(t.Wing)

	// ponytail: the three reads run sequentially, so a MemKeys outage adds up to
	// 3×DefaultTimeout (~6s) before Recall falls through to cold generation.
	// Acceptable for a best-effort read on a concurrency-bounded consumer; upgrade
	// path is an errgroup fan-out if that ceiling ever bites.
	// 1. Keyed read: every current fact for this project, newest first.
	facts := r.fetch(ctx, project)

	// 2. Semantic read: fold topically-relevant hits the keyed read may miss.
	facts = append(facts, r.search(ctx, project, query)...)

	// 3. Dedup consult: everything shipped for this DevRel over deliverable edges.
	shipped := r.traverseDelivered(ctx, project)

	return r.render(dedupeFacts(facts), shipped, t.ContentID)
}

// recalled is one prior fact flattened to what the conditioning block renders.
type recalled struct {
	id        string
	factType  string
	contentID string
	summary   string
	eventTime time.Time
}

// fetch does the keyed read, fail-open. Returns newest-first.
func (r *Recaller) fetch(ctx context.Context, project string) []recalled {
	res, err := r.client.Fetch(ctx, Keys{Project: project, Valid: "current", Limit: recallFetchLimit})
	if err != nil {
		r.miss("fetch", err)
		return nil
	}
	out := make([]recalled, 0, len(res.Facts))
	for _, sf := range res.Facts {
		out = append(out, flatten(sf))
	}
	return out
}

// search does the semantic read, fail-open and silent on feature_disabled.
func (r *Recaller) search(ctx context.Context, project, query string) []recalled {
	if strings.TrimSpace(query) == "" {
		return nil
	}
	res, err := r.client.Search(ctx, Query{Query: query, Project: project, K: recallSearchK})
	if err != nil {
		r.miss("search", err)
		return nil
	}
	out := make([]recalled, 0, len(res.Hits))
	for _, h := range res.Hits {
		out = append(out, flatten(h.Fact))
	}
	return out
}

// traverseDelivered walks the project node over deliverable edges and returns the
// hydrated delivered facts (the dedup surface), fail-open.
func (r *Recaller) traverseDelivered(ctx context.Context, project string) []recalled {
	res, err := r.client.Traverse(ctx, TraverseRequest{
		Start:     StartNode{Kind: nodeKindProject, ID: project},
		Edges:     []string{edgeDeliverable},
		Direction: "out",
		Depth:     recallTraverseDepth,
		Hydrate:   true,
	})
	if err != nil {
		r.miss("traverse", err)
		return nil
	}
	out := make([]recalled, 0, len(res.Nodes))
	for _, raw := range res.Nodes {
		// Hydrated nodes carry the StoredFact shape; a node we cannot decode as a
		// fact is not a deliverable we can surface — skip it (fail-open).
		var sf StoredFact
		if err := json.Unmarshal(raw, &sf); err != nil || sf.Fact.ID == "" {
			continue
		}
		out = append(out, flatten(sf))
	}
	return out
}

// factBody is the structured body the Recorder writes (facts.go record): the
// content_id survives here because there is no content entity key (ISI-8460).
type factBody struct {
	ContentID string `json:"content_id"`
	Summary   string `json:"summary"`
	Text      string `json:"text"`
	Event     string `json:"event"`
}

// flatten projects a StoredFact onto the render shape. The body is best-effort:
// a non-object body (plain text) still yields an entry via the raw string.
func flatten(sf StoredFact) recalled {
	rec := recalled{
		id:        sf.Fact.ID,
		factType:  sf.Fact.Type,
		eventTime: sf.Fact.EventTime,
	}
	var b factBody
	if err := json.Unmarshal(sf.Fact.Body, &b); err == nil {
		rec.contentID = strings.TrimSpace(b.ContentID)
		rec.summary = firstNonEmpty(b.Summary, b.Text, b.Event)
	}
	if rec.summary == "" {
		// Body was a bare JSON string or an unrecognized shape: fall back to its
		// raw text so the entry is never blank.
		var s string
		if err := json.Unmarshal(sf.Fact.Body, &s); err == nil {
			rec.summary = strings.TrimSpace(s)
		}
	}
	if rec.summary == "" {
		rec.summary = sf.Fact.Subject
	}
	return rec
}

// render builds the conditioning block from the collected facts and the dedup
// surface. contentID is this run's content; its facts are called out first.
func (r *Recaller) render(facts, shipped []recalled, contentID string) string {
	// Partition keyed/semantic facts by conceptual kind.
	var feedback, decisions, delivered []recalled
	for _, f := range facts {
		switch f.factType {
		case FactObservation:
			feedback = append(feedback, f)
		case FactDecision:
			decisions = append(decisions, f)
		case FactOutcome:
			delivered = append(delivered, f)
		}
	}
	// The dedup consult's delivered facts merge into the delivered slice; the
	// combined set is deduped and the content-specific items float up.
	delivered = dedupeFacts(append(delivered, shipped...))

	cid := strings.TrimSpace(contentID)
	feedback = orderForContent(feedback, cid)
	decisions = orderForContent(decisions, cid)
	delivered = orderForContent(delivered, cid)

	var b strings.Builder
	section := func(label, hint string, items []recalled) {
		if len(items) == 0 {
			return
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("### ")
		b.WriteString(label)
		if hint != "" {
			b.WriteString(" ")
			b.WriteString(hint)
		}
		for i, it := range items {
			if i >= maxPerSection {
				break
			}
			b.WriteString("\n- ")
			b.WriteString(renderEntry(it, cid))
		}
	}

	// Feedback and decisions condition HOW to generate; the delivered list is the
	// dedup surface (what not to repeat). Order mirrors that priority.
	section("Reviewer feedback", "(most relevant first — address it)", feedback)
	section("Prior decisions", "(honor these)", decisions)
	section("Already delivered for this DevRel", "(do NOT re-ship a near-duplicate)", delivered)

	if b.Len() == 0 {
		return ""
	}
	return "## Memory: prior work for this content\n" +
		"Facts recorded for this DevRel and content from earlier runs. Build on them; do not contradict a decision or duplicate a delivered item.\n\n" +
		b.String()
}

// renderEntry renders one fact as a bounded bullet, tagging a content-specific
// item so the agent knows it is about THIS draft.
func renderEntry(it recalled, cid string) string {
	s := clampEntry(it.summary)
	if cid != "" && it.contentID == cid {
		return s + " [this content]"
	}
	if it.contentID != "" {
		return s + " [content " + it.contentID + "]"
	}
	return s
}

// orderForContent sorts so facts about cid come first, then by event time
// (newest first), giving stable, content-relevant ordering.
func orderForContent(items []recalled, cid string) []recalled {
	sort.SliceStable(items, func(i, j int) bool {
		ai := cid != "" && items[i].contentID == cid
		aj := cid != "" && items[j].contentID == cid
		if ai != aj {
			return ai // content-specific first
		}
		return items[i].eventTime.After(items[j].eventTime) // newest first
	})
	return items
}

// dedupeFacts collapses facts by id (a fact read via both Fetch and Search, or
// Fetch and Traverse, appears once). Facts with no id (defensive) are kept.
func dedupeFacts(items []recalled) []recalled {
	seen := make(map[string]struct{}, len(items))
	out := items[:0]
	for _, it := range items {
		if it.id != "" {
			if _, dup := seen[it.id]; dup {
				continue
			}
			seen[it.id] = struct{}{}
		}
		out = append(out, it)
	}
	return out
}

// projectFor mirrors Recorder.projectFor: fold a wing into the entity.project
// value namespace (ISI-8452 a) so recall keys exactly what the Recorder wrote.
func (r *Recaller) projectFor(wing string) string {
	if w := strings.Trim(strings.TrimSpace(wing), "/"); w != "" {
		return r.project + "/" + w
	}
	return r.project
}

func (r *Recaller) miss(op string, err error) {
	if r.log != nil {
		r.log.Debug("memkeys: recall read failed (continuing cold)",
			slog.String("op", op),
			slog.Bool("retriable", Retriable(err)),
			slog.Any("err", err))
	}
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if t := strings.TrimSpace(s); t != "" {
			return t
		}
	}
	return ""
}

// clampEntry truncates to maxEntryChars runes, rune-safe, collapsing newlines so
// one entry stays a single bullet.
func clampEntry(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= maxEntryChars {
		return s
	}
	return string(r[:maxEntryChars]) + "…"
}
