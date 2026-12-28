package execmem

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/ContentRemixer/Contentremixer/app/memkeys"
)

// DefaultResumeLimit bounds the keyed read Resume issues on the session anchor
// before port-side-filtering to the actor's checkpoint subject (ADR-0006 §5).
const DefaultResumeLimit = 16

// kindBinding is the frozen EntryKind → wire binding (ADR-0006 §3): each logical
// kind maps to exactly one (source.kind, fact.type) over the existing envelope.
// Nothing new is invented. anchor documents which entity key carries the kind;
// it is applied in envelopeFor.
type kindBinding struct {
	source string // memkeys.Source*
	fact   string // memkeys.Fact*
}

var kindBindings = map[EntryKind]kindBinding{
	KindCheckpoint: {memkeys.SourceTelemetryLearning, memkeys.FactContext},
	KindLearning:   {memkeys.SourceTelemetryLearning, memkeys.FactLearning},
	KindProgress:   {memkeys.SourceGatewayFlush, memkeys.FactContext},
	KindSettle:     {memkeys.SourceRunSettle, memkeys.FactOutcome},
	KindExchange:   {memkeys.SourceA2AExchange, memkeys.FactObservation},
}

// MemKeys implements the execution-memory port over the existing four-op MemKeys
// client (ADR-0006 §6): Record→Store, Resume/Recall→Fetch, Search→Search,
// Trace→Traverse. It names one MemKeys type (the client) only at the boundary —
// the Memory interface stays backend-neutral, so a non-MemKeys backend satisfies
// it unchanged. No new MemKeys tool; no server change; every call is an existing
// op with the fixed envelope template of §3/§5.
type MemKeys struct {
	client *memkeys.Client
	// now is the clock (overridable in tests); nil => time.Now.
	now func() time.Time
}

var _ Memory = (*MemKeys)(nil)

// NewMemKeys wraps a MemKeys client as the execution-memory port. client must be
// non-nil (callers that may be unconfigured use FromEnv, which falls back to
// NoOp).
func NewMemKeys(client *memkeys.Client) *MemKeys { return &MemKeys{client: client} }

func (m *MemKeys) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now().UTC()
}

// Record maps the entry onto the §3 wire binding and stores it. The returned ref
// is the stable MemKeys fact id. Idempotent on repeat (the server collapses a
// duplicate), matching the port's idempotency contract.
func (m *MemKeys) Record(ctx context.Context, scope Scope, e Entry) (EntryRef, error) {
	env, err := m.envelopeFor(scope, e)
	if err != nil {
		return "", err
	}
	res, err := m.client.Store(ctx, env)
	if err != nil {
		return "", err
	}
	return EntryRef(res.FactID), nil
}

