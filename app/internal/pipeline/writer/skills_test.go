package writer

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
)

// allContentPacks is a fixture tree with styles/blog.md plus every pack the
// content-writer skill composes, each with a distinct marker body.
func allContentPacks() map[string]string {
	return map[string]string{
		"styles/blog.md":                     "# blog style guide body",
		"skills/blog-writing/SKILL.md":       "BLOGWRITING_MARKER",
		"skills/human-voice-review/SKILL.md": "HUMANVOICE_MARKER",
		"skills/seo/SKILL.md":                "SEO_MARKER",
		"skills/technical-tutorial/SKILL.md": "TUTORIAL_MARKER",
		"skills/teleprompter/SKILL.md":       "TELEPROMPTER_MARKER",
		"skills/visual-design/SKILL.md":      "VISUALDESIGN_MARKER",
	}
}

func TestResolveSkillPacksComposesContentWriter(t *testing.T) {
	root := t.TempDir()
	writeFixtureTree(t, root, allContentPacks())
	packs := resolveSkillPacks(fixtureFS{root: root}, "content-writer", nil)

	wantNames := []string{
		"skills/blog-writing/SKILL.md",
		"skills/human-voice-review/SKILL.md",
		"skills/seo/SKILL.md",
	}
	if len(packs) != len(wantNames) {
		t.Fatalf("content-writer composed %d packs, want %d: %+v", len(packs), len(wantNames), packs)
	}
	for i, want := range wantNames {
		if packs[i].name != want {
			t.Fatalf("pack %d = %q, want %q (order matters)", i, packs[i].name, want)
		}
	}
}

func TestResolveSkillPacksComposesTutorialWithSEO(t *testing.T) {
	root := t.TempDir()
	writeFixtureTree(t, root, allContentPacks())
	packs := resolveSkillPacks(fixtureFS{root: root}, "tutorial", nil)

	wantNames := []string{
		"skills/technical-tutorial/SKILL.md",
		"skills/seo/SKILL.md",
	}
	if len(packs) != len(wantNames) {
		t.Fatalf("tutorial composed %d packs, want %d: %+v", len(packs), len(wantNames), packs)
	}
	for i, want := range wantNames {
		if packs[i].name != want {
			t.Fatalf("pack %d = %q, want %q (seo layers after technical-tutorial)", i, packs[i].name, want)
		}
	}
}

func TestResolveSkillPacksDegradesMissing(t *testing.T) {
	root := t.TempDir()
	// Only one of content-writer's three packs is present.
	writeFixtureTree(t, root, map[string]string{
		"skills/blog-writing/SKILL.md": "BLOGWRITING_MARKER",
	})
	packs := resolveSkillPacks(fixtureFS{root: root}, "content-writer", nil)
	if len(packs) != 1 || packs[0].name != "skills/blog-writing/SKILL.md" {
		t.Fatalf("missing packs must be skipped, want only blog-writing, got %+v", packs)
	}

	// No packs present at all → nothing (degrade to style-only).
	if got := resolveSkillPacks(fixtureFS{root: t.TempDir()}, "content-writer", nil); got != nil {
		t.Fatalf("all packs missing must degrade to nil, got %+v", got)
	}
}

func TestResolveSkillPacksEmptyFileSkipped(t *testing.T) {
	root := t.TempDir()
	writeFixtureTree(t, root, map[string]string{
		"skills/seo/SKILL.md": "   \n\t ", // whitespace-only
	})
	if got := resolveSkillPacks(fixtureFS{root: root}, "seo", nil); got != nil {
		t.Fatalf("empty/whitespace SKILL.md must be skipped, got %+v", got)
	}
}

func TestResolveSkillPacksDynamicByName(t *testing.T) {
	root := t.TempDir()
	writeFixtureTree(t, root, allContentPacks())

	// A skill not in the catalog resolves to the single pack named after it.
	for _, tc := range []struct{ skill, dir string }{
		{"teleprompter", "teleprompter"},   // catalog-absent, dir == name
		{"visual-design", "visual-design"}, // previously-unused pack, by name
	} {
		packs := resolveSkillPacks(fixtureFS{root: root}, tc.skill, nil)
		want := "skills/" + tc.dir + "/SKILL.md"
		if len(packs) != 1 || packs[0].name != want {
			t.Fatalf("skill %q: want single pack %q, got %+v", tc.skill, want, packs)
		}
	}

	// Empty skill resolves to nothing.
	if got := resolveSkillPacks(fixtureFS{root: root}, "  ", nil); got != nil {
		t.Fatalf("empty skill must resolve to nil, got %+v", got)
	}
}

