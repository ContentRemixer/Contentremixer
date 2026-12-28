// Package execmem is the Agent Substrate's execution-memory seam (MemKeys
// ADR-0006, Paperclip ISI-8605 / keystone ISI-8603) — a thin, swappable port
// that actors and harnesses use to persist and recall their OWN execution
// memory: the decisions, outcomes, observations and resume-state an actor
// accumulates as it runs, so a relaunched or downstream actor can pick up where
// the last one left off.
//
// It is a SIBLING of the frozen Dispatcher port (internal/dispatch/port), never
// a change to it (ADR-0006 §Context invariant 2). This package names no MemKeys
// type, so a different backend can satisfy Memory unchanged; MemKeys is one
// implementation (see memkeys.go), expressing every call over the existing
// four-op surface (store/fetch/search/traverse) with zero new server tool
// (ADR-0006 §Context invariant 1).
//
// Memory is augmentation, never the critical path — exactly as the underlying
// MemKeys client is (log-and-continue on error). A harness that cannot reach the
// memory backend runs unchanged; the no-op implementation (NoOp) makes an
// unconfigured deployment behave as it did before the seam existed.
package execmem

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

// ErrUnsupported is returned by the OPTIONAL verbs (Search, Trace) when the
// backend has no such tier. It is never an empty success, so a caller can
// degrade deliberately (ADR-0006 §1, §6.4/§6.5).
var ErrUnsupported = errors.New("execmem: operation unsupported by backend")

// Memory is the execution-memory port (ADR-0006 §1, frozen). A conforming
// implementation exposes exactly these verbs — no more. The verbs are the four
// MemKeys ops narrowed to an actor's vocabulary: Record→store, Resume/Recall→
// fetch, Search→search, Trace→traverse.
type Memory interface {
	// Record persists one execution-memory entry and returns a stable ref.
	// Idempotent on (scope, entry.Actor, entry.Topic, entry.EventTime).
	Record(ctx context.Context, scope Scope, e Entry) (EntryRef, error)

	// Resume returns the newest checkpoint an actor wrote within a scope, or
	// (nil, nil) if it has none. The FIRST call a relaunched actor makes.
	Resume(ctx context.Context, scope Scope, actor string) (*Checkpoint, error)

	// Recall returns keyed execution-memory entries, newest-first. Deterministic:
	// same query → same set. No ranking, no embeddings.
	Recall(ctx context.Context, q Query) ([]Entry, error)

	// Search is OPTIONAL semantic recall. Returns ErrUnsupported when the backend
	// has no semantic tier — never an empty success. Bounded by the caller's
	// tenant (derived server-side from the verified principal).
	Search(ctx context.Context, scope Scope, text string, k int) ([]Hit, error)

	// Trace is OPTIONAL relationship walking (supersession chains, work-item
	// links, producer attribution). Returns ErrUnsupported if unimplemented.
	Trace(ctx context.Context, start NodeRef, spec TraceSpec) (Subgraph, error)
}

// EntryKind is the logical kind of an execution-memory entry. Each kind binds to
// exactly one (source.kind, fact.type, required anchor) on the MemKeys wire
// (ADR-0006 §3); the binding table is private to the MemKeys implementation so
// this port stays backend-neutral.
type EntryKind string

const (
	// KindCheckpoint is the resume state an actor writes; rides the relaunch-
	// stable session anchor and is the ONLY kind Resume reads.
	KindCheckpoint EntryKind = "checkpoint"
	// KindLearning is a durable learning/decision; rides a relaunch-stable
	// anchor (session or work item). SHOULD carry Confidence.
	KindLearning EntryKind = "learning"
	// KindProgress is in-run progress; anchored on the ephemeral run, read back
	// by work item (never a resume key).
	KindProgress EntryKind = "progress"
	// KindSettle is a run's terminal outcome; anchored on the ephemeral run,
	// read back by work item.
	KindSettle EntryKind = "settle"
	// KindExchange is an inter-actor message; anchored on a thread.
	KindExchange EntryKind = "exchange"
)

// TopicCheckpoint is the fixed topic every checkpoint entry shares, so one
// actor's checkpoints collapse onto one subject and Resume recovers the newest
// by ordering alone (ADR-0006 §4, §5) with no supersession reliance.
const TopicCheckpoint = "checkpoint"

// EntryRef is a stable, backend-opaque reference to one stored entry (the
// MemKeys fact id). The empty ref means "none".
type EntryRef string