// envelopeFor builds the fixed envelope template for (scope, entry) per the
// frozen wire binding (ADR-0006 §3, §5).
func (m *MemKeys) envelopeFor(scope Scope, e Entry) (memkeys.Envelope, error) {
	b, ok := kindBindings[e.Kind]
	if !ok {
		return memkeys.Envelope{}, errors.New("execmem: unknown entry kind " + string(e.Kind))
	}

	topic := strings.TrimSpace(e.Topic)
	switch e.Kind {
	case KindCheckpoint:
		// Every checkpoint an actor writes shares one subject so Resume recovers
		// the newest by ordering alone (ADR-0006 §4).
		topic = TopicCheckpoint
	case KindProgress, KindSettle:
		// Default the topic to the kind so the subject is meaningful and greppable
		// (ADR-0006 §5 example: "exec:planner:progress").
		if topic == "" {
			topic = string(e.Kind)
		}
	}

	ev := e.EventTime
	if ev.IsZero() {
		ev = m.clock()
	}

	fact := memkeys.Fact{
		Type:       b.fact,
		Body:       e.Body,
		Subject:    Subject(e.Actor, topic),
		EventTime:  &ev,
		Supersedes: string(e.Supersedes),
	}
	if e.Confidence > 0 {
		c := e.Confidence
		fact.Confidence = &c
	}

	// Entity keys carry the keyset dimensions (ADR-0006 §2). The kind-specific
	// anchor plus the always-present work-item binding (server-enriched when
	// absent on run-anchored writes).
	ent := memkeys.Entity{
		Project: strings.TrimSpace(scope.WorkItem.Project),
		Issue:   strings.TrimSpace(scope.WorkItem.Issue),
		PR:      strings.TrimSpace(scope.WorkItem.PR),
	}
	switch e.Kind {
	case KindCheckpoint, KindLearning:
		// Relaunch-stable anchor: the session → entity.service.
		ent.Service = strings.TrimSpace(scope.Session)
	case KindProgress, KindSettle:
		// Ephemeral run anchor; read back by work item, never the dead run id.
		ent.Run = strings.TrimSpace(scope.Run)
	case KindExchange:
		ent.Thread = strings.TrimSpace(e.Thread)
	}

	return memkeys.Envelope{
		Source: memkeys.Source{Kind: b.source, EmittedAt: ev},
		Entity: ent,
		Fact:   fact,
	}, nil
}

// Resume returns the newest checkpoint actor wrote on the session anchor, or
// (nil, nil) if it has none (ADR-0006 §5). It is a single keyed fetch,
// newest-first, port-side-filtered to the actor's checkpoint subject — no new
// query semantics, no supersession reliance. Recognizes both the generalized
// "exec:<actor>:checkpoint" spelling and the legacy ADR-0003
// "task_state:<actor>" checkpoint subject (zero migration).
func (m *MemKeys) Resume(ctx context.Context, scope Scope, actor string) (*Checkpoint, error) {
	session := strings.TrimSpace(scope.Session)
	if session == "" {
		return nil, nil
	}
	res, err := m.client.Fetch(ctx, memkeys.Keys{
		Service: session,
		Type:    memkeys.FactContext,
		Limit:   DefaultResumeLimit,
	})
	if err != nil {
		return nil, err
	}
	want := Subject(actor, TopicCheckpoint)
	legacy := "task_state:" + strings.TrimSpace(actor)
	// Fetch returns newest-first (ORDER BY event_time DESC, id DESC); the first
	// matching-subject row is the live checkpoint.
	for _, sf := range res.Facts {
		if sf.Fact.Subject == want || sf.Fact.Subject == legacy {
			return &Checkpoint{
				Actor:     actor,
				Body:      sf.Fact.Body,
				EventTime: sf.Fact.EventTime,
				Ref:       EntryRef(sf.Fact.ID),
			}, nil
		}
	}
	return nil, nil
}

// Recall returns keyed entries newest-first (ADR-0006 §1). It maps the query's
// scope onto entity keys, the optional Kind onto fact.type, and port-side-filters
// by the actor's subject prefix when Actor is set.
func (m *MemKeys) Recall(ctx context.Context, q Query) ([]Entry, error) {
	keys := memkeys.Keys{
		Project: strings.TrimSpace(q.Scope.WorkItem.Project),
		Issue:   strings.TrimSpace(q.Scope.WorkItem.Issue),
		PR:      strings.TrimSpace(q.Scope.WorkItem.PR),
		Service: strings.TrimSpace(q.Scope.Session),
		Run:     strings.TrimSpace(q.Scope.Run),
		Limit:   q.Limit,
	}
	if b, ok := kindBindings[q.Kind]; ok && q.Kind != "" {
		keys.Type = b.fact
	}
	if !q.AsOf.IsZero() {
		t := q.AsOf.UTC()
		keys.AsOf = &t
	}
	res, err := m.client.Fetch(ctx, keys)
	if err != nil {
		return nil, err
	}
	prefix := ""
	if strings.TrimSpace(q.Actor) != "" {
		prefix = SubjectPrefix(q.Actor)
	}
	out := make([]Entry, 0, len(res.Facts))
	for _, sf := range res.Facts {
		if prefix != "" && !subjectMatchesActor(sf.Fact.Subject, prefix) {
			continue
		}
		out = append(out, storedToEntry(sf.Fact, q.Kind))
	}
	return out, nil
}

