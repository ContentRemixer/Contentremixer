package content

import "testing"

// TestIsActiveRunAndPhase pins the single definition of "working" (ISI-8310):
// only requested (queued) and in_progress (running) count; everything settled
// does not, and the phase mapping is stable for WS3's chip.
func TestIsActiveRunAndPhase(t *testing.T) {
	cases := []struct {
		status IllustrationStatus
		active bool
		phase  ActivePhase
	}{
		{IllustrationRequested, true, PhaseQueued},
		{IllustrationInProgress, true, PhaseRunning},
		{IllustrationDelivered, false, ""},
		{IllustrationAccepted, false, ""},
		{IllustrationCancelled, false, ""},
		{IllustrationFailed, false, ""},
		{IllustrationStatus("bogus"), false, ""},
	}
	for _, c := range cases {
		if got := IsActiveRun(c.status); got != c.active {
			t.Errorf("IsActiveRun(%q) = %v, want %v", c.status, got, c.active)
		}
		if got := ActiveRunPhase(c.status); got != c.phase {
			t.Errorf("ActiveRunPhase(%q) = %q, want %q", c.status, got, c.phase)
		}
	}
}

// TestAggregateActiveRuns folds grouped (content,status) tallies into the
// tenant-wide summary: per-doc phase split, rolled-up totals, most-active-first
// ordering, and non-active/zero rows ignored.
func TestAggregateActiveRuns(t *testing.T) {
	rows := []activeRunRow{
		{ContentID: "c1", Title: "Doc One", Owner: "alice", Status: IllustrationRequested, Count: 2},
		{ContentID: "c1", Title: "Doc One", Owner: "alice", Status: IllustrationInProgress, Count: 1},
		{ContentID: "c2", Title: "Doc Two", Owner: "bob", Status: IllustrationInProgress, Count: 3},
		// Non-active + zero rows must be ignored (defence in depth).
		{ContentID: "c3", Title: "Doc Three", Owner: "carol", Status: IllustrationDelivered, Count: 5},
		{ContentID: "c4", Title: "Doc Four", Owner: "dave", Status: IllustrationRequested, Count: 0},
	}
	got := aggregateActiveRuns(rows)

	if got.Total != 6 || got.Queued != 2 || got.Running != 4 {
		t.Fatalf("totals = {total:%d queued:%d running:%d}, want {6 2 4}", got.Total, got.Queued, got.Running)
	}
	if len(got.Docs) != 2 {
		t.Fatalf("len(Docs) = %d, want 2 (settled/zero docs excluded)", len(got.Docs))
	}
	// c2 (running 3) sorts before c1 (running 1) — most-active first.
	if got.Docs[0].ContentID != "c2" || got.Docs[1].ContentID != "c1" {
		t.Fatalf("doc order = [%s %s], want [c2 c1]", got.Docs[0].ContentID, got.Docs[1].ContentID)
	}
	c1 := got.Docs[1]
	if c1.Total != 3 || c1.Queued != 2 || c1.Running != 1 {
		t.Errorf("c1 split = {total:%d queued:%d running:%d}, want {3 2 1}", c1.Total, c1.Queued, c1.Running)
	}
	if c1.Title != "Doc One" || c1.Owner != "alice" {
		t.Errorf("c1 identity = {%q %q}, want {Doc One alice}", c1.Title, c1.Owner)
	}
}

// TestAggregateActiveRunsEmpty proves the summary is well-formed (Docs is a
// non-nil empty slice, so it JSON-encodes as [] not null) when nothing is active.
func TestAggregateActiveRunsEmpty(t *testing.T) {
	got := aggregateActiveRuns(nil)
	if got.Total != 0 || got.Docs == nil || len(got.Docs) != 0 {
		t.Fatalf("empty summary = %+v, want zero totals and non-nil empty Docs", got)
	}
}