// TestResolveSkillPacksOverride proves an Agent.spec.skillPacks[] override
// (ISI-7803) replaces the catalog composition for the skill, resolved through
// the same degrade-never-gate path.
func TestResolveSkillPacksOverride(t *testing.T) {
	root := t.TempDir()
	writeFixtureTree(t, root, allContentPacks())

	// Override replaces content-writer's [blog-writing, human-voice-review, seo]
	// with exactly the configured packs, in order.
	packs := resolveSkillPacks(fixtureFS{root: root}, "content-writer", []string{"seo", "visual-design"})
	want := []string{"skills/seo/SKILL.md", "skills/visual-design/SKILL.md"}
	if len(packs) != len(want) {
		t.Fatalf("override composed %d packs, want %d: %+v", len(packs), len(want), packs)
	}
	for i, w := range want {
		if packs[i].name != w {
			t.Fatalf("override pack %d = %q, want %q (order preserved)", i, packs[i].name, w)
		}
	}

	// An unknown pack in the override is skipped (degrade), the known one stays.
	packs = resolveSkillPacks(fixtureFS{root: root}, "", []string{"does-not-exist", "seo", "  "})
	if len(packs) != 1 || packs[0].name != "skills/seo/SKILL.md" {
		t.Fatalf("override must skip unknown/blank packs, want only seo, got %+v", packs)
	}
}

// TestWriteSkillPacksOverrideFromAgent proves rc.SkillPacks threads into the
// writer and overrides the format's catalog stack end to end.
func TestWriteSkillPacksOverrideFromAgent(t *testing.T) {
	last, gen := captureGen(GenerateResponse{Content: blogDraft, Model: "m"}, nil)
	root := t.TempDir()
	writeFixtureTree(t, root, allContentPacks())
	rc := blogRunContext() // OutputFormat = blog → catalog content-writer stack
	rc.SkillPacks = []string{"visual-design"}
	w := &Writer{FS: fixtureFS{root: root}, Styles: fixtureStyles{fs: fixtureFS{root: root}}, Generate: gen, Now: func() time.Time { return fixedNow }}
	if _, err := w.Write(context.Background(), rc, teleprompterSample()); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !strings.Contains(last.System, "VISUALDESIGN_MARKER") {
		t.Fatalf("agent skillPacks override did not load visual-design:\n%s", last.System)
	}
	if strings.Contains(last.System, "BLOGWRITING_MARKER") || strings.Contains(last.System, "SEO_MARKER") {
		t.Fatalf("catalog content-writer stack leaked despite agent skillPacks override:\n%s", last.System)
	}
}

func TestDefaultSkillForFormat(t *testing.T) {
	for format, want := range map[string]string{
		FormatBlog:         "content-writer",
		FormatTutorial:     "tutorial",
		FormatTeleprompter: "teleprompter",
		FormatShort:        "", // short stays style-only
	} {
		if got := defaultSkillForFormat(format); got != want {
			t.Fatalf("defaultSkillForFormat(%q) = %q, want %q", format, got, want)
		}
	}
}

// TestDefaultSkillLockstepWithV1alpha1 is the ISI-7421 regression guard: the
// writer's defaultSkillForFormat and the CRD-level v1alpha1.DefaultSkill MUST
// agree on every content output format. They are two tables for the same
// decision ("default skill for a format"); once WorkOrder.Skill threads through
// the dispatcher seam into RunContext.Skill, a disagreement would silently
// change a run's loaded skill packs. The known hazard is short: DefaultSkill
// used to return "content-writer" while the writer returns "" (style-only);
// this test fails if they drift apart again.
func TestDefaultSkillLockstepWithV1alpha1(t *testing.T) {
	for _, format := range []string{FormatBlog, FormatShort, FormatTutorial, FormatTeleprompter} {
		writer := defaultSkillForFormat(format)
		crd := contentremixerv1alpha1.DefaultSkill(format)
		if writer != crd {
			t.Fatalf("default-skill table drift for %q: writer defaultSkillForFormat = %q, v1alpha1.DefaultSkill = %q (they must agree — ISI-7421)",
				format, writer, crd)
		}
	}
	// Pin short explicitly: it is the format that regressed, and the whole point
	// of the guard is that it stays style-only (empty skill) end to end.
	if got := contentremixerv1alpha1.DefaultSkill(FormatShort); got != "" {
		t.Fatalf("short must default to the empty (style-only) skill, got %q", got)
	}
}

// TestSkillCompositionLockstepWithV1alpha1 is the ISI-7856 drift guard: the
// writer's private skillComposition map (the one that actually drives which
// packs a run loads) and the CRD-level v1alpha1.SkillComposition (the copy Booth
// surfaces on GET /v1/skillpacks so the UI can show the per-skill default) MUST
// describe the same composition. If they drift, operators would be shown a
// default that is not what the writer loads.
func TestSkillCompositionLockstepWithV1alpha1(t *testing.T) {
	if !reflect.DeepEqual(skillComposition, contentremixerv1alpha1.SkillComposition) {
		t.Fatalf("skill-composition table drift: writer skillComposition = %v, v1alpha1.SkillComposition = %v (they must agree — ISI-7856)",
			skillComposition, contentremixerv1alpha1.SkillComposition)
	}
	// The dynamic single-pack fallback (a skill absent from the map resolves to a
	// single pack of its own name) must also match. The empty skill is excluded:
	// resolveSkillPacks guards it before ever calling packDirsForSkill, so the two
	// helpers are only ever exercised with a non-empty skill.
	for _, skill := range []string{"content-writer", "tutorial", "visual-design", "workshop-builder"} {
		writer := packDirsForSkill(skill)
		crd := contentremixerv1alpha1.PackDirsForSkill(skill)
		if !reflect.DeepEqual(writer, crd) {
			t.Fatalf("pack-dirs drift for skill %q: writer packDirsForSkill = %v, v1alpha1.PackDirsForSkill = %v (they must agree — ISI-7856)",
				skill, writer, crd)
		}
	}
}

