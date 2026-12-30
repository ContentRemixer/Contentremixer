package githubapp

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
)

func TestCRPersonaOwnerResolver(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := contentremixerv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	persona := &contentremixerv1alpha1.DevRelPersona{
		ObjectMeta: metav1.ObjectMeta{Name: "devrel-isitobservable", Namespace: testNS},
		Spec:       contentremixerv1alpha1.DevRelPersonaSpec{Owner: contentremixerv1alpha1.OwnerRef{Subject: "henrik"}},
	}
	ownerless := &contentremixerv1alpha1.DevRelPersona{
		ObjectMeta: metav1.ObjectMeta{Name: "no-owner", Namespace: testNS},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(persona, ownerless).Build()
	r := &CRPersonaOwnerResolver{Reader: cl, Namespace: testNS}

	if sub, ok := r.OwnerSubject(context.Background(), "devrel-isitobservable"); !ok || sub != "henrik" {
		t.Errorf("OwnerSubject(known) = (%q,%v), want (henrik,true)", sub, ok)
	}
	// Every degrade returns ("", false) so the webhook keeps the run platform-owned.
	for _, tc := range []struct {
		name     string
		resolver *CRPersonaOwnerResolver
		persona  string
	}{
		{"missing persona", r, "nope"},
		{"empty name", r, "  "},
		{"owner-less persona", r, "no-owner"},
		{"no namespace", &CRPersonaOwnerResolver{Reader: cl}, "devrel-isitobservable"},
		{"no reader", &CRPersonaOwnerResolver{Namespace: testNS}, "devrel-isitobservable"},
	} {
		if sub, ok := tc.resolver.OwnerSubject(context.Background(), tc.persona); ok || sub != "" {
			t.Errorf("%s: OwnerSubject = (%q,%v), want (\"\",false)", tc.name, sub, ok)
		}
	}
	var nilResolver *CRPersonaOwnerResolver
	if _, ok := nilResolver.OwnerSubject(context.Background(), "x"); ok {
		t.Error("nil resolver should degrade, not panic")
	}
}
