package content

import "testing"

// TestValidAgentRequestKind covers the closed AgentRequestKind set, including
// KindVideo (ISI-8358 WS-1). The empty-kind→KindDesign back-compat lives in the
// stores (store.go / booth store.go), not here: ValidAgentRequestKind judges a
// concrete kind, so the empty string is correctly reported invalid.
func TestValidAgentRequestKind(t *testing.T) {
	valid := []AgentRequestKind{KindDesign, KindContent, KindReview, KindVideo, KindGeneric}
	for _, k := range valid {
		if !ValidAgentRequestKind(k) {
			t.Errorf("kind %q must be valid", k)
		}
	}

	invalid := []AgentRequestKind{"", "nonsense", "DESIGN", "videos"}
	for _, k := range invalid {
		if ValidAgentRequestKind(k) {
			t.Errorf("kind %q must be invalid", k)
		}
	}
}