// TestWriteComposesMultiplePacks proves the content template (blog → the
// content-writer skill) weaves all composed packs into the system prompt in
// order — ISI-7394 acceptance: "content template composes multiple packs".
func TestWriteComposesMultiplePacks(t *testing.T) {
	last, gen := captureGen(GenerateResponse{Content: blogDraft, Model: "m"}, nil)
	root := t.TempDir()
	writeFixtureTree(t, root, allContentPacks())
	w := &Writer{FS: fixtureFS{root: root}, Styles: fixtureStyles{fs: fixtureFS{root: root}}, Generate: gen, Now: func() time.Time { return fixedNow }}
	if _, err := w.Write(context.Background(), blogRunContext(), teleprompterSample()); err != nil {
		t.Fatalf("Write: %v", err)
	}
	for _, marker := range []string{"BLOGWRITING_MARKER", "HUMANVOICE_MARKER", "SEO_MARKER"} {
		if !strings.Contains(last.System, marker) {
			t.Fatalf("system prompt missing composed pack %q:\n%s", marker, last.System)
		}
	}
	// Order: blog-writing before human-voice-review before seo.
	iBlog := strings.Index(last.System, "BLOGWRITING_MARKER")
	iVoice := strings.Index(last.System, "HUMANVOICE_MARKER")
	iSEO := strings.Index(last.System, "SEO_MARKER")
	if !(iBlog < iVoice && iVoice < iSEO) {
		t.Fatalf("packs out of composition order: blog=%d voice=%d seo=%d", iBlog, iVoice, iSEO)
	}
}

// TestWriteSkillOverridesFormat proves an explicit RunContext.Skill resolves to
// its pack regardless of OutputFormat — the ISI-7394 generalization. A blog run
// pinned to skill "tutorial" loads technical-tutorial, not the content-writer
// stack.
func TestWriteSkillOverridesFormat(t *testing.T) {
	last, gen := captureGen(GenerateResponse{Content: blogDraft, Model: "m"}, nil)
	root := t.TempDir()
	writeFixtureTree(t, root, allContentPacks())
	rc := blogRunContext() // OutputFormat = blog
	rc.Skill = "tutorial"
	w := &Writer{FS: fixtureFS{root: root}, Styles: fixtureStyles{fs: fixtureFS{root: root}}, Generate: gen, Now: func() time.Time { return fixedNow }}
	if _, err := w.Write(context.Background(), rc, teleprompterSample()); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !strings.Contains(last.System, "TUTORIAL_MARKER") {
		t.Fatalf("explicit skill=tutorial did not load technical-tutorial:\n%s", last.System)
	}
	// seo is shared with the tutorial stack (ISI-7805), so it is NOT a
	// content-writer-only marker; blog-writing + human-voice-review are.
	if strings.Contains(last.System, "BLOGWRITING_MARKER") || strings.Contains(last.System, "HUMANVOICE_MARKER") {
		t.Fatalf("content-writer stack leaked despite explicit skill=tutorial override:\n%s", last.System)
	}
	// tutorial now layers seo on top of technical-tutorial (ISI-7805).
	if !strings.Contains(last.System, "SEO_MARKER") {
		t.Fatalf("tutorial skill must layer the seo pack:\n%s", last.System)
	}
	// Style guide is still the blog style (format-driven, skill-independent).
	if !strings.Contains(last.System, "contentstyle:test/blog") {
		t.Fatalf("style guide must still follow OutputFormat:\n%s", last.System)
	}
}

// TestWriteShortHasNoSkillPack keeps short's pre-ISI-7394 style-only behavior:
// no default skill, so no skill block even when packs exist on disk.
func TestWriteShortHasNoSkillPack(t *testing.T) {
	last, gen := captureGen(GenerateResponse{Content: "# Hook!\n\nOne idea.", Model: "m"}, nil)
	root := t.TempDir()
	files := allContentPacks()
	files["styles/short.md"] = "# short style guide body"
	writeFixtureTree(t, root, files)
	rc := blogRunContext()
	rc.OutputFormat = FormatShort
	w := &Writer{FS: fixtureFS{root: root}, Styles: fixtureStyles{fs: fixtureFS{root: root}}, Generate: gen, Now: func() time.Time { return fixedNow }}
	if _, err := w.Write(context.Background(), rc, teleprompterSample()); err != nil {
		t.Fatalf("Write (short): %v", err)
	}
	if strings.Contains(last.System, "SKILL.md") || strings.Contains(last.System, "skill pack") {
		t.Fatalf("short must stay style-only (no skill pack):\n%s", last.System)
	}
}
