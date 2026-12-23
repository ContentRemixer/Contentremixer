package memkeys

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Source identifies what produced a fact. Kind and EmittedAt are required on a
// Store; Producer is advisory — the server verifies/overwrites it from the
// authenticated principal, so callers normally leave it empty.
type Source struct {
	Kind      string    `json:"kind"`
	Producer  string    `json:"producer,omitempty"`
	EmittedAt time.Time `json:"emitted_at"`
}

// Known source kinds (architecture.md — the fact envelope).
const (
	SourceGatewayFlush      = "gateway_flush"
	SourceRunSettle         = "run_settle"
	SourceA2AExchange       = "a2a_exchange"
	SourceTelemetryLearning = "telemetry_learning"
)

// Fact is the producer-supplied payload. Body is the only always-required
// field; the server defaults Type per Source.Kind. Subject is required when
// Supersedes is set (it names the supersession grain).
type Fact struct {
	Type       string     `json:"type,omitempty"`
	Body       any        `json:"body"` // natural-language text OR a structured payload
	Subject    string     `json:"subject,omitempty"`
	EventTime  *time.Time `json:"event_time,omitempty"`
	Confidence *float64   `json:"confidence,omitempty"`
	Supersedes string     `json:"supersedes,omitempty"`
}

// Known fact types.
const (
	FactDecision    = "decision"
	FactOutcome     = "outcome"
	FactObservation = "observation"
	FactLearning    = "learning"
	FactContext     = "context"
)

// Entity carries client-asserted key hints. The server validates and enriches
// them; custody-sensitive keys (e.g. agent) are overwritten from the verified
// principal. Empty fields are omitted from the wire envelope.
type Entity struct {
	Project          string `json:"project,omitempty"`
	Issue            string `json:"issue,omitempty"`
	PR               string `json:"pr,omitempty"`
	Agent            string `json:"agent,omitempty"`
	Run              string `json:"run,omitempty"`
	Thread           string `json:"thread,omitempty"`
	Service          string `json:"service,omitempty"`
	CounterpartAgent string `json:"counterpart_agent,omitempty"`

	// Labels is the generic client-assertable keyed-scope map (ISI-8460 / c2):
	// each entry becomes an entity.labels.<k> keyed dimension on the server, so a
	// non-factory domain (wing/devrel, marketing, …) gets keyed scoping without a
	// per-domain schema change. Additive and back-compat — a pre-upgrade server
	// that does not model labels simply ignores the block (best-effort semantics).
	Labels map[string]string `json:"labels,omitempty"`
}

// Envelope is a raw fact push (POST /memory/facts). provenance is intentionally
// absent: the server stamps it from the verified principal and discards any
// client-supplied block whole, so the field is not modeled here.
type Envelope struct {
	Source      Source   `json:"source"`
	Entity      Entity   `json:"entity"`
	Fact        Fact     `json:"fact"`
	Attachments []string `json:"attachments,omitempty"`
}

// validate catches the guaranteed-reject programmer errors locally so a caller
// fails fast instead of paying a round-trip. The server is still the authority
// on keys, time, and the per-source anchor.
func (e Envelope) validate() error {
	switch {
	case strings.TrimSpace(e.Source.Kind) == "":
		return &InputError{"envelope needs source.kind"}
	case e.Source.EmittedAt.IsZero():
		return &InputError{"envelope needs source.emitted_at"}
	case e.Fact.Body == nil:
		return &InputError{"envelope needs fact.body"}
	case strings.TrimSpace(e.Fact.Supersedes) != "" && strings.TrimSpace(e.Fact.Subject) == "":
		return &InputError{"fact.subject required when fact.supersedes is set"}
	}
	return nil
}

// FactRecord is the authoritative hydrated record returned by every read. Body
// is kept as raw JSON so a caller decodes it to whatever shape it stored (text
// or structured) without the client guessing.
type FactRecord struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	Subject    string          `json:"subject"`
	Body       json.RawMessage `json:"body"`
	Confidence float64         `json:"confidence"`
	EventTime  time.Time       `json:"event_time"`
}

// StoredFact wraps a FactRecord with its resolved entity keys and provenance.
type StoredFact struct {
	Fact       FactRecord        `json:"fact"`
	Entity     map[string]string `json:"entity"`
	Provenance map[string]any    `json:"provenance"`
}

// Linter is one advisory golden-path rule returned additively by reads (never
// as a search hit). Fields mirror the wire's dotted keys.
type Linter struct {
	Scope    string            `json:"scope"`
	Severity string            `json:"severity"`
	FactID   string            `json:"fact.id"`
	Subject  string            `json:"fact.subject"`
	Body     json.RawMessage   `json:"fact.body"`
	Entity   map[string]string `json:"entity"`
}

// StoreResult is the response to Store. Duplicate is true when an idempotent
// repeat wrote nothing new.
type StoreResult struct {
	FactID             string            `json:"fact_id"`
	Keyed              bool              `json:"keyed"`
	EntityKeysResolved map[string]string `json:"entity_keys_resolved"`
	Duplicate          bool              `json:"duplicate"`
}

// FetchResult is the response to Fetch.
type FetchResult struct {
	Facts             []StoredFact `json:"facts"`
	ApplicableLinters []Linter     `json:"applicable_linters"`
}

// Hit is one semantic-search result.
type Hit struct {
	Fact        StoredFact     `json:"fact"`
	Score       float64        `json:"score"`
	Via         string         `json:"via"`
	DigestScope map[string]any `json:"digest_scope,omitempty"`
}

