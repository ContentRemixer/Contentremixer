// Package contentpolicy resolves the live scrub policy from ContentPolicy CRs
// (ISI-8051). It is a thin adapter that keeps the pure checker package free of
// any controller-runtime/k8s dependency: checker defines the ScrubPolicy value
// and the PolicyResolver interface; this package reads the CR and maps it.
//
// Wiring mirrors writer.ContentStyleResolver: ContentPolicy is GLOBAL (one
// policy shared across reference repos), living in the operator's namespace,
// read through the manager's cached client (no extra watches). A missing CR, an
// empty namespace, or a read error returns the built-in checker.DefaultScrubPolicy
// so the gate stays live with safe defaults (never an error — the checker treats
// a resolver error as "use the static policy", design §4).
package contentpolicy

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/checker"
)

// Resolver reads the global ContentPolicy CR and maps it to a checker.ScrubPolicy.
type Resolver struct {
	// Reader lists ContentPolicy CRs. Required.
	Reader client.Reader
	// Namespace is where the ContentPolicy CRs live. Required.
	Namespace string
}

var _ checker.PolicyResolver = (*Resolver)(nil)

// Resolve lists ContentPolicies in the resolver namespace and maps the chosen
// one to a checker.ScrubPolicy. The validating webhook (follow-up) will enforce
// a single CR; until then a multi-match resolves deterministically by name, and
// no CR / unwired reader degrades to checker.DefaultScrubPolicy(). A read error
// is returned so the checker falls back to its static policy and logs nothing on
// the hot path (the gate stays live either way).
func (r *Resolver) Resolve(ctx context.Context) (checker.ScrubPolicy, error) {
	if r == nil || r.Reader == nil {
		return checker.DefaultScrubPolicy(), nil
	}
	ns := strings.TrimSpace(r.Namespace)
	if ns == "" {
		return checker.DefaultScrubPolicy(), nil
	}
	var list contentremixerv1alpha1.ContentPolicyList
	if err := r.Reader.List(ctx, &list, client.InNamespace(ns)); err != nil {
		return checker.DefaultScrubPolicy(), fmt.Errorf("listing ContentPolicies in %s: %w", ns, err)
	}
	if len(list.Items) == 0 {
		return checker.DefaultScrubPolicy(), nil
	}
	items := list.Items
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return mapSpec(items[0].Spec.Scrub), nil
}

// mapSpec converts the CRD scrub block into the checker's internal policy.
func mapSpec(s contentremixerv1alpha1.ScrubPolicySpec) checker.ScrubPolicy {
	pol := checker.ScrubPolicy{
		InternalHostnameAllowlist: append([]string(nil), s.InternalHostnameAllowlist...),
		SecretPlaceholderPatterns: append([]string(nil), s.SecretPlaceholderPatterns...),
	}
	if len(s.SeverityOverrides) > 0 {
		pol.SeverityOverrides = make(map[string]string, len(s.SeverityOverrides))
		for _, o := range s.SeverityOverrides {
			rule := strings.TrimSpace(o.Rule)
			if rule == "" {
				continue
			}
			pol.SeverityOverrides[rule] = strings.TrimSpace(o.Severity)
		}
	}
	return pol
}
