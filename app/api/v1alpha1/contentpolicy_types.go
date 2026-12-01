package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ContentPolicySpec defines the desired state of a ContentPolicy: the
// operator-editable configuration over the fail-closed scrub gate
// (ISI-8051, ISI-8048 workstream A1). Admin-owned and GLOBAL in scope — one
// policy shared across all reference repos, mirroring how ContentStyle became
// a global CRD in ISI-7965 — so operators allowlist known-safe patterns and
// tune per-rule severity WITHOUT editing the Go rule catalogue.
//
// A ContentPolicy REPLACES the built-in defaults for the fields it sets: an
// empty internalHostnameAllowlist means "allow nothing" (strict catalogue),
// not "fall back to the defaults". To keep the board-approved generic cluster
// DNS allowance, list it explicitly (seeded by the one-time importer).
type ContentPolicySpec struct {
	// Scrub configures the checker's allowlists and per-rule severities.
	// +optional
	Scrub ScrubPolicySpec `json:"scrub,omitempty"`

	// Description is a human-readable summary shown in the Admin UI.
	// +optional
	Description string `json:"description,omitempty"`
}

// ScrubPolicySpec is the CRD mirror of checker.ScrubPolicy (the import direction
// stays api → (none); the checker maps this struct into its internal policy to
// avoid an operator → pipeline dependency).
type ScrubPolicySpec struct {
	// InternalHostnameAllowlist lists DNS suffixes the internal-hostname block
	// rule must ignore. Case-insensitive; a name matches when it equals a suffix
	// or ends with "." + suffix. Board-approved default (ISI-8048 decision #2):
	// "svc.cluster.local".
	// +optional
	InternalHostnameAllowlist []string `json:"internalHostnameAllowlist,omitempty"`

	// SecretPlaceholderPatterns are case-insensitive regexes matched against the
	// VALUE of a labelled secret/tenant finding; a match marks it an obvious
	// placeholder (api_key=<YOUR_KEY>) and suppresses it. An invalid regex
	// degrades to a literal substring match rather than disabling the policy.
	// +optional
	SecretPlaceholderPatterns []string `json:"secretPlaceholderPatterns,omitempty"`

	// SeverityOverrides retune individual rules without a code change.
	// +optional
	SeverityOverrides []RuleSeverityOverride `json:"severityOverrides,omitempty"`
}

// RuleSeverityOverride sets the effective severity of one scrub rule.
type RuleSeverityOverride struct {
	// Rule is the scrub rule id (the checker.Rule* constants).
	// +kubebuilder:validation:Enum=tenant-id;token;ip;internal-hostname;brand-voice;ai-tells;seo-meta
	Rule string `json:"rule"`

	// Severity is the effective severity: "block" fails the gate, "warn" is
	// advisory, "ignore" drops the rule entirely.
	// +kubebuilder:validation:Enum=block;warn;ignore
	Severity string `json:"severity"`
}

// ContentPolicyStatus defines the observed state of a ContentPolicy.
type ContentPolicyStatus struct {
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type" listType:"map"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=cpolicy
// +kubebuilder:printcolumn:name=Description,type=string,JSONPath=`.spec.description`

// ContentPolicy is the Schema for the contentpolicies API.
type ContentPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ContentPolicySpec   `json:"spec,omitempty"`
	Status ContentPolicyStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ContentPolicyList contains a list of ContentPolicy.
type ContentPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ContentPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ContentPolicy{}, &ContentPolicyList{})
}
