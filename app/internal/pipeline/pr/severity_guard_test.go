package pr

import (
	"testing"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// TestSeverityConstantsMatch guards the hand-redeclared severity mirror
// (ISI-8053). app/content redeclares SeverityBlock/SeverityWarn rather than
// import the operator-internal pipeline package, so the booth module (which
// imports app/content) needn't pull in operator dependencies. That mirror has
// no compile-time link to pipeline's constants, so this test — in pr, the one
// package that legitimately imports both — fails if they ever drift. Drift
// would silently break the reconciled gate: a warn finding whose string no
// longer equals appcontent.SeverityWarn would wrongly block publish.
func TestSeverityConstantsMatch(t *testing.T) {
	if appcontent.SeverityBlock != pipeline.SeverityBlock {
		t.Errorf("SeverityBlock drift: appcontent=%q pipeline=%q", appcontent.SeverityBlock, pipeline.SeverityBlock)
	}
	if appcontent.SeverityWarn != pipeline.SeverityWarn {
		t.Errorf("SeverityWarn drift: appcontent=%q pipeline=%q", appcontent.SeverityWarn, pipeline.SeverityWarn)
	}
}
