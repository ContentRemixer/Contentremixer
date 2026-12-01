package persona

import (
	"context"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
)

// RouteResolver resolves per-DevRel delivery routes (ISI-8059) from the live
// DevRelPersona CR. Like CRPersonaProvider it reads the persona by name within
// Namespace off the operator's cached reader and enforces the owner tenancy
// guard — a run only ever resolves routes from the persona its owner owns.
//
// It is the operator-side implementation of pr.RouteResolver. Every degrade
// path (no reader/namespace, no persona name, missing/unreadable CR, cross-owner
// mismatch, or no matching source) returns the zero route and false, so the
// recycle terminus falls back to same-repo exactly as an unmatched source does.
// Resolution NEVER fails closed (ISI-8059 constraint).
//
// Phase-1 recycle runs are platform-owned (empty owner/persona), so in practice
// this resolver returns false and the terminus keeps destination = source; it
// only ever stamps a cross-repo destination for a DevRel-scoped run whose
// persona configures a matching route.
type RouteResolver struct {
	// Reader is the cached controller-runtime client. Required.
	Reader client.Reader
	// Namespace is where DevRelPersona CRs live. Required — the run carries the
	// persona name, not its namespace (mirrors CRPersonaProvider).
	Namespace string
}

// ResolveRoute looks up personaName in Namespace, verifies the persona is owned
// by ownerSubject, and returns its delivery route for sourceRepo. The bool is
// false on any degrade (see the type doc) so the caller falls back to same-repo.
func (r *RouteResolver) ResolveRoute(ctx context.Context, ownerSubject, personaName, sourceRepo string) (contentremixerv1alpha1.DeliveryRoute, bool) {
	if r == nil || r.Reader == nil || strings.TrimSpace(r.Namespace) == "" {
		return contentremixerv1alpha1.DeliveryRoute{}, false
	}
	name := strings.TrimSpace(personaName)
	if name == "" {
		return contentremixerv1alpha1.DeliveryRoute{}, false
	}

	var cr contentremixerv1alpha1.DevRelPersona
	if err := r.Reader.Get(ctx, client.ObjectKey{Namespace: r.Namespace, Name: name}, &cr); err != nil {
		return contentremixerv1alpha1.DeliveryRoute{}, false
	}
	// Tenancy guard (mirrors CRPersonaProvider.Lookup): only resolve routes from
	// the persona the run owner owns, so a wrong (owner, persona) pairing can
	// never redirect another DevRel's content to the wrong repo.
	if strings.TrimSpace(cr.Spec.Owner.Subject) != strings.TrimSpace(ownerSubject) {
		return contentremixerv1alpha1.DeliveryRoute{}, false
	}
	return cr.Spec.ResolveDeliveryRoute(sourceRepo)
}