// WorkItem is the optional work binding of a scope (ADR-0006 §2). Server-
// enriched when omitted on a run-anchored write.
type WorkItem struct {
	Project string
	Issue   string
	PR      string
}

// Empty reports whether no work-item dimension is set.
func (w WorkItem) Empty() bool {
	return strings.TrimSpace(w.Project) == "" &&
		strings.TrimSpace(w.Issue) == "" &&
		strings.TrimSpace(w.PR) == ""
}

// Scope IS the keyset: the Substrate identity under which memory is keyed
// (ADR-0006 §2). Session maps to entity.service (stable across suspend→relaunch,
// the resume anchor); Run maps to entity.run (fresh each launch, never a resume
// key); WorkItem maps to entity.project/issue/pr.
type Scope struct {
	// Session is stable across suspend→relaunch; the RESUME anchor. A harness
	// that cannot guarantee stability mints and persists a stable id out-of-band
	// and passes it here (ADR-0006 §2, the one assumption the gate validates).
	Session string
	// Run is one dispatch; fresh every launch; empty for checkpoints.
	Run string
	// WorkItem is the optional work binding; server-enriched when omitted.
	WorkItem WorkItem
}

// Entry is one execution-memory entry to Record (ADR-0006 §1).
type Entry struct {
	// Kind selects the wire binding (ADR-0006 §3).
	Kind EntryKind
	// Actor is the logical role (planner, coder, reviewer…) → the fact.subject
	// discriminator "exec:<actor>[:<topic>]" (ADR-0006 §4). NEVER entity.agent,
	// which the server overwrites with the authenticated principal.
	Actor string
	// Topic is the optional supersession grain within an actor. Checkpoints use
	// the fixed TopicCheckpoint; decisions/learnings use a topic slug; append-
	// only observations may omit it.
	Topic string
	// Body is text OR a structured payload — the only producer-only datum.
	Body any
	// EventTime is when it happened; defaults to now when zero.
	EventTime time.Time
	// Confidence is optional; SHOULD be set for Kind=learning.
	Confidence float64
	// Supersedes is the optional prior entry this versions (→ fact.supersedes).
	Supersedes EntryRef
	// Thread is required only for Kind=exchange (→ entity.thread).
	Thread string
}

// Checkpoint is the newest resume state an actor wrote, as recovered by Resume
// (ADR-0006 §1, §5).
type Checkpoint struct {
	Actor     string
	Body      json.RawMessage
	EventTime time.Time
	Ref       EntryRef
}

// Query is a deterministic keyed read (ADR-0006 §1). At least one of
// Scope.Session or Scope.WorkItem must be set.
type Query struct {
	Scope Scope
	Kind  EntryKind // optional filter
	Actor string    // optional filter (subject-prefix, port-side)
	Limit int
	AsOf  time.Time // optional point-in-time replay
}

// Hit is one semantic-search result (ADR-0006 §1).
type Hit struct {
	Entry Entry
	Score float64
}

// NodeRef is a traversal origin for Trace (ADR-0006 §1).
type NodeRef struct {
	Kind string
	ID   string
}

// TraceSpec bounds a Trace walk.
type TraceSpec struct {
	Edges     []string
	Direction string // out|in|both
	Depth     int
}

// Subgraph is the result of a Trace walk.
type Subgraph struct {
	Nodes []json.RawMessage
	Edges []TraceEdge
}

// TraceEdge is one relationship in a Subgraph.
type TraceEdge struct {
	From     string
	To       string
	EdgeType string
}

// actorRE is the frozen actor grammar (ADR-0006 §4): a logical role slug.
var actorRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// ValidActor reports whether actor matches the frozen actor grammar.
func ValidActor(actor string) bool { return actorRE.MatchString(actor) }

// Subject renders the frozen execution-memory subject grammar
// "exec:<actor>[:<topic>]" (ADR-0006 §4). The reserved "exec:" namespace keeps
// execution-memory subjects greppable as a set and collision-free from other
// subject conventions. An empty topic yields "exec:<actor>".
func Subject(actor, topic string) string {
	a := strings.TrimSpace(actor)
	t := strings.TrimSpace(topic)
	if t == "" {
		return "exec:" + a
	}
	return "exec:" + a + ":" + t
}

// SubjectPrefix renders the "exec:<actor>" prefix used to port-side-filter a
// keyed fetch to one actor's entries (ADR-0006 §5).
func SubjectPrefix(actor string) string { return "exec:" + strings.TrimSpace(actor) }