// Search is the optional semantic tier (ADR-0006 §1). It fails closed with
// ErrUnsupported when the server reports feature_disabled, never an empty
// success, so a caller degrades deliberately to Recall.
func (m *MemKeys) Search(ctx context.Context, scope Scope, text string, k int) ([]Hit, error) {
	res, err := m.client.Search(ctx, memkeys.Query{
		Query:   text,
		Project: strings.TrimSpace(scope.WorkItem.Project),
		Issue:   strings.TrimSpace(scope.WorkItem.Issue),
		K:       k,
	})
	if err != nil {
		if isFeatureDisabled(err) {
			return nil, ErrUnsupported
		}
		return nil, err
	}
	out := make([]Hit, 0, len(res.Hits))
	for _, h := range res.Hits {
		out = append(out, Hit{Entry: storedToEntry(h.Fact.Fact, ""), Score: h.Score})
	}
	return out, nil
}

// Trace is the optional relationship walk (ADR-0006 §1). ErrUnsupported when the
// server reports feature_disabled.
func (m *MemKeys) Trace(ctx context.Context, start NodeRef, spec TraceSpec) (Subgraph, error) {
	res, err := m.client.Traverse(ctx, memkeys.TraverseRequest{
		Start:     memkeys.StartNode{Kind: start.Kind, ID: start.ID},
		Edges:     spec.Edges,
		Direction: spec.Direction,
		Depth:     spec.Depth,
		Hydrate:   true,
	})
	if err != nil {
		if isFeatureDisabled(err) {
			return Subgraph{}, ErrUnsupported
		}
		return Subgraph{}, err
	}
	sg := Subgraph{Nodes: res.Nodes}
	for _, e := range res.Edges {
		sg.Edges = append(sg.Edges, TraceEdge{From: e.From, To: e.To, EdgeType: e.EdgeType})
	}
	return sg, nil
}

// storedToEntry maps a hydrated MemKeys fact back onto an Entry, parsing the
// actor/topic out of the "exec:<actor>[:<topic>]" subject grammar.
func storedToEntry(f memkeys.FactRecord, kind EntryKind) Entry {
	actor, topic := parseSubject(f.Subject)
	return Entry{
		Kind:       kind,
		Actor:      actor,
		Topic:      topic,
		Body:       json.RawMessage(f.Body),
		EventTime:  f.EventTime,
		Confidence: f.Confidence,
	}
}

// parseSubject splits "exec:<actor>[:<topic>]" into (actor, topic). A subject
// that is not in the exec namespace yields ("", "") — the caller keeps the raw
// fact but attributes no actor.
func parseSubject(subject string) (actor, topic string) {
	rest, ok := strings.CutPrefix(subject, "exec:")
	if !ok {
		return "", ""
	}
	if a, t, found := strings.Cut(rest, ":"); found {
		return a, t
	}
	return rest, ""
}

// subjectMatchesActor reports whether subject belongs to the actor named by
// prefix ("exec:<actor>"): an exact match (no topic) or a "<prefix>:" match (a
// topic follows). Guards against "exec:planner" matching "exec:planner2".
func subjectMatchesActor(subject, prefix string) bool {
	return subject == prefix || strings.HasPrefix(subject, prefix+":")
}

// isFeatureDisabled reports whether err is the MemKeys feature_disabled signal
// (the optional-tier-absent code), which the port surfaces as ErrUnsupported.
func isFeatureDisabled(err error) bool {
	var ae *memkeys.APIError
	return errors.As(err, &ae) && ae.Code == memkeys.CodeFeatureDisabled
}
