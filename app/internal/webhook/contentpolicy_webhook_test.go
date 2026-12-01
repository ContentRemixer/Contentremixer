package webhook

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
)

func newContentPolicy(name, namespace string) *contentremixerv1alpha1.ContentPolicy {
	return &contentremixerv1alpha1.ContentPolicy{
		TypeMeta: metav1.TypeMeta{APIVersion: "contentremixer.io/v1alpha1", Kind: "ContentPolicy"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			UID:       types.UID("uid-" + name),
		},
		Spec: contentremixerv1alpha1.ContentPolicySpec{
			Scrub: contentremixerv1alpha1.ScrubPolicySpec{
				InternalHostnameAllowlist: []string{"svc.cluster.local"},
			},
		},
	}
}

func contentPolicyValidator(objs ...client.Object) *ContentPolicyCustomValidator {
	scheme := runtime.NewScheme()
	if err := contentremixerv1alpha1.AddToScheme(scheme); err != nil {
		panic(err)
	}
	return &ContentPolicyCustomValidator{
		Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build(),
	}
}

func TestContentPolicyValidateCreateFirstOK(t *testing.T) {
	v := contentPolicyValidator()
	cp := newContentPolicy("default", "contentremixer")
	if _, err := v.ValidateCreate(context.Background(), cp); err != nil {
		t.Fatalf("expected first ContentPolicy create to pass, got %v", err)
	}
}

func TestContentPolicyValidateCreateSecondRejected(t *testing.T) {
	existing := newContentPolicy("default", "contentremixer")
	v := contentPolicyValidator(existing)
	second := newContentPolicy("extra", "contentremixer")
	_, err := v.ValidateCreate(context.Background(), second)
	if err == nil {
		t.Fatal("expected a second ContentPolicy in the namespace to be rejected")
	}
	if !strings.Contains(err.Error(), "default") || !strings.Contains(err.Error(), "singleton") {
		t.Fatalf("expected singleton error naming the existing policy, got %v", err)
	}
}

func TestContentPolicyValidateCreateSecondOtherNamespaceOK(t *testing.T) {
	existing := newContentPolicy("default", "other-ns")
	v := contentPolicyValidator(existing)
	cp := newContentPolicy("default", "contentremixer")
	if _, err := v.ValidateCreate(context.Background(), cp); err != nil {
		t.Fatalf("singleton is per-namespace; a CR in another namespace must not block, got %v", err)
	}
}

func TestContentPolicyValidateUpdateSelfOK(t *testing.T) {
	existing := newContentPolicy("default", "contentremixer")
	v := contentPolicyValidator(existing)
	updated := newContentPolicy("default", "contentremixer")
	updated.UID = existing.UID
	updated.Spec.Description = "tuned"
	if _, err := v.ValidateUpdate(context.Background(), existing, updated); err != nil {
		t.Fatalf("expected self-update of the sole ContentPolicy to pass, got %v", err)
	}
}

func TestContentPolicyValidateDeleteNoOp(t *testing.T) {
	v := contentPolicyValidator()
	if _, err := v.ValidateDelete(context.Background(), nil); err != nil {
		t.Fatalf("expected delete to be a no-op, got %v", err)
	}
}
