package execmem

import (
	"context"
	"testing"
)

func TestSubjectGrammar(t *testing.T) {
	cases := []struct {
		actor, topic, want string
	}{
		{"planner", "checkpoint", "exec:planner:checkpoint"},
		{"coder", "", "exec:coder"},
		{" media ", " progress ", "exec:media:progress"},
	}
	for _, c := range cases {
		if got := Subject(c.actor, c.topic); got != c.want {
			t.Errorf("Subject(%q,%q)=%q want %q", c.actor, c.topic, got, c.want)
		}
	}
	if SubjectPrefix("planner") != "exec:planner" {
		t.Errorf("SubjectPrefix mismatch: %q", SubjectPrefix("planner"))
	}
}

func TestValidActor(t *testing.T) {
	valid := []string{"planner", "coder", "video-designer", "a", "media_actor1"}
	invalid := []string{"", "Planner", "1coder", "a:b", "has space", "exec:planner"}
	for _, a := range valid {
		if !ValidActor(a) {
			t.Errorf("ValidActor(%q) = false, want true", a)
		}
	}
	for _, a := range invalid {
		if ValidActor(a) {
			t.Errorf("ValidActor(%q) = true, want false", a)
		}
	}
}

func TestParseSubject(t *testing.T) {
	cases := []struct {
		subject, actor, topic string
	}{
		{"exec:planner:checkpoint", "planner", "checkpoint"},
		{"exec:coder", "coder", ""},
		{"exec:media:progress", "media", "progress"},
		{"task_state:planner", "", ""}, // legacy spelling is not exec-namespaced
		{"something-else", "", ""},
	}
	for _, c := range cases {
		a, tp := parseSubject(c.subject)
		if a != c.actor || tp != c.topic {
			t.Errorf("parseSubject(%q)=(%q,%q) want (%q,%q)", c.subject, a, tp, c.actor, c.topic)
		}
	}
}

func TestSubjectMatchesActor(t *testing.T) {
	prefix := SubjectPrefix("planner")
	if !subjectMatchesActor("exec:planner", prefix) {
		t.Error("exact actor subject should match")
	}
	if !subjectMatchesActor("exec:planner:checkpoint", prefix) {
		t.Error("topic'd actor subject should match")
	}
	if subjectMatchesActor("exec:planner2", prefix) {
		t.Error("exec:planner2 must NOT match exec:planner prefix")
	}
	if subjectMatchesActor("exec:coder:x", prefix) {
		t.Error("different actor must not match")
	}
}

func TestNoOp(t *testing.T) {
	var m Memory = NoOp{}
	ctx := context.Background()
	if ref, err := m.Record(ctx, Scope{}, Entry{}); err != nil || ref != "" {
		t.Errorf("NoOp.Record = (%q,%v), want empty", ref, err)
	}
	if cp, err := m.Resume(ctx, Scope{Session: "s"}, "planner"); err != nil || cp != nil {
		t.Errorf("NoOp.Resume = (%v,%v), want (nil,nil)", cp, err)
	}
	if got, err := m.Recall(ctx, Query{}); err != nil || got != nil {
		t.Errorf("NoOp.Recall = (%v,%v), want (nil,nil)", got, err)
	}
	if _, err := m.Search(ctx, Scope{}, "q", 1); err != ErrUnsupported {
		t.Errorf("NoOp.Search err = %v, want ErrUnsupported", err)
	}
	if _, err := m.Trace(ctx, NodeRef{}, TraceSpec{}); err != ErrUnsupported {
		t.Errorf("NoOp.Trace err = %v, want ErrUnsupported", err)
	}
}
