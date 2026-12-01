package server

import "testing"

// Guards routeName's plural mapping: every registered kind must produce the
// Kubernetes resource plural the CRD/RBAC/webhook use. The consonant+y -> ies
// case (ContentPolicy) regressed silently with the old blind "+s".
func TestRouteName(t *testing.T) {
	cases := map[string]string{
		"ModelProfile":  "modelprofiles",
		"ReferenceRepo": "referencerepos",
		"DevRelPersona": "devrelpersonas",
		"Agent":         "agents",
		"AgentTeam":     "agentteams",
		"ContentStyle":  "contentstyles",
		"ContentPolicy": "contentpolicies",
	}
	for kind, want := range cases {
		if got := routeName(kind); got != want {
			t.Errorf("routeName(%q) = %q, want %q", kind, got, want)
		}
	}
}
