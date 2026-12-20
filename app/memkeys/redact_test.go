package memkeys

import (
	"context"
	"strings"
	"testing"
)

func TestRedactSecrets(t *testing.T) {
	cases := []struct {
		name       string
		in         string
		mustRedact []string // substrings that MUST NOT survive
		mustKeep   []string // substrings that MUST survive (prose, labels)
	}{
		{
			name:       "github classic PAT",
			in:         "repro: curl -H 'authorization: token ghp_0123456789abcdefABCD1234567890xyzZ' https://api",
			mustRedact: []string{"ghp_0123456789abcdefABCD1234567890xyzZ"},
			mustKeep:   []string{"repro:", "https://api"},
		},
		{
			name:       "fine-grained PAT",
			in:         "use github_pat_11ABCDEFG0aBcDeFgHiJkL_mNoPqRsTuVwXyZ0123456789 please",
			mustRedact: []string{"github_pat_11ABCDEFG0aBcDeFgHiJkL"},
			mustKeep:   []string{"use", "please"},
		},
		{
			name:       "aws access key",
			in:         "key AKIAIOSFODNN7EXAMPLE leaked",
			mustRedact: []string{"AKIAIOSFODNN7EXAMPLE"},
			mustKeep:   []string{"leaked"},
		},
		{
			name:       "jwt",
			in:         "token eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTYifQ.SflKxwRJSMeKKF2QT4fwpMeJf36",
			mustRedact: []string{"eyJhbGciOiJIUzI1NiJ9", "SflKxwRJSMeKKF2QT4fwpMeJf36"},
		},
		{
			name:       "labelled secret keeps label masks value",
			in:         "the api_key=sk-supersecretvalue should go",
			mustRedact: []string{"sk-supersecretvalue"},
			mustKeep:   []string{"api_key", "should go"},
		},
		{
			name:     "ordinary review prose untouched",
			in:       "Tighten the intro and cite a 2026 source; the chart on line 40 is off.",
			mustKeep: []string{"Tighten the intro", "cite a 2026 source", "line 40"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactSecrets(tc.in)
			for _, s := range tc.mustRedact {
				if strings.Contains(got, s) {
					t.Errorf("secret survived redaction: %q still in %q", s, got)
				}
			}
			for _, s := range tc.mustKeep {
				if !strings.Contains(got, s) {
					t.Errorf("prose lost: %q no longer in %q", s, got)
				}
			}
		})
	}
}

func TestRedactSecretsEmpty(t *testing.T) {
	if RedactSecrets("") != "" {
		t.Error("empty in → empty out")
	}
}

// TestRecorderDefaultRedacts proves the end-to-end seam: a Feedback body with a
// pasted token is scrubbed before Store sees it, because NewRecorder defaults
// BodyFilter to RedactSecrets (the privacy caveat on full-body storage).
func TestRecorderDefaultRedacts(t *testing.T) {
	fs := &fakeStorer{}
	r := NewRecorder(fs, "", nil) // default BodyFilter = RedactSecrets
	r.Feedback(context.Background(), EventReviewRequestChanges, Target{ContentID: "c-1"},
		Body{Text: "the build failed, here is my token ghp_0123456789abcdefABCD1234567890xyzZ"})

	text, _ := fs.last.Fact.Body.(map[string]any)["text"].(string)
	if strings.Contains(text, "ghp_0123456789abcdefABCD1234567890xyzZ") {
		t.Errorf("recorder stored an unredacted token: %q", text)
	}
	if !strings.Contains(text, "the build failed") {
		t.Errorf("recorder dropped the prose: %q", text)
	}
}
