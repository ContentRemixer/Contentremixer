package githubapp

import (
	"context"
	"net/http"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
)

// fakeOwnerResolver stands in for a live DevRelPersona lookup so the webhook
// stamping logic is tested without a CR (CRPersonaOwnerResolver has its own
// unit test).
type fakeOwnerResolver struct {
	sub        string
	ok         bool
	gotPersona string
}

func (f *fakeOwnerResolver) OwnerSubject(_ context.Context, persona string) (string, bool) {
	f.gotPersona = persona
	return f.sub, f.ok
}

// devrelServer builds a Server governing a repo with one platform-owned route
// (recycle:blog) and one persona-bound route (recycle:blog-devrel → persona
// "devrel-isitobservable"). s.runs is wired to an unstarted queue so the test
// reads the enqueued RouteRequest straight off the channel.
func devrelServer(t *testing.T, resolver PersonaOwnerResolver) *Server {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := contentremixerv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	repo := &contentremixerv1alpha1.ReferenceRepo{
		ObjectMeta: metav1.ObjectMeta{Name: "mixer-data", Namespace: testNS},
		Spec: contentremixerv1alpha1.ReferenceRepoSpec{
			Repo:             "ContentRemixer/ContentMixer-Data",
			WebhookSecretRef: contentremixerv1alpha1.SecretKeyRef{Name: "github-webhook", Key: "hmac"},
			TokenRef:         &contentremixerv1alpha1.SecretKeyRef{Name: "github-pat", Key: "token"},
			LabelRoutes: []contentremixerv1alpha1.LabelRoute{
				{Label: "recycle:blog", InputFormat: "auto", OutputFormat: "blog"},
				{Label: "recycle:blog-devrel", InputFormat: "auto", OutputFormat: "blog", Persona: "devrel-isitobservable"},
			},
		},
	}
	secrets := []*corev1.Secret{
		{ObjectMeta: metav1.ObjectMeta{Name: "github-webhook", Namespace: testNS}, Data: map[string][]byte{"hmac": []byte(testSecret)}},
		{ObjectMeta: metav1.ObjectMeta{Name: "github-pat", Namespace: testNS}, Data: map[string][]byte{"token": []byte(testPAT)}},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(repo, secrets[0], secrets[1]).Build()
	s := &Server{Client: cl, Poster: &recordingPoster{}, Personas: resolver}
	s.runs = newRunQueue(nil) // worker unstarted: the test drains s.runs.ch itself.
	return s
}

// drain reads exactly one enqueued RouteRequest, failing if none was enqueued.
func drain(t *testing.T, s *Server) RouteRequest {
	t.Helper()
	select {
	case req := <-s.runs.ch:
		return req
	default:
		t.Fatal("no RouteRequest was enqueued")
		return RouteRequest{}
	}
}

func deliver(t *testing.T, s *Server, label string) *Server {
	t.Helper()
	body := []byte(`{"action":"labeled","issue":{"number":42,"labels":[{"name":"` + label + `"}]},"repository":{"full_name":"ContentRemixer/ContentMixer-Data"}}`)
	rec := post(t, s, "issues", sign(body, testSecret), body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	return s
}

// TestDevRelScopedRouteStampsOwnerPersona proves ISI-8689 Gap A: a persona-bound
// label resolves the persona's owner and carries both onto the enqueued
// RouteRequest (which recycleRunner then injects into the WorkOrder MemoryRef),
// while a platform-owned label is byte-for-byte unchanged (empty owner/persona).
func TestDevRelScopedRouteStampsOwnerPersona(t *testing.T) {
	resolver := &fakeOwnerResolver{sub: "henrik", ok: true}
	s := devrelServer(t, resolver)

	req := drain(t, deliver(t, s, "recycle:blog-devrel"))
	if req.OwnerSubject != "henrik" || req.PersonaName != "devrel-isitobservable" {
		t.Errorf("DevRel-scoped req = (owner=%q, persona=%q), want (henrik, devrel-isitobservable)", req.OwnerSubject, req.PersonaName)
	}
	if resolver.gotPersona != "devrel-isitobservable" {
		t.Errorf("resolver asked for persona %q, want devrel-isitobservable", resolver.gotPersona)
	}
}

func TestPlatformOwnedRouteStaysUnscoped(t *testing.T) {
	// A route with no persona binding must never touch the resolver and must
	// enqueue empty owner/persona (recycle:blog byte-for-byte).
	resolver := &fakeOwnerResolver{sub: "henrik", ok: true}
	s := devrelServer(t, resolver)

	req := drain(t, deliver(t, s, "recycle:blog"))
	if req.OwnerSubject != "" || req.PersonaName != "" {
		t.Errorf("platform-owned req = (owner=%q, persona=%q), want both empty", req.OwnerSubject, req.PersonaName)
	}
	if resolver.gotPersona != "" {
		t.Errorf("resolver was consulted (%q) for a platform-owned route", resolver.gotPersona)
	}
}

func TestDevRelRouteDegradesWhenPersonaUnresolved(t *testing.T) {
	// Resolver returns false (missing/unreadable persona): the run must degrade
	// to platform-owned rather than enqueue a half-scoped request.
	s := devrelServer(t, &fakeOwnerResolver{ok: false})
	req := drain(t, deliver(t, s, "recycle:blog-devrel"))
	if req.OwnerSubject != "" || req.PersonaName != "" {
		t.Errorf("degraded req = (owner=%q, persona=%q), want both empty", req.OwnerSubject, req.PersonaName)
	}
}

func TestDevRelRouteUnscopedWhenResolverNil(t *testing.T) {
	// No resolver wired at all (no persona namespace): persona-bound routes
	// still run, just platform-owned.
	s := devrelServer(t, nil)
	req := drain(t, deliver(t, s, "recycle:blog-devrel"))
	if req.OwnerSubject != "" || req.PersonaName != "" {
		t.Errorf("req with nil resolver = (owner=%q, persona=%q), want both empty", req.OwnerSubject, req.PersonaName)
	}
}
