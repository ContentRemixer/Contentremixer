package approve

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ContentRemixer/Contentremixer/app/githubapp/appauth"
)

// tokenMinter is the minimal surface routingPublisher needs from
// *appauth.Minter, kept as an interface so the router is unit-testable without
// RSA signing or a live /app/installations call.
type tokenMinter interface {
	InstallationToken(ctx context.Context, installationID int64) (string, error)
}

// routingPublisher picks the GitHub App installation credential by the
// DESTINATION repo owner, so a draft targeting isItObservable/isitobservable-website
// opens its PR under the isItObservable install (198953779), not the
// ContentRemixer-org install (188677949) (ISI-8691/ISI-8690).
//
// approve.Publisher is already repo-parameterized — Publish/CommentIssue/CreateIssue
// all take the destination owner/name — so DraftGate does NOT change. This just
// resolves the right token per call and delegates to a per-request
// GitHubPublisher. It reuses appauth.Minter (the same exchange live in the
// operator) rather than reimplementing JWT/token minting; the installation
// token is a drop-in Bearer for GitHubPublisher exactly like a PAT.
type routingPublisher struct {
	minter   tokenMinter
	installs map[string]int64 // lower-cased owner → installation id
	apiURL   string           // GitHub REST base; empty → public GitHub
	http     *http.Client
}

// NewRoutingPublisher builds a per-owner routing publisher. installs maps the
// repo owner (case-insensitive) to the GitHub App installation id that can
// write to that owner's repos. apiURL may be empty for public GitHub.
func NewRoutingPublisher(minter *appauth.Minter, installs map[string]int64, apiURL string) *routingPublisher {
	norm := make(map[string]int64, len(installs))
	for owner, id := range installs {
		norm[strings.ToLower(strings.TrimSpace(owner))] = id
	}
	return &routingPublisher{
		minter:   minter,
		installs: norm,
		apiURL:   apiURL,
		http:     &http.Client{Timeout: 30 * time.Second},
	}
}

var _ Publisher = (*routingPublisher)(nil)

// delegate mints an installation token for repo's owner and returns a
// GitHubPublisher bound to it. It fails CLOSED (wrapping ErrInvalid) on a
// malformed repo or an owner with no configured installation, so an unroutable
// destination surfaces as a 400 rather than a publish attempt with the wrong
// org's credential.
func (r *routingPublisher) delegate(ctx context.Context, repo string) (*GitHubPublisher, error) {
	owner, name, ok := strings.Cut(repo, "/")
	owner = strings.TrimSpace(owner)
	if !ok || owner == "" || strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("publish: repo %q must be owner/name: %w", repo, ErrInvalid)
	}
	id, ok := r.installs[strings.ToLower(owner)]
	if !ok {
		return nil, fmt.Errorf("publish: no GitHub App installation configured for owner %q: %w", owner, ErrInvalid)
	}
	tok, err := r.minter.InstallationToken(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("publish: minting installation token for owner %q (install %d): %w", owner, id, err)
	}
	return &GitHubPublisher{Token: tok, APIURL: r.apiURL, HTTP: r.http}, nil
}

func (r *routingPublisher) Publish(ctx context.Context, repo string, in PublishInput) (PublishResult, error) {
	g, err := r.delegate(ctx, repo)
	if err != nil {
		return PublishResult{}, err
	}
	return g.Publish(ctx, repo, in)
}

func (r *routingPublisher) CommentIssue(ctx context.Context, repo string, issue int, body string) (string, error) {
	g, err := r.delegate(ctx, repo)
	if err != nil {
		return "", err
	}
	return g.CommentIssue(ctx, repo, issue, body)
}

func (r *routingPublisher) CreateIssue(ctx context.Context, repo, title, body string, labels []string) (string, error) {
	g, err := r.delegate(ctx, repo)
	if err != nil {
		return "", err
	}
	return g.CreateIssue(ctx, repo, title, body, labels)
}

// ParseInstallMap parses the BOOTH_GITHUB_INSTALL_MAP env value — a
// comma-separated list of owner=installationID pairs, e.g.
// "ContentRemixer=188677949,isItObservable=198953779" — into an owner→id map.
// Empty input yields an empty map (no error); a malformed pair or non-numeric
// id is an error so a typo fails loudly at wiring time rather than silently
// routing to the wrong (or no) installation.
func ParseInstallMap(s string) (map[string]int64, error) {
	out := map[string]int64{}
	for _, pair := range strings.Split(s, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		owner, idStr, ok := strings.Cut(pair, "=")
		owner = strings.TrimSpace(owner)
		idStr = strings.TrimSpace(idStr)
		if !ok || owner == "" || idStr == "" {
			return nil, fmt.Errorf("approve: install map entry %q must be owner=installationID", pair)
		}
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("approve: install map entry %q has non-numeric id: %w", pair, err)
		}
		out[owner] = id
	}
	return out, nil
}
