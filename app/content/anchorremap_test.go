package content

import (
	"testing"
	"unicode/utf16"
)

// TestAnchorRemap is the acceptance table for the remapping engine (ISI-8180
// S2): insertions and deletions before/after/inside an anchor, pure insertions,
// quote rematch, orphaning, and the invariant that an edit outside an anchor's
// span never detaches it.
func TestAnchorRemap(t *testing.T) {
	cases := []struct {
		name   string
		old    string
		new    string
		anchor Anchor
		want   Anchor
	}{
		{
			name:   "edit after anchor leaves it untouched",
			old:    "hello world",
			new:    "hello world!!!",
			anchor: Anchor{Start: 0, End: 5, Quote: "hello"},
			want:   Anchor{Start: 0, End: 5, Quote: "hello"},
		},
		{
			name:   "insert before anchor shifts it right",
			old:    "hello world",
			new:    "X hello world",
			anchor: Anchor{Start: 6, End: 11, Quote: "world"},
			want:   Anchor{Start: 8, End: 13, Quote: "world"},
		},
		{
			name:   "delete before anchor shifts it left",
			old:    "abcdef world",
			new:    "f world",
			anchor: Anchor{Start: 7, End: 12, Quote: "world"},
			want:   Anchor{Start: 2, End: 7, Quote: "world"},
		},
		{
			name:   "pure insertion inside the gap after the anchor",
			old:    "abc",
			new:    "abXYZc",
			anchor: Anchor{Start: 2, End: 3, Quote: "c"},
			want:   Anchor{Start: 5, End: 6, Quote: "c"},
		},
		{
			name:   "edit inside the anchor rematches the surviving quote",
			old:    "the quick brown fox",
			new:    "the very quick brown fox",
			anchor: Anchor{Start: 4, End: 9, Quote: "quick"},
			want:   Anchor{Start: 9, End: 14, Quote: "quick"},
		},
		{
			name:   "quote deleted through -> orphaned, thread kept",
			old:    "alpha SECRET beta",
			new:    "alpha beta",
			anchor: Anchor{Start: 6, End: 12, Quote: "SECRET"},
			want:   Anchor{Start: 6, End: 12, Quote: "SECRET", Stale: true},
		},
		{
			name:   "empty quote overlapping edit cannot rematch -> stale",
			old:    "alpha beta",
			new:    "gamma beta",
			anchor: Anchor{Start: 0, End: 5, Quote: ""},
			want:   Anchor{Start: 0, End: 5, Quote: "", Stale: true},
		},
		{
			name:   "nearest duplicate wins on rematch",
			old:    "foo bar foo baz",
			new:    "foo bar X foo baz",
			anchor: Anchor{Start: 8, End: 11, Quote: "foo"},
			// Edit sits before the 2nd "foo"; it slides to 10. The 1st "foo" (at 0)
			// is farther from the old start (8) than the 2nd (10), so pick the 2nd.
			want: Anchor{Start: 10, End: 13, Quote: "foo"},
		},
		{
			name:   "stale anchor self-heals when the quote reappears",
			old:    "alpha beta",
			new:    "alpha SECRET beta",
			anchor: Anchor{Start: 0, End: 5, Quote: "SECRET", Stale: true},
			want:   Anchor{Start: 6, End: 12, Quote: "SECRET", Stale: false},
		},
		{
			name:   "non-ASCII before anchor shifts by utf-16 units",
			old:    "café here",
			new:    "café extra here",
			anchor: Anchor{Start: 5, End: 9, Quote: "here"},
			want:   Anchor{Start: 11, End: 15, Quote: "here"},
		},
		{
			name: "astral emoji counts as two utf-16 units",
			old:  "😀 tail",
			// "😀" is one rune but two UTF-16 code units, so "tail" starts at 3.
			new:    "😀 X tail",
			anchor: Anchor{Start: 3, End: 7, Quote: "tail"},
			want:   Anchor{Start: 5, End: 9, Quote: "tail"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newAnchorRemap(tc.old, tc.new)
			got := r.remap(tc.anchor)
			if got != tc.want {
				t.Fatalf("remap(%q->%q, %+v) = %+v, want %+v", tc.old, tc.new, tc.anchor, got, tc.want)
			}
		})
	}
}

// TestAnchorRemapMultiAnchor checks a single edit remaps a whole set of anchors
// independently and correctly in one pass (the UpdateContent batch case).
func TestAnchorRemapMultiAnchor(t *testing.T) {
	old := "one two three four"
	// Replace "two" with "TWO WORDS": lengthens the middle by 6.
	neo := "one TWO WORDS three four"
	r := newAnchorRemap(old, neo)

	anchors := []Anchor{
		{Start: 0, End: 3, Quote: "one"},    // before edit: unchanged
		{Start: 4, End: 7, Quote: "two"},    // the edited span: quote gone -> stale
		{Start: 8, End: 13, Quote: "three"}, // after edit: shift +6
		{Start: 14, End: 18, Quote: "four"}, // after edit: shift +6
	}
	want := []Anchor{
		{Start: 0, End: 3, Quote: "one"},
		{Start: 4, End: 7, Quote: "two", Stale: true},
		{Start: 14, End: 19, Quote: "three"},
		{Start: 20, End: 24, Quote: "four"},
	}
	for i, a := range anchors {
		got := r.remap(a)
		if got != want[i] {
			t.Errorf("anchor %d: remap = %+v, want %+v", i, got, want[i])
		}
		// Sanity: a non-stale rematch/shift must point at its quote in the new body.
		if !got.Stale {
			slice := string(utf16.Decode(r.newBody[got.Start:got.End]))
			if slice != got.Quote {
				t.Errorf("anchor %d: new body[%d:%d]=%q, want quote %q", i, got.Start, got.End, slice, got.Quote)
			}
		}
	}
}
