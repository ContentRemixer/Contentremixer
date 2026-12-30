package main

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch"
	"github.com/ContentRemixer/Contentremixer/app/internal/githubapp"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/persona"
)

// captureStrategy records the WorkOrder it is dispatched instead of running it.
type captureStrategy struct{ wo dispatch.WorkOrder }

func (c *captureStrategy) Runtime() dispatch.Runtime { return dispatch.RuntimeInline }
func (c *captureStrategy) Run(_ context.Context, wo dispatch.WorkOrder) error {
	c.wo = wo
	return nil
}

// TestRecycleRunnerScopesDevRelWorkOrder is the ISI-8689 acceptance: a
// DevRel-scoped RouteRequest (owner+persona resolved by the webhook) is injected
// into the WorkOrder MemoryRef, and that owner/persona, fed to the live
// RouteResolver with the ContentMixer-Data source, resolves the cross-repo
// isitobservable-website destination at blog/{slug}/index.md — the inputs the
// (already-proven) deposit terminus stamps onto the draft.
func TestRecycleRunnerScopesDevRelWorkOrder(t *testing.T) {
	cap := &captureStrategy{}
	runner := recycleRunner{dispatcher: dispatch.New(map[string]dispatch.Strategy{
		contentremixerv1alpha1.ActorTemplateContent: cap,
	})}

	const source = "ContentRemixer/ContentMixer-Data"
	req := githubapp.RouteRequest{
		Repo:         source,
		IssueNumber:  42,
		Route:        githubapp.Route{OutputFormat: "blog", ActorTemplate: contentremixerv1alpha1.ActorTemplateContent},
		OwnerSubject: "henrik",
		PersonaName:  "devrel-isitobservable",
	}
	if err := runner.RunRoute(context.Background(), req); err != nil {
		t.Fatalf("RunRoute: %v", err)
	}
	if cap.wo.MemoryRef.Owner.Subject != "henrik" || cap.wo.MemoryRef.Persona != "devrel-isitobservable" {
		t.Fatalf("WorkOrder MemoryRef = %+v, want owner=henrik persona=devrel-isitobservable", cap.wo.MemoryRef)
	}

	// The resolved owner/persona drive the cross-repo destination the terminus
	// deposits. Resolve against the live persona CR to prove the whole chain.
	scheme := runtime.NewScheme()
	if err := contentremixerv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	personaCR := &contentremixerv1alpha1.DevRelPersona{
		ObjectMeta: metav1.ObjectMeta{Name: "devrel-isitobservable", Namespace: "contentremixer"},
		Spec: contentremixerv1alpha1.DevRelPersonaSpec{
			Owner: contentremixerv1alpha1.OwnerRef{Subject: "henrik"},
			DeliveryRoutes: []contentremixerv1alpha1.DeliveryRoute{{
				SourceRepo:      source,
				DestinationRepo: "isItObservable/isitobservable-website",
				PathTemplate:    "blog/{slug}/index.md",
			}},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(personaCR).Build()
	resolver := &persona.RouteResolver{Reader: cl, Namespace: "contentremixer"}

	route, ok := resolver.ResolveRoute(context.Background(),
		cap.wo.MemoryRef.Owner.Subject, cap.wo.MemoryRef.Persona, cap.wo.Repo)
	if !ok {
		t.Fatal("ResolveRoute did not match: DevRel-scoped run fell back to same-repo")
	}
	if route.DestinationRepo != "isItObservable/isitobservable-website" {
		t.Errorf("DestinationRepo = %q, want isItObservable/isitobservable-website", route.DestinationRepo)
	}
	if route.PathTemplate != "blog/{slug}/index.md" {
		t.Errorf("PathTemplate = %q, want blog/{slug}/index.md", route.PathTemplate)
	}
}

// TestRecycleRunnerPlatformOwnedUnchanged proves the platform-owned path is
// byte-for-byte: an unscoped RouteRequest yields the zero MemoryRef the pre-seam
// recycleRunner produced (recycle:blog unchanged).
func TestRecycleRunnerPlatformOwnedUnchanged(t *testing.T) {
	cap := &captureStrategy{}
	runner := recycleRunner{dispatcher: dispatch.New(map[string]dispatch.Strategy{
		contentremixerv1alpha1.ActorTemplateContent: cap,
	})}
	req := githubapp.RouteRequest{
		Repo:        "ContentRemixer/ContentMixer-Data",
		IssueNumber: 1,
		Route:       githubapp.Route{OutputFormat: "blog", ActorTemplate: contentremixerv1alpha1.ActorTemplateContent},
	}
	if err := runner.RunRoute(context.Background(), req); err != nil {
		t.Fatalf("RunRoute: %v", err)
	}
	if (cap.wo.MemoryRef != dispatch.MemoryRef{}) {
		t.Errorf("platform-owned MemoryRef = %+v, want zero", cap.wo.MemoryRef)
	}
}
