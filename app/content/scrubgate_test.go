package content

import "testing"

// TestScrubGate pins the reconciled scrub-gate policy (ISI-8053): a block-severity
// finding blocks publish until explicitly waived (or resolved/removed); a
// warn-severity finding is advisory and never blocks; an empty/unknown severity
// is treated as blocking (fail-closed). This matches the generation gate
// (app/internal/pipeline/checker: Passed=false only on a block violation).
func TestScrubGate(t *testing.T) {
	cases := []struct {
		name      string
		findings  []ScrubFinding
		wantBlock int // number of blocking findings
	}{
		{"nil", nil, 0},
		{"empty", []ScrubFinding{}, 0},
		{"warn is advisory, never blocks", []ScrubFinding{{Rule: "brand-voice", Severity: SeverityWarn}}, 0},
		{"warn waived is still non-blocking", []ScrubFinding{{Rule: "brand-voice", Severity: SeverityWarn, Waived: true, WaivedBy: "henrik"}}, 0},
		{"block severity blocks", []ScrubFinding{{Rule: "aws-key", Severity: SeverityBlock}}, 1},
		{"waived block clears", []ScrubFinding{{Rule: "aws-key", Severity: SeverityBlock, Waived: true, WaivedBy: "henrik"}}, 0},
		{"empty severity blocks (fail-closed)", []ScrubFinding{{Rule: "mystery"}}, 1},
		{"empty severity waived clears", []ScrubFinding{{Rule: "mystery", Waived: true, WaivedBy: "admin"}}, 0},
		{"mixed: block waived, warn live, empty live", []ScrubFinding{
			{Rule: "aws-key", Severity: SeverityBlock, Waived: true, WaivedBy: "admin"},
			{Rule: "brand-voice", Severity: SeverityWarn},
			{Rule: "mystery"},
		}, 1},
		{"all waived", []ScrubFinding{
			{Rule: "a", Severity: SeverityBlock, Waived: true},
			{Rule: "b", Waived: true},
		}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := UnresolvedFindings(tc.findings)
			if len(got) != tc.wantBlock {
				t.Fatalf("UnresolvedFindings: got %d blocking, want %d (%+v)", len(got), tc.wantBlock, got)
			}
		})
	}
}
