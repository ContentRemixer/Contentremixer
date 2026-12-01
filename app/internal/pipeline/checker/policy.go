// Configurable scrub policy (ISI-8051, ISI-8048 workstream A1).
//
// The Phase-1 catalogue in checker.go is hardcoded; this file adds the
// operator-editable surface over it so known-safe patterns can be allowed
// WITHOUT editing Go:
//
//   - InternalHostnameAllowlist — DNS suffixes the internal-hostname block rule
//     must ignore (board-approved default: generic cluster DNS svc.cluster.local,
//     ISI-8048 decision #2 — "ollama.svc.cluster.local" was a false positive).
//   - SecretPlaceholderPatterns — value patterns that mark a labelled secret as
//     an obvious placeholder (api_key=<YOUR_KEY>) rather than a real leak.
//   - SeverityOverrides — per-rule severity (block | warn | ignore), so an
//     over-eager rule can be softened or silenced from config.
//
// The policy is resolved per Check (PolicyResolver) so an edit to the source
// (a ContentPolicy CR) takes effect without restarting the operator. The gate
// stays fail-open to safe defaults on any resolver error (design §4:
// operational errors never fail a run).
package checker

import (
	"regexp"
	"strings"

	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// severityIgnore is the override value that drops a rule entirely (findings for
// that rule are neither surfaced nor counted). Not a pipeline severity — it only
// exists in SeverityOverrides.
const severityIgnore = "ignore"

// ScrubPolicy is the operator-configurable surface over the scrub catalogue.
// Build one from DefaultScrubPolicy() and tweak; a resolver (ContentPolicy CR)
// supplies the live value. Empty slices mean "allow nothing" — the defaults are
// NOT silently merged back in, so an operator who clears the allowlist gets the
// strict catalogue.
type ScrubPolicy struct {
	// InternalHostnameAllowlist lists DNS suffixes that are known-safe generic
	// infrastructure names and must NOT trip the internal-hostname block rule.
	// Case-insensitive; a leaf matches a suffix when it equals it or ends with
	// "." + suffix (so "svc.cluster.local" allows "ollama.svc.cluster.local").
	InternalHostnameAllowlist []string
	// SecretPlaceholderPatterns are regexes (case-insensitive, auto-"(?i)")
	// matched against the VALUE of a labelled secret/tenant finding; a match
	// suppresses it. Invalid regexes fall back to a literal substring match.
	SecretPlaceholderPatterns []string
	// SeverityOverrides maps a rule id (RuleToken, RuleInternalHostname, …) to a
	// severity: "block", "warn", or "ignore". Unknown ids/severities are ignored.
	SeverityOverrides map[string]string
}

// defaultPlaceholderPatterns catches the common ways a draft names a secret
// slot without carrying a real value. RE2 has no backreferences, so a generic
// "same char repeated" run (xxxxxx) is handled in valueIsPlaceholder, not here.
var defaultPlaceholderPatterns = []string{
	`<[^>]*>`,            // <YOUR_KEY>
	`\$\{[^}]*\}`,        // ${API_KEY}
	`\$[a-z_][a-z0-9_]*`, // $API_KEY
	`\byour[-_a-z0-9]*`,  // YOUR_API_KEY, your-token, yourkeyhere
	`\bmy[_-]`,           // my_secret, my-token (separator-guarded to spare "mystery")
	// Leading word-boundary only (no trailing \b) so "changeme1234"/"example99"
	// read as placeholders even with a trailing counter.
	`\b(?:example|sample|placeholder|changeme|change[_-]?me|replaceme|replace[_-]?me|redacted|dummy|insert|fixme|todo|tbd)`,
}

// DefaultScrubPolicy is the built-in policy New() installs: generic cluster DNS
// allowlisted (ISI-8048 decision #2), obvious secret placeholders ignored, and
// native rule severities (no overrides).
func DefaultScrubPolicy() ScrubPolicy {
	return ScrubPolicy{
		InternalHostnameAllowlist: []string{"svc.cluster.local"},
		SecretPlaceholderPatterns: append([]string(nil), defaultPlaceholderPatterns...),
	}
}

// compiledPolicy is the per-Check materialisation of a ScrubPolicy: suffixes
// lowercased, placeholder regexes compiled once, overrides validated.
type compiledPolicy struct {
	hostSuffixes []string
	placeholder  []*regexp.Regexp
	overrides    map[string]string
}

func (p ScrubPolicy) compile() compiledPolicy {
	cp := compiledPolicy{overrides: map[string]string{}}
	for _, s := range p.InternalHostnameAllowlist {
		if s = strings.ToLower(strings.Trim(strings.TrimSpace(s), ".")); s != "" {
			cp.hostSuffixes = append(cp.hostSuffixes, s)
		}
	}
	for _, pat := range p.SecretPlaceholderPatterns {
		if strings.TrimSpace(pat) == "" {
			continue
		}
		re, err := regexp.Compile("(?i)" + pat)
		if err != nil {
			// A malformed operator pattern degrades to a literal, case-insensitive
			// substring match rather than silently disabling the whole policy.
			re = regexp.MustCompile("(?i)" + regexp.QuoteMeta(pat))
		}
		cp.placeholder = append(cp.placeholder, re)
	}
	for rule, sev := range p.SeverityOverrides {
		switch strings.ToLower(strings.TrimSpace(sev)) {
		case pipeline.SeverityBlock:
			cp.overrides[rule] = pipeline.SeverityBlock
		case pipeline.SeverityWarn:
			cp.overrides[rule] = pipeline.SeverityWarn
		case severityIgnore, "off", "none":
			cp.overrides[rule] = severityIgnore
		}
	}
	return cp
}

// allow reports whether a raw rule hit is an allowlisted / placeholder match
// that must NOT become a violation.
func (cp compiledPolicy) allow(ruleID, raw string) bool {
	switch ruleID {
	case RuleInternalHostname:
		h := strings.ToLower(strings.Trim(strings.TrimSpace(raw), "."))
		for _, s := range cp.hostSuffixes {
			if h == s || strings.HasSuffix(h, "."+s) {
				return true
			}
		}
	case RuleToken, RuleTenantID:
		// Only labelled "key = value" shapes can be placeholders; a bare UUID or
		// a prefix-anchored token (sk-…, ghp_…, AKIA…) is never suppressed.
		if val, ok := labelledValue(raw); ok && cp.valueIsPlaceholder(val) {
			return true
		}
	}
	return false
}

// override returns the effective severity for a rule's native severity, and
// whether the finding should be dropped (ignore override).
func (cp compiledPolicy) override(ruleID, native string) (string, bool) {
	if o, ok := cp.overrides[ruleID]; ok {
		if o == severityIgnore {
			return "", true
		}
		return o, false
	}
	return native, false
}

// scan runs one rule over one surface, dropping allowlisted/placeholder hits
// and deduping identical redacted evidence (the same secret echoed twice in a
// field is one finding). Replaces the pre-ISI-8051 package-level matches().
func (cp compiledPolicy) scan(r rule, where, text string) []pipeline.Violation {
	found := r.re.FindAllString(text, -1)
	if len(found) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var vs []pipeline.Violation
	for _, hit := range found {
		if cp.allow(r.id, hit) {
			continue
		}
		red := redact(r.id, hit)
		key := red + "\x00" + where
		if seen[key] {
			continue
		}
		seen[key] = true
		vs = append(vs, pipeline.Violation{
			Rule:     r.id,
			Match:    red,
			Severity: r.severity,
			Where:    where,
		})
	}
	return vs
}

// applyOverrides remaps or drops findings per SeverityOverrides. It rewrites the
// slice in place (no override => identity), so the common no-override path is a
// cheap pass that returns out unchanged.
func (cp compiledPolicy) applyOverrides(out []pipeline.Violation) []pipeline.Violation {
	if len(cp.overrides) == 0 {
		return out
	}
	kept := out[:0]
	for _, v := range out {
		sev, drop := cp.override(v.Rule, v.Severity)
		if drop {
			continue
		}
		v.Severity = sev
		kept = append(kept, v)
	}
	return kept
}

// labelledValue splits a "label: value" / "label=value" hit and returns the
// value. A hit with no ':' or '=' is not labelled.
func labelledValue(hit string) (string, bool) {
	i := strings.IndexAny(hit, ":=")
	if i < 0 {
		return "", false
	}
	return hit[i+1:], true
}

// valueIsPlaceholder tests an extracted secret value against the compiled
// placeholder patterns, plus a backreference-free "repeated char run" check for
// xxxxxx/000000 fillers. ponytail: generic placeholder detection is heuristic
// (6-char run threshold to avoid clipping real secrets); the upgrade path is the
// operator-supplied SecretPlaceholderPatterns that already thread through here.
func (cp compiledPolicy) valueIsPlaceholder(val string) bool {
	v := strings.TrimSpace(strings.Trim(strings.TrimSpace(val), `"'`))
	if v == "" {
		// An empty extracted value is NEVER a legitimate placeholder: the labelled
		// secret/tenant matchers require {12,}/{5,} value chars, so an empty value
		// only arises when labelledValue splits a Bearer hit on its base64 "=" pad
		// (checker.go bearer rule: `…{16,}=*`). Returning true here would allowlist
		// a real single-"=" -padded token straight through the gate (ISI-8069).
		return false
	}
	if hasRepeatedRun(v, 6) {
		return true
	}
	for _, re := range cp.placeholder {
		if re.MatchString(v) {
			return true
		}
	}
	return false
}

// hasRepeatedRun reports whether s contains a run of n or more identical runes.
func hasRepeatedRun(s string, n int) bool {
	count, prev := 0, rune(-1)
	for _, r := range s {
		if r == prev {
			if count++; count >= n {
				return true
			}
		} else {
			prev, count = r, 1
		}
	}
	return false
}
