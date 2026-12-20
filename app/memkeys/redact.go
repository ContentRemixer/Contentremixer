package memkeys

import "regexp"

// redact.go is WS B6's (ISI-8456) redaction policy for the privacy caveat on
// full-body storage (contract §3 decision #3). The board chose to store full
// fact bodies, including free-text members (reviewer feedback, prose drafts).
// That free text can carry a secret a human pasted by accident — a token in a
// "here's the failing curl" review note, a key in a stack trace. RedactSecrets
// is the default BodyFilter (wired in NewRecorder): it scrubs well-known
// high-signal secret shapes from every free-text body before it leaves the
// process, so a MemKeys leak never widens a secret's blast radius.
//
// It deliberately does NOT try to redact ordinary prose or the content draft
// itself — that is the stored payload the feature exists to remember. It only
// targets credential-shaped substrings, so normal feedback passes through
// verbatim.
//
// ponytail: pattern-based redactor with a known ceiling — it catches the token
// shapes we actually mint/consume (GitHub, AWS, JWT, PEM, labelled key=value),
// not every conceivable secret. Upgrade path: add patterns as new credential
// shapes enter the vocabulary, or swap in an entropy-based detector if false
// negatives bite. A missed secret is no worse than today (nil filter = full
// body), so this is strictly a tightening.

const redactMask = "[REDACTED]"

// secretPatterns are the credential shapes RedactSecrets scrubs. Each is
// high-signal (a distinctive prefix or structural shape) so it will not fire on
// ordinary review prose.
var secretPatterns = []*regexp.Regexp{
	// GitHub tokens: classic PAT (ghp_), fine-grained PAT (github_pat_), and the
	// oauth/server/refresh family (gho_/ghs_/ghr_/ghu_).
	regexp.MustCompile(`github_pat_[0-9A-Za-z_]{20,}`),
	regexp.MustCompile(`gh[posru]_[0-9A-Za-z]{20,}`),
	// AWS access key id.
	regexp.MustCompile(`(?:AKIA|ASIA)[0-9A-Z]{16}`),
	// JWT / compact JWS (three base64url segments). MemKeys run tokens are HS256
	// JWTs — a pasted one is exactly this shape.
	regexp.MustCompile(`eyJ[0-9A-Za-z_-]{6,}\.[0-9A-Za-z_-]{6,}\.[0-9A-Za-z_-]{6,}`),
	// PEM private key block, non-greedy across lines.
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`),
	// Labelled secret: a key named like a credential followed by = or : and a
	// non-space value. Captures the label so the reader still sees WHAT was
	// redacted, just not the value.
	regexp.MustCompile(`(?i)\b(password|passwd|secret|api[_-]?key|access[_-]?token|auth[_-]?token|bearer)\b\s*[:=]\s*\S+`),
}

// labelledSecret matches the key=value pattern so its replacement can keep the
// label and mask only the value.
var labelledSecret = secretPatterns[len(secretPatterns)-1]

// RedactSecrets returns s with credential-shaped substrings masked. It is the
// default Recorder.BodyFilter. Ordinary prose is returned unchanged.
func RedactSecrets(s string) string {
	if s == "" {
		return s
	}
	for _, re := range secretPatterns {
		if re == labelledSecret {
			s = re.ReplaceAllStringFunc(s, maskLabelledValue)
			continue
		}
		s = re.ReplaceAllString(s, redactMask)
	}
	return s
}

// maskLabelledValue keeps the "label:" / "label=" prefix and masks the value, so
// "token: ghp_abc" becomes "token: [REDACTED]" — the reader learns a token was
// present without seeing it.
func maskLabelledValue(match string) string {
	for i, r := range match {
		if r == ':' || r == '=' {
			return match[:i+1] + " " + redactMask
		}
	}
	return redactMask
}
