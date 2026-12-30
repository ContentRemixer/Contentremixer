package githubapp

import (
	"context"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
)

// PersonaOwnerResolver resolves a DevRelPersona name to its owner subject
// (ISI-8689 Gap A). It is the webhook's seam onto the live persona CR: a route
// bound to a persona becomes a DevRel-scoped run only when this returns the
// persona's owner, and every degrade returns ("", false) so the run stays
// platform-owned (same-repo), exactly as an unbound route does.
//
// Keeping it an interface lets the delivery handler be unit-tested without a
// live CR, and mirrors InstallationTokenSource in this package.
type PersonaOwnerResolver interface {
	// OwnerSubject returns the owner subject of personaName and true, or
	// ("", false) on any degrade (missing/unreadable CR, empty owner).
	OwnerSubject(ctx context.Context, personaName string) (string, bool)
}

// CRPersonaOwnerResolver reads the DevRelPersona by name within Namespace off
// the operator's cached client and returns spec.owner.subject. It mirrors the
// persona namespace resolution the writer conditioner and RouteResolver use;
// the run carries the persona name, not its namespace. An empty owner subject
// is treated as a degrade (false): a persona with no owner cannot scope a run.
type CRPersonaOwnerResolver struct {
	// Reader is the cached controller-runtime client. Required.
	Reader client.Reader
	// Namespace is where DevRelPersona CRs live. Required.
	Namespace string
}

// OwnerSubject implements PersonaOwnerResolver.
func (r *CRPersonaOwnerResolver) OwnerSubject(ctx context.Context, personaName string) (string, bool) {
	if r == nil || r.Reader == nil || strings.TrimSpace(r.Namespace) == "" {
		return "", false
	}
	name := strings.TrimSpace(personaName)
	if name == "" {
		return "", false
	}
	var cr contentremixerv1alpha1.DevRelPersona
	if err := r.Reader.Get(ctx, client.ObjectKey{Namespace: r.Namespace, Name: name}, &cr); err != nil {
		return "", false
	}
	subject := strings.TrimSpace(cr.Spec.Owner.Subject)
	if subject == "" {
		return "", false
	}
	return subject, true
}
