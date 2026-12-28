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

// UnmarshalJSON decodes the two wire shapes a keyed read can return into the one
// nested Go shape the package exposes, so every caller (sf.Fact.Subject,
// sf.Fact.Body, …) keeps working unchanged:
//
//   - FLAT — the live HTTP GET /memory/facts (op-1), verified against the
//     k8squad-test deployment (ISI-8627). The fact fields and the entity_* keys
//     are all TOP-LEVEL (id/fact_type/subject/body/confidence/event_time and
//     entity_project…entity_service), never nested under "fact"/"entity", and
//     body arrives as a JSON-ENCODED STRING (the stored body re-serialized).
//   - NESTED — {"fact":{…},"entity":{…}}, the older spelling still emitted by
//     test doubles and the historical read model.
//
// A top-level "fact" OBJECT means nested; a top-level "fact_type" means flat;
// anything else (e.g. a traverse node envelope carrying "kind"/"record") leaves
// the record zero-valued, preserving the fail-open "skip what we can't read as a
// fact" behaviour callers already rely on. Decoding flat into the plain struct
// tags was the ISI-8627 defect: sf.Fact stayed zero, so Resume/Recall never
// matched a subject and silently returned nothing.
func (sf *StoredFact) UnmarshalJSON(data []byte) error {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	if raw, ok := probe["fact"]; ok && isJSONObject(raw) {
		var nested struct {
			Fact       FactRecord        `json:"fact"`
			Entity     map[string]string `json:"entity"`
			Provenance map[string]any    `json:"provenance"`
		}
		if err := json.Unmarshal(data, &nested); err != nil {
			return err
		}
		nested.Fact.Body = normalizeBody(nested.Fact.Body)
		sf.Fact = nested.Fact
		sf.Entity = nested.Entity
		sf.Provenance = nested.Provenance
		return nil
	}
	if _, ok := probe["fact_type"]; !ok {
		// Not a fact we recognise (e.g. a hydrated traverse node). Leave the
		// record zero so sf.Fact.ID == "" and the caller skips it.
		return nil
	}
	var flat struct {
		ID         string          `json:"id"`
		FactType   string          `json:"fact_type"`
		Subject    string          `json:"subject"`
		Body       json.RawMessage `json:"body"`
		Confidence float64         `json:"confidence"`
		EventTime  time.Time       `json:"event_time"`

		EntityProject string `json:"entity_project"`
		EntityIssue   string `json:"entity_issue"`
		EntityPR      string `json:"entity_pr"`
		EntityAgent   string `json:"entity_agent"`
		EntityRun     string `json:"entity_run"`
		EntityThread  string `json:"entity_thread"`
		EntityService string `json:"entity_service"`
	}
	if err := json.Unmarshal(data, &flat); err != nil {
		return err
	}
	sf.Fact = FactRecord{
		ID:         flat.ID,
		Type:       flat.FactType,
		Subject:    flat.Subject,
		Body:       normalizeBody(flat.Body),
		Confidence: flat.Confidence,
		EventTime:  flat.EventTime,
	}
	sf.Entity = nonEmptyKeys(map[string]string{
		"project": flat.EntityProject,
		"issue":   flat.EntityIssue,
		"pr":      flat.EntityPR,
		"agent":   flat.EntityAgent,
		"run":     flat.EntityRun,
		"thread":  flat.EntityThread,
		"service": flat.EntityService,
	})
	sf.Provenance = nil
	return nil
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

// UnmarshalJSON decodes the two search-hit wire shapes into Hit. The live op-4
// response (§7.4, verified against the deployment) spreads the record across
// TOP-LEVEL DOTTED keys — "fact.id"/"fact.type"/"fact.subject"/"fact.body" with
// a nested "entity" map and a top-level "event_time" — alongside "score"/"via";
// body is a JSON-encoded string like the flat read. The legacy shape nests the
// whole fact under "fact". score/via are read the same way in both. (The plain
// struct tags matched only the legacy shape, so h.Fact was zero on the live
// wire — the ISI-8627 defect, mirrored for search.)
func (h *Hit) UnmarshalJSON(data []byte) error {
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	if raw, ok := probe["score"]; ok {
		_ = json.Unmarshal(raw, &h.Score)
	}
	if raw, ok := probe["via"]; ok {
		_ = json.Unmarshal(raw, &h.Via)
	}
	if raw, ok := probe["digest_scope"]; ok {
		_ = json.Unmarshal(raw, &h.DigestScope)
	}
	if raw, ok := probe["fact"]; ok && isJSONObject(raw) {
		// Legacy nested: the hit's fact is a full StoredFact object (which itself
		// decodes either wire shape via StoredFact.UnmarshalJSON).
		return json.Unmarshal(raw, &h.Fact)
	}
	var dotted struct {
		FactID    string            `json:"fact.id"`
		FactType  string            `json:"fact.type"`
		Subject   string            `json:"fact.subject"`
		Body      json.RawMessage   `json:"fact.body"`
		EventTime time.Time         `json:"event_time"`
		Entity    map[string]string `json:"entity"`
	}
	if err := json.Unmarshal(data, &dotted); err != nil {
		return err
	}
	h.Fact = StoredFact{
		Fact: FactRecord{
			ID:        dotted.FactID,
			Type:      dotted.FactType,
			Subject:   dotted.Subject,
			Body:      normalizeBody(dotted.Body),
			EventTime: dotted.EventTime,
		},
		Entity: dotted.Entity,
	}
	return nil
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

// normalizeBody recovers a fact body's inner value. On a read the MemKeys HTTP
// server returns the body as a JSON-ENCODED STRING — the stored body
// re-serialized — so a structured body comes back as `"{\"step\":3}"` and a
// plain-text body as `"scan"`. This unwraps exactly one layer of string
// encoding WHEN the unwrapped text is itself valid JSON (so a caller decodes a
// structured body losslessly), and otherwise returns the value untouched: a
// natural-language body stays a JSON string, and a body already delivered as a
// JSON value (the legacy test-double shape) passes straight through.
func normalizeBody(raw json.RawMessage) json.RawMessage {
	raw = cloneRaw(raw)
	if len(raw) == 0 || raw[0] != '"' {
		return raw
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return raw
	}
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	return raw
}

// cloneRaw copies a json.RawMessage so the decoded body does not alias the
// decoder's input buffer (RawMessage is a sub-slice of the bytes passed in).
func cloneRaw(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return nil
	}
	out := make(json.RawMessage, len(raw))
	copy(out, raw)
	return out
}

// isJSONObject reports whether raw is a (non-null) JSON object — the test that
// distinguishes a nested "fact":{…} envelope from a flat "fact_type" field.
func isJSONObject(raw json.RawMessage) bool {
	for _, b := range raw {
		switch b {
		case ' ', '\t', '\n', '\r':
			continue
		case '{':
			return true
		default:
			return false
		}
	}
	return false
}

// nonEmptyKeys drops empty values so resolved-entity maps carry only keys the
// server actually set (matching the nested shape's omit-empty convention).
func nonEmptyKeys(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		if strings.TrimSpace(v) != "" {
			out[k] = v
		}
	}
	return out
}