// SearchResult is the response to Search.
type SearchResult struct {
	Hits              []Hit    `json:"hits"`
	ApplicableLinters []Linter `json:"applicable_linters"`
}

// Keys is a keyed-fetch request (GET /memory/facts). At least one entity key
// must be set; multiple keys are ANDed. Type/AsOf/Valid/Limit are optional.
type Keys struct {
	Project string
	Issue   string
	PR      string
	Agent   string
	Run     string
	Thread  string
	Service string

	// Labels scopes the keyed fetch by one or more entity.labels.<k> dimensions
	// (ISI-8460 / c2), ANDed with the fixed keys. Each non-empty entry counts
	// toward the ≥1-key guard, so a fetch keyed solely on a label is valid.
	Labels map[string]string

	Type  string     // decision|outcome|observation|learning|context
	AsOf  *time.Time // point-in-time replay
	Valid string     // "current" (server default) | "all"
	Limit int
}

func (k Keys) query() (url.Values, error) {
	q := url.Values{}
	set := func(name, v string) {
		if s := strings.TrimSpace(v); s != "" {
			q.Set(name, s)
		}
	}
	set("entity.project", k.Project)
	set("entity.issue", k.Issue)
	set("entity.pr", k.PR)
	set("entity.agent", k.Agent)
	set("entity.run", k.Run)
	set("entity.thread", k.Thread)
	set("entity.service", k.Service)
	for lk, lv := range k.Labels {
		if name := strings.TrimSpace(lk); name != "" {
			set("entity.labels."+name, lv)
		}
	}
	if len(q) == 0 {
		return nil, &InputError{"fetch needs at least one entity key"}
	}
	set("type", k.Type)
	set("valid", k.Valid)
	if k.AsOf != nil {
		q.Set("as_of", k.AsOf.UTC().Format(time.RFC3339))
	}
	if k.Limit > 0 {
		q.Set("limit", strconv.Itoa(k.Limit))
	}
	return q, nil
}

// Query is a semantic-search request (POST /memory/search). The tenant floor is
// derived server-side from the token, never sent; Project/Issue/Agent/Type/
// Category are finer scope filters ANDed within it.
type Query struct {
	Query    string
	Project  string
	Issue    string
	Agent    string
	Type     string
	Category string
	// Labels scopes the search by one or more entity.labels.<k> dimensions
	// (ISI-8460 / c2), emitted into the request scope alongside the fixed keys.
	Labels map[string]string
	K      int
	Tiers  string // auto|fact|digest
	AsOf   *time.Time
}

func (q Query) body() map[string]any {
	scope := map[string]string{}
	set := func(name, v string) {
		if s := strings.TrimSpace(v); s != "" {
			scope[name] = s
		}
	}
	set("entity.project", q.Project)
	set("entity.issue", q.Issue)
	set("entity.agent", q.Agent)
	set("fact.type", q.Type)
	set("category", q.Category)
	for lk, lv := range q.Labels {
		if name := strings.TrimSpace(lk); name != "" {
			set("entity.labels."+name, lv)
		}
	}

	body := map[string]any{"query": q.Query}
	if len(scope) > 0 {
		body["scope"] = scope
	}
	if q.K > 0 {
		body["k"] = q.K
	}
	if s := strings.TrimSpace(q.Tiers); s != "" {
		body["tiers"] = s
	}
	if q.AsOf != nil {
		body["as_of"] = q.AsOf.UTC().Format(time.RFC3339)
	}
	return body
}

// StartNode is a traversal origin. ID is the composite node id
// "<tenant>|<dotted-kind>|<value>" (contract §3).
type StartNode struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// LabelNode builds a traversal origin keyed on an entity.labels.<key> dimension
// (ISI-8460 / c2). The server's start.kind wire form for a label node is
// "labels.<key>" (MemKeys ADR-0005 / ISI-8467: NodeKind::Label serializes as
// labels.<key>, and from_wire_kind parses by stripping the "labels." prefix) —
// NOT "entity.labels.<key>", which the server rejects as an invalid node kind.
// The server resolves it to the composite node id "<tenant>|labels.<key>|<value>".
func LabelNode(key, value string) StartNode {
	return StartNode{Kind: "labels." + strings.TrimSpace(key), ID: strings.TrimSpace(value)}
}

// TraverseRequest walks relationships from Start (POST /memory/graph/traverse).
type TraverseRequest struct {
	Start      StartNode `json:"start"`
	Edges      []string  `json:"edges,omitempty"`
	Direction  string    `json:"direction,omitempty"` // out|in|both
	Depth      int       `json:"depth,omitempty"`
	Hydrate    bool      `json:"hydrate,omitempty"`
	DeadlineMS int       `json:"deadline_ms,omitempty"`
}

// GraphEdge is one relationship returned by Traverse.
type GraphEdge struct {
	From     string `json:"from"`
	To       string `json:"to"`
	EdgeType string `json:"edge_type"`
}

// TraverseResult is the response to Traverse. Nodes are kept raw because their
// shape depends on the node kind and hydrate flag.
type TraverseResult struct {
	Nodes     []json.RawMessage `json:"nodes"`
	Edges     []GraphEdge       `json:"edges"`
	Cursor    string            `json:"cursor,omitempty"`
	Truncated bool              `json:"truncated"`
}
