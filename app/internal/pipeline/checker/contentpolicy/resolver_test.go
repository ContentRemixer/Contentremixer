package contentpolicy

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/checker"
)

const ns = "policytest"

func fakeReader(objs ...client.Object) client.Reader {
	scheme := runtime.NewScheme()
	if err := contentremixerv1alpha1.AddToScheme(scheme); err != nil {
		panic(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
}

func cp(name string, spec contentremixerv1alpha1.ScrubPolicySpec) *contentremixerv1alpha1.ContentPolicy {
	return &contentremixerv1alpha1.ContentPolicy{
		TypeMeta:   metav1.TypeMeta{APIVersion: "contentremixer.io/v1alpha1", Kind: "ContentPolicy"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       contentremixerv1alpha1.ContentPolicySpec{Scrub: spec},
	}
}

// TestNoCRDegradesToDefault proves an unwired reader / empty namespace / no CR
// all yield the built-in default policy (and no error).
func TestNoCRDegradesToDefault(t *testing.T) {
	for _, r := range []*Resolver{
		nil,
		{Reader: nil, Namespace: ns},
		{Reader: fakeReader(), Namespace: ""},
		{Reader: fakeReader(), Namespace: ns}, // no CR present
	} {
		got, err := r.Resolve(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := checker.DefaultScrubPolicy()
		if len(got.InternalHostnameAllowlist) != len(want.InternalHostnameAllowlist) {
			t.Fatalf("expected default policy, got %+v", got)
		}
	}
}

// TestCRMapsToPolicy proves the CR spec maps field-for-field into the checker
// policy, including the severity-override list → map conversion.
func TestCRMapsToPolicy(t *testing.T) {
	r := &Resolver{Reader: fakeReader(cp("global", contentremixerv1alpha1.ScrubPolicySpec{
		InternalHostnameAllowlist: []string{"svc.cluster.local", "svc"},
		SecretPlaceholderPatterns: []string{`<[^>]*>`},
		SeverityOverrides: []contentremixerv1alpha1.RuleSeverityOverride{
			{Rule: checker.RuleInternalHostname, Severity: "ignore"},
			{Rule: checker.RuleBrandVoice, Severity: "block"},
		},
	})), Namespace: ns}

	pol, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pol.InternalHostnameAllowlist) != 2 || pol.InternalHostnameAllowlist[1] != "svc" {
		t.Fatalf("allowlist not mapped: %+v", pol.InternalHostnameAllowlist)
	}
	if pol.SeverityOverrides[checker.RuleInternalHostname] != "ignore" ||
		pol.SeverityOverrides[checker.RuleBrandVoice] != "block" {
		t.Fatalf("severity overrides not mapped: %+v", pol.SeverityOverrides)
	}

	// End-to-end: the mapped policy drives the checker — the ignore override on
	// internal-hostname lets a .local name pass the gate.
	m := pipeline.Mix{Markdown: "# T\n\nreach db.prod.local from the pod."}
	res, _ := checker.NewWithPolicy(pol).Check(context.Background(), m)
	if !res.Passed {
		t.Fatalf("ignore override should let db.prod.local pass: %+v", res.Violations)
	}
}
