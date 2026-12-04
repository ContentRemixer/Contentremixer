package content

import (
	"context"
	"encoding/json"
	"fmt"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"
)

// anchorRemap is the geometry of a single-region body edit, derived ONCE per
// save (newAnchorRemap) and then applied to every comment/finding anchor via
// remap. It makes anchors survive edits (ISI-8180 S2): when a reviewer edits
// the body, offsets stored on comments and scrub findings would otherwise shift
// silently and detach from the text they annotate.
//
// Offsets are UTF-16 code-unit indices — the same unit the browser's
// String.prototype.slice/indexOf use, which is how the front end computes an
// anchor (ContentDetailPage.anchorFromSelection: `bodyMd.slice(start, end)`).
// They are NOT Go byte offsets and NOT rune offsets, so we convert both bodies
// (and the quote) to []uint16 and do all arithmetic there; a byte- or rune-based
// implementation would mis-anchor the moment a body contains any non-ASCII
// character (an accent, an em-dash, an emoji).
//
// The edit is modelled as the single contiguous region between the longest
// common prefix and the longest common suffix of the old and new bodies. That
// is exact for a one-spot edit (type/paste/delete in one place) and a safe
// over-approximation for scattered edits: a multi-spot edit widens the region,
// so more anchors fall into the "overlapping" case and are re-located by quote
// rather than blindly shifted — never detached when they shouldn't be.
type anchorRemap struct {
	newBody []uint16
	prefix  int // length of the common prefix (code units)
	oldEnd  int // end of the changed region in the OLD body: len(old) - commonSuffix
	delta   int // len(new) - len(old): net shift applied to anchors after the edit
}

// newAnchorRemap computes the edit geometry between oldBody and newBody.
func newAnchorRemap(oldBody, newBody string) anchorRemap {
	o := utf16.Encode([]rune(oldBody))
	n := utf16.Encode([]rune(newBody))

	// Longest common prefix.
	p := 0
	for p < len(o) && p < len(n) && o[p] == n[p] {
		p++
	}
	// Longest common suffix, not crossing into the prefix on either side (so the
	// changed region is well-formed even when one body is a substring of the other).
	s := 0
	for s < len(o)-p && s < len(n)-p && o[len(o)-1-s] == n[len(n)-1-s] {
		s++
	}
	return anchorRemap{
		newBody: n,
		prefix:  p,
		oldEnd:  len(o) - s,
		delta:   len(n) - len(o),
	}
}

// remap returns a's position in the new body. It never deletes an anchor: when
// the annotated text is gone it returns the anchor with Stale set so the UI can
// show the thread as orphaned instead of pointing at the wrong text.
//
//   - Wholly before the edit  → offsets unchanged.
//   - Wholly after the edit    → offsets shifted by the net delta.
//   - Overlapping the edit     → re-locate the stored quote (exact substring,
//     nearest occurrence to where it used to be); if the quote is gone, Stale.
func (r anchorRemap) remap(a Anchor) Anchor {
	// A live anchor is placed by offset geometry; an already-orphaned one has
	// meaningless offsets, so it skips straight to a quote rematch below — an
	// edit that reintroduces its text heals it, otherwise it stays stale.
	if !a.Stale {
		switch {
		case a.End <= r.prefix:
			// Entirely within the untouched left part: an edit outside the span
			// never detaches it.
			return a
		case a.Start >= r.oldEnd:
			// Entirely within the untouched right part, which slid by delta.
			a.Start += r.delta
			a.End += r.delta
			return a
		}
	}

	// Overlaps the edited region (or was already orphaned): the stored offsets are
	// no longer trustworthy, so re-locate by content. An empty quote (document-
	// level or unquoted anchor) cannot be rematched.
	if a.Quote == "" {
		a.Stale = true
		return a
	}
	q := utf16.Encode([]rune(a.Quote))
	idx := nearestIndex(r.newBody, q, a.Start)
	if idx < 0 {
		a.Stale = true
		return a
	}
	// Rematched: re-anchor to the found span and clear any prior stale flag
	// (a later edit can reintroduce text that an earlier edit had removed).
	a.Start = idx
	a.End = idx + len(q)
	a.Stale = false
	return a
}

