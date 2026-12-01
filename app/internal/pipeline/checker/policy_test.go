package checker

import (
	"context"
	"errors"
	"testing"

	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// draftWith returns a clean blog Mix with an extra line appended to the body.
func draftWith(line string) pipeline.Mix {
	m := cleanDraft()
	m.Markdown += "\n\n" + line
	return m
}

// TestClusterDNSAllowlistedByDefault proves the board-approved default
// (ISI-8048 decision #2): a generic *.svc.cluster.local name is a false positive
// and must NOT block under New()'s DefaultScrubPolicy.
func TestClusterDNSAllowlistedByDefault(t *testing.T) {
	for _, host := range []string{
		"ollama.svc.cluster.local",           // the reported false positive
		"payments.default.svc.cluster.local", // deeper namespace form
		"svc.cluster.local",                  // exact suffix
	} {
		m := draftWith("reach " + host + " from the pod.")
		res, err := New().Check(context.Background(), m)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", host, err)
		}
		if !res.Passed {
			t.Fatalf("%s should be allowlisted by default, got %+v", host, res.Violations)
		}
		if hasRule(res.Violations, RuleInternalHostname, pipeline.SeverityBlock) {
			t.Fatalf("%s produced an internal-hostname block: %+v", host, res.Violations)
		}
	}
}

// TestNonClusterInternalStillBlocks proves the allowlist is a narrow suffix, not
// a blanket off-switch: .local/.internal and bare .svc still fail closed.
func TestNonClusterInternalStillBlocks(t *testing.T) {
	for _, host := range []string{"db.prod.local", "registry.corp.internal", "grafana.monitoring.svc"} {
		res, _ := New().Check(context.Background(), draftWith("reach "+host))
		if res.Passed {
			t.Fatalf("%s should still block, got passed", host)
		}
	}
}

// TestSecretPlaceholdersSuppressed proves obvious placeholder VALUES do not trip
// the token/tenant rules, while a real-looking labelled secret still blocks.
func TestSecretPlaceholdersSuppressed(t *testing.T) {
	passCases := []string{
		"Set api_key=<YOUR_KEY> in the config.",
		"Use api_key: YOUR_API_KEY_HERE for auth.",
		`secret: "${VAULT_TOKEN}" is injected at runtime.`,
		"password: changeme1234 before deploy.",
		"company_id: <YOUR_ORG_ID> goes here.",
	}
	for _, line := range passCases {
		res, _ := New().Check(context.Background(), draftWith(line))
		if !res.Passed {
			t.Fatalf("placeholder %q should pass, got %+v", line, res.Violations)
		}
	}
	// A real-looking labelled secret value is NOT a placeholder → still blocks.
	res, _ := New().Check(context.Background(), draftWith("api_key: a93kfLq0zXr8mPwe2 committed."))
	if res.Passed {
		t.Fatalf("real labelled secret must still block")
	}
	if !hasRule(res.Violations, RuleToken, pipeline.SeverityBlock) {
		t.Fatalf("expected token block, got %+v", res.Violations)
	}
}

// TestSeverityOverrideIgnore proves an operator can silence an over-eager rule
// from config: ignoring internal-hostname lets a .local name through.
func TestSeverityOverrideIgnore(t *testing.T) {
	pol := DefaultScrubPolicy()
	pol.SeverityOverrides = map[string]string{RuleInternalHostname: "ignore"}
	res, _ := NewWithPolicy(pol).Check(context.Background(), draftWith("reach db.prod.local"))
	if !res.Passed {
		t.Fatalf("ignore override should let db.prod.local pass, got %+v", res.Violations)
	}
	for _, v := range res.Violations {
		if v.Rule == RuleInternalHostname {
			t.Fatalf("ignored rule should emit no finding: %+v", v)
		}
	}
}

// TestSeverityOverrideDemote proves block → warn: the finding is still reported
// (advisory) but no longer fails the gate.
func TestSeverityOverrideDemote(t *testing.T) {
	pol := DefaultScrubPolicy()
	pol.SeverityOverrides = map[string]string{RuleInternalHostname: "warn"}
	res, _ := NewWithPolicy(pol).Check(context.Background(), draftWith("reach db.prod.local"))
	if !res.Passed {
		t.Fatalf("warn override should not block, got passed=false")
	}
	if !hasRule(res.Violations, RuleInternalHostname, pipeline.SeverityWarn) {
		t.Fatalf("expected demoted warn finding, got %+v", res.Violations)
	}
}

// TestSeverityOverridePromote proves warn → block: a brand-voice phrase can be
// hardened into a gate failure.
func TestSeverityOverridePromote(t *testing.T) {
	pol := DefaultScrubPolicy()
	pol.SeverityOverrides = map[string]string{RuleBrandVoice: "block"}
	res, _ := NewWithPolicy(pol).Check(context.Background(), draftWith("Our revolutionary platform is game-changing."))
	if res.Passed {
		t.Fatalf("promoted brand-voice should block the gate")
	}
	if !hasRule(res.Violations, RuleBrandVoice, pipeline.SeverityBlock) {
		t.Fatalf("expected promoted block finding, got %+v", res.Violations)
	}
}

// TestClearedAllowlistIsStrict proves an operator who clears the allowlist gets
// the strict catalogue back — defaults are not silently re-merged.
func TestClearedAllowlistIsStrict(t *testing.T) {
	pol := ScrubPolicy{} // empty: allow nothing
	res, _ := NewWithPolicy(pol).Check(context.Background(), draftWith("reach ollama.svc.cluster.local"))
	if res.Passed {
		t.Fatalf("cleared allowlist should block svc.cluster.local again")
	}
}

type fakeResolver struct {
	pol ScrubPolicy
	err error
}

func (f fakeResolver) Resolve(context.Context) (ScrubPolicy, error) { return f.pol, f.err }

// TestResolverErrorFailsOpenToStaticPolicy proves a resolver error degrades to
// the construction-time policy — the gate stays live, never erroring a run.
func TestResolverErrorFailsOpenToStaticPolicy(t *testing.T) {
	c := New().WithResolver(fakeResolver{err: errors.New("api down")})
	res, err := c.Check(context.Background(), draftWith("reach ollama.svc.cluster.local"))
	if err != nil {
		t.Fatalf("resolver error must not surface as a Check error: %v", err)
	}
	if !res.Passed { // static policy = DefaultScrubPolicy allowlists svc.cluster.local
		t.Fatalf("expected fall-back to default static policy, got %+v", res.Violations)
	}
}

// TestResolverOverridesStaticPolicy proves a successful resolve wins over the
// static policy (live CR edit takes effect).
func TestResolverOverridesStaticPolicy(t *testing.T) {
	strict := ScrubPolicy{} // resolver returns an empty (strict) policy
	c := NewWithPolicy(DefaultScrubPolicy()).WithResolver(fakeResolver{pol: strict})
	res, _ := c.Check(context.Background(), draftWith("reach ollama.svc.cluster.local"))
	if res.Passed {
		t.Fatalf("resolved strict policy should override the lenient static default")
	}
}

func TestHasRepeatedRun(t *testing.T) {
	cases := map[string]bool{"xxxxxx": true, "aaaaa": false, "ab1234": false, "____--__": false, "000000z": true}
	for s, want := range cases {
		if got := hasRepeatedRun(s, 6); got != want {
			t.Errorf("hasRepeatedRun(%q,6)=%v want %v", s, got, want)
		}
	}
}
