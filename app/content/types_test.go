package content

import "testing"

// TestValidAgentRequestKind covers the closed AgentRequestKind set, including
// KindVideo (ISI-8358 WS-1). The empty-kind→KindDesign back-compat lives in the
// stores (store.go / booth store.go), not here: ValidAgentRequestKind judges a
// concrete kind, so the empty string is correctly reported invalid.
func TestValidAgentRequestKind(t *testing.T) {
	valid := []AgentRequestKind{KindDesign, KindContent, KindReview, KindVideo, KindGeneric}
	for _, k := range valid {
		if !ValidAgentRequestKind(k) {
			t.Errorf("kind %q must be valid", k)
		}
	}

	invalid := []AgentRequestKind{"", "nonsense", "DESIGN", "videos"}
	for _, k := range invalid {
		if ValidAgentRequestKind(k) {
			t.Errorf("kind %q must be invalid", k)
		}
	}
}

// TestMediaFulfillableByLabel is the fail-closed guard for the assignee/kind
// pairing (ISI-8367 WS-8): only a media persona whose MediaKinds includes the
// requested kind — and that is Fulfillable — may be assigned that media kind.
func TestMediaFulfillableByLabel(t *testing.T) {
	cases := []struct {
		label string
		kind  AgentRequestKind
		want  bool
	}{
		{DefaultAssigneeAgent, KindDesign, true},   // Graphic Designer → design
		{"Video Creator", KindVideo, true},         // Video Creator → video
		{DefaultAssigneeAgent, KindVideo, false},   // GD can't do video
		{"Video Creator", KindDesign, false},       // Video Creator can't do design
		{"Content Writer", KindDesign, false},      // text persona, no media
		{"Content Writer", KindVideo, false},       // text persona, no media
		{"Nonexistent Agent", KindDesign, false},   // off-roster → fail closed
		{DefaultAssigneeAgent, KindGeneric, false}, // non-media kind never media-fulfillable here
	}
	for _, c := range cases {
		if got := MediaFulfillableByLabel(c.label, c.kind); got != c.want {
			t.Errorf("MediaFulfillableByLabel(%q, %q) = %v, want %v", c.label, c.kind, got, c.want)
		}
	}
}

// TestDefaultAgentDirectoryMediaCapability pins the board-approved media
// capability signal the directory endpoint serves (ISI-8367 WS-8).
func TestDefaultAgentDirectoryMediaCapability(t *testing.T) {
	byRef := map[string]AgentMention{}
	for _, a := range DefaultAgentDirectory() {
		byRef[a.Ref] = a
	}
	gd := byRef["graphic-designer"]
	if !gd.Fulfillable || len(gd.MediaKinds) != 1 || gd.MediaKinds[0] != KindDesign {
		t.Errorf("graphic-designer must be a fulfillable design persona, got %+v", gd)
	}
	vc := byRef["video-creator"]
	if !vc.Fulfillable || len(vc.MediaKinds) != 1 || vc.MediaKinds[0] != KindVideo {
		t.Errorf("video-creator must be a fulfillable video persona, got %+v", vc)
	}
	if cw := byRef["content-writer"]; len(cw.MediaKinds) != 0 {
		t.Errorf("content-writer must carry no media kinds, got %+v", cw.MediaKinds)
	}
}

// TestDefaultAssigneeForKind pins the kind-aware default assignee (ISI-8367
// WS-8): a video request defaults to the Video Creator, a design/other request
// to the Graphic Designer.
func TestDefaultAssigneeForKind(t *testing.T) {
	if got := DefaultAssigneeForKind(KindVideo); got != "Video Creator" {
		t.Errorf("video default = %q, want Video Creator", got)
	}
	for _, k := range []AgentRequestKind{KindDesign, KindContent, KindGeneric, ""} {
		if got := DefaultAssigneeForKind(k); got != DefaultAssigneeAgent {
			t.Errorf("kind %q default = %q, want %q", k, got, DefaultAssigneeAgent)
		}
	}
}