// nearestIndex returns the start index of the occurrence of needle in hay whose
// start is closest to want, or -1 if needle does not occur. Ties resolve to the
// earliest occurrence. want is the anchor's old start, so a quote that still
// appears near where it used to be re-anchors there rather than to an unrelated
// duplicate elsewhere in the body.
//
// ponytail: naive O(len(hay)*len(needle)) scan — fine for draft bodies (tens of
// KB) with short quotes; swap for a two-way/Rabin-Karp search if a body ever
// grows large enough to matter.
func nearestIndex(hay, needle []uint16, want int) int {
	if len(needle) == 0 || len(needle) > len(hay) {
		return -1
	}
	best, bestDist := -1, 0
	for i := 0; i+len(needle) <= len(hay); i++ {
		if !equalAt(hay, needle, i) {
			continue
		}
		d := i - want
		if d < 0 {
			d = -d
		}
		if best == -1 || d < bestDist {
			best, bestDist = i, d
		}
	}
	return best
}

// equalAt reports whether needle occurs in hay starting at index at.
func equalAt(hay, needle []uint16, at int) bool {
	for j := range needle {
		if hay[at+j] != needle[j] {
			return false
		}
	}
	return true
}

// remapCommentAnchors re-places every comment anchor on contentID through r and
// persists only those that moved or changed stale state. It runs inside the
// UpdateContent transaction. Rows are read fully before any write so the single
// pooled connection the transaction holds is not reading and writing at once.
func remapCommentAnchors(ctx context.Context, tx pgx.Tx, contentID string, r anchorRemap) error {
	rows, err := tx.Query(ctx,
		`SELECT id, anchor_start, anchor_end, anchor_quote, anchor_stale FROM booth.comments WHERE content_id = $1`,
		contentID)
	if err != nil {
		return fmt.Errorf("content: load comment anchors: %w", err)
	}
	type update struct {
		id string
		a  Anchor
	}
	var updates []update
	for rows.Next() {
		var id string
		var a Anchor
		if err := rows.Scan(&id, &a.Start, &a.End, &a.Quote, &a.Stale); err != nil {
			rows.Close()
			return fmt.Errorf("content: scan comment anchor: %w", err)
		}
		if na := r.remap(a); na != a {
			updates = append(updates, update{id, na})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("content: iterate comment anchors: %w", err)
	}
	for _, u := range updates {
		if _, err := tx.Exec(ctx,
			`UPDATE booth.comments SET anchor_start = $2, anchor_end = $3, anchor_stale = $4 WHERE id = $1`,
			u.id, u.a.Start, u.a.End, u.a.Stale); err != nil {
			return fmt.Errorf("content: update comment anchor: %w", err)
		}
	}
	return nil
}

// remapFindingAnchors re-places the span-local anchors of the stored scrub
// findings (JSONB from the locked row) through r and rewrites the column only
// when some anchor actually moved. Document-level findings (nil Anchor) are left
// untouched. It runs inside the UpdateContent transaction.
func remapFindingAnchors(ctx context.Context, tx pgx.Tx, contentID string, findingsJSON []byte, r anchorRemap) error {
	if len(findingsJSON) == 0 {
		return nil
	}
	var findings []ScrubFinding
	if err := json.Unmarshal(findingsJSON, &findings); err != nil {
		return fmt.Errorf("content: unmarshal stored findings: %w", err)
	}
	changed := false
	for i := range findings {
		if findings[i].Anchor == nil {
			continue
		}
		if na := r.remap(*findings[i].Anchor); na != *findings[i].Anchor {
			findings[i].Anchor = &na
			changed = true
		}
	}
	if !changed {
		return nil
	}
	b, err := marshalFindings(findings)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE booth.contents SET scrub_findings = $2 WHERE id = $1`, contentID, b); err != nil {
		return fmt.Errorf("content: update finding anchors: %w", err)
	}
	return nil
}
