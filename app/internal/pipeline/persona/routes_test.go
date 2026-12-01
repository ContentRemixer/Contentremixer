package persona

import (
	"context"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
)

// personaWithRoutes builds a persona CR owned by owner with the given routes,
// reusing the provider_test scheme/namespace fixtures.
func personaWithRoutes(name, owner string, routes ...contentremixerv1alpha1.DeliveryRoute) *contentremixerv1alpha1.DevRelPersona {
	cr := newPersonaCR(name, owner, "", false)
	cr.Spec.DeliveryRoutes = routes
	return cr
}

// TestRouteResolver_Match proves the operator-side resolver returns the owning
// persona's route for a matching source repo (ISI-8059).
func TestRouteResolver_Match(t *testing.T) {
	cr := personaWithRoutes("henrik-otel", "henrik",
		contentremixerv1alpha1.DeliveryRoute{SourceRepo: "org/E", DestinationRepo: "org/B"},
		contentremixerv1alpha1.DeliveryRoute{SourceRepo: "org/A", DestinationRepo: "org/B", PathTemplate: "blog/{slug}/index.md"},
	)
	cl := fake.NewClientBuilder().WithScheme(personaScheme(t)).WithObjects(cr).Build()
	r := &RouteResolver{Reader: cl, Namespace: "contentremixer"}

	route, ok := r.ResolveRoute(context.Background(), "henrik", "henrik-otel", "org/A")
	if !ok {
		t.Fatal("expected a route match")
	}
	if route.DestinationRepo != "org/B" || route.PathTemplate != "blog/{slug}/index.md" {
		t.Fatalf("route = %+v, want dest org/B path blog/{slug}/index.md", route)
	}
}

// TestRouteResolver_DegradePaths proves every failure mode falls back (ok=false)
// rather than failing closed: unmatched source, cross-owner persona, missing CR,
// empty persona name, and an unconfigured resolver (no reader/namespace).
func TestRouteResolver_DegradePaths(t *testing.T) {
	cr := personaWithRoutes("henrik-otel", "henrik",
		contentremixerv1alpha1.DeliveryRoute{SourceRepo: "org/A", DestinationRepo: "org/B"})
	cl := fake.NewClientBuilder().WithScheme(personaScheme(t)).WithObjects(cr).Build()

	cases := []struct {
		name                       string
		resolver                   *RouteResolver
		owner, persona, source     string
	}{
		{"unmatched source", &RouteResolver{Reader: cl, Namespace: "contentremixer"}, "henrik", "henrik-otel", "org/Z"},
		{"cross-owner refused", &RouteResolver{Reader: cl, Namespace: "contentremixer"}, "someone-else", "henrik-otel", "org/A"},
		{"missing CR", &RouteResolver{Reader: cl, Namespace: "contentremixer"}, "henrik", "ghost", "org/A"},
		{"empty persona name", &RouteResolver{Reader: cl, Namespace: "contentremixer"}, "henrik", "", "org/A"},
		{"no namespace", &RouteResolver{Reader: cl, Namespace: ""}, "henrik", "henrik-otel", "org/A"},
		{"nil reader", &RouteResolver{Reader: nil, Namespace: "contentremixer"}, "henrik", "henrik-otel", "org/A"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := tc.resolver.ResolveRoute(context.Background(), tc.owner, tc.persona, tc.source); ok {
				t.Fatalf("%s: expected fallback (ok=false), got a route", tc.name)
			}
		})
	}

	// A nil resolver must also degrade, not panic.
	var nilResolver *RouteResolver
	if _, ok := nilResolver.ResolveRoute(context.Background(), "henrik", "henrik-otel", "org/A"); ok {
		t.Fatal("nil resolver should return ok=false")
	}
}
