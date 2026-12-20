// Package memkeys is a thin, best-effort HTTP client for the MemKeys memory
// server deployed on k8squad (namespace memkeys, svc memkeys.memkeys.svc:3000).
//
// Contract: docs/design/isi-8445-memkeys-networked-api-contract.md, canonical
// against MemKeys/memkeys docs/retrieval-contract.md + docs/architecture.md.
// Four operations map one-to-one to four endpoints:
//
//	Store(ctx, Envelope)      → POST /memory/facts
//	Fetch(ctx, Keys)          → GET  /memory/facts?entity.*=…
//	Search(ctx, Query)        → POST /memory/search
//	Traverse(ctx, Traverse…)  → POST /memory/graph/traverse
//
// Memory is augmentation, never the critical path. Every call uses a short
// timeout (DefaultTimeout) and the caller MUST log-and-continue on error — a
// MemKeys outage must never fail a content run. Errors surface the shared
// {code,retriable,detail} taxonomy as *APIError; Retriable(err) tells a caller
// whether a retry could help (it is a hint, not an internal retry loop — this
// client does not retry, so the best-effort budget stays bounded by the caller).
package memkeys

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Endpoint paths. Traverse is /memory/graph/traverse per the canonical
// retrieval-contract.md (the rev-2 summary's /memory/traverse was abbreviated).
const (
	pathFacts    = "/memory/facts"
	pathSearch   = "/memory/search"
	pathTraverse = "/memory/graph/traverse"
)

// DefaultTimeout bounds one call. Memory is best-effort, so it is deliberately
// short: a slow MemKeys must not stall a content run.
const DefaultTimeout = 2 * time.Second

const maxResponseBytes = 8 << 20

// Client talks to one MemKeys base URL with one token source.
type Client struct {
	baseURL string
	tokens  TokenSource
	http    *http.Client
	metrics *Metrics
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient supplies the transport (its Timeout is honored as-is).
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.http = hc
		}
	}
}

// WithTimeout overrides DefaultTimeout.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) { c.http = &http.Client{Timeout: d} }
}

// WithMetrics supplies the OTel instrument set. The default is DefaultMetrics()
// (global meter provider); a test passes an SDK-backed set to read counts back.
func WithMetrics(m *Metrics) Option {
	return func(c *Client) { c.metrics = m }
}

// NewClient builds a client for baseURL (e.g. "http://memkeys.memkeys.svc:3000")
// authenticated by tokens. tokens may be nil for an unauthenticated local
// server (tests); the live server rejects such calls with unauthenticated.
func NewClient(baseURL string, tokens TokenSource, opts ...Option) *Client {
	c := &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		tokens:  tokens,
		http:    &http.Client{Timeout: DefaultTimeout},
		metrics: DefaultMetrics(),
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Store pushes a raw fact envelope. Idempotent on repeat (StoreResult.Duplicate).
func (c *Client) Store(ctx context.Context, env Envelope) (*StoreResult, error) {
	if err := env.validate(); err != nil {
		return nil, err
	}
	var out StoreResult
	if err := c.do(ctx, opStore, http.MethodPost, pathFacts, nil, env, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Fetch is the deterministic keyed read: at least one entity key, ANDed.
func (c *Client) Fetch(ctx context.Context, keys Keys) (*FetchResult, error) {
	q, err := keys.query()
	if err != nil {
		return nil, err
	}
	var out FetchResult
	if err := c.do(ctx, opFetch, http.MethodGet, pathFacts, q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Search is the semantic read, bounded to the token's tenant floor. The server
// answers feature_disabled (CodeFeatureDisabled, HTTP 501) when the semantic
// module is off; a caller should degrade to Fetch.
func (c *Client) Search(ctx context.Context, query Query) (*SearchResult, error) {
	if strings.TrimSpace(query.Query) == "" {
		return nil, &InputError{"search needs a non-empty query"}
	}
	var out SearchResult
	if err := c.do(ctx, opSearch, http.MethodPost, pathSearch, nil, query.body(), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Traverse walks the graph from a start node.
func (c *Client) Traverse(ctx context.Context, req TraverseRequest) (*TraverseResult, error) {
	if strings.TrimSpace(req.Start.ID) == "" {
		return nil, &InputError{"traverse needs start.id"}
	}
	var out TraverseResult
	if err := c.do(ctx, opTraverse, http.MethodPost, pathTraverse, nil, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) do(ctx context.Context, op operation, method, path string, query url.Values, body, out any) (err error) {
	if c == nil || c.baseURL == "" {
		return &InputError{"client not configured (empty base URL)"}
	}

	// Observability (WS B6): time the whole client-observed call and record
	// latency + outcome once, success or failure. The guard above runs first so
	// a nil client can never reach c.metrics.
	start := time.Now()
	defer func() { c.metrics.record(ctx, op, time.Since(start).Seconds(), err) }()

	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("memkeys: encoding request: %w", err)
		}
		rdr = bytes.NewReader(b)
	}

	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return fmt.Errorf("memkeys: building request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if c.tokens != nil {
		tok, err := c.tokens.Token(ctx)
		if err != nil {
			return fmt.Errorf("memkeys: minting token: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("memkeys: calling %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("memkeys: reading response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseAPIError(resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("memkeys: decoding response: %w", err)
		}
	}
	return nil
}

// APIError is the shared {code,retriable,detail} error taxonomy, identical over
// HTTP and MCP. Status is the HTTP status (0 for MCP-shaped errors).
type APIError struct {
	Status    int    `json:"-"`
	Code      string `json:"code"`
	Retriable bool   `json:"retriable"`
	Detail    string `json:"detail"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("memkeys: %s (http %d, retriable=%t): %s", e.Code, e.Status, e.Retriable, e.Detail)
}

// Known error codes from the taxonomy.
const (
	CodeUnauthenticated = "unauthenticated"
	CodeForbidden       = "forbidden"
	CodeNotFound        = "not_found"
	CodeInvalid         = "invalid"
	CodeFeatureDisabled = "feature_disabled"
)

// InputError is a local, client-side validation failure (never retriable, never
// reaches the network).
type InputError struct{ msg string }

func (e *InputError) Error() string { return "memkeys: " + e.msg }

func parseAPIError(status int, raw []byte) error {
	ae := &APIError{Status: status}
	if err := json.Unmarshal(raw, ae); err != nil || ae.Code == "" {
		// Non-taxonomy body (proxy error page, etc.): keep the status, treat
		// 5xx as retriable.
		ae.Code = "unknown"
		ae.Detail = truncate(raw, 512)
		ae.Retriable = status >= 500
	}
	return ae
}

// Retriable reports whether err is worth retrying: an *APIError the server
// flagged retriable, or a transport-level failure (timeout, connection
// refused). Local *InputError is never retriable. For a best-effort caller that
// logs-and-continues, false means "give up now".
func Retriable(err error) bool {
	if err == nil {
		return false
	}
	var ie *InputError
	if errors.As(err, &ie) {
		return false
	}
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Retriable
	}
	return true // transport/encoding failure — a fresh attempt may succeed
}

func truncate(b []byte, n int) string {
	s := strings.TrimSpace(string(b))
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
