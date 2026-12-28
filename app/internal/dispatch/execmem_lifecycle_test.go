package dispatch

import (
	"context"
	"errors"
	"testing"
	"time"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
	"github.com/ContentRemixer/Contentremixer/app/internal/execmem"
)

// recordingMem is an execmem.Memory stub that captures the lifecycle calls the
// awaitActor hook makes, so a test asserts the seam is exercised (ADR-0006 /
// ISI-8605 acceptance: "substrate actors obtain execution memory via the seam").
type recordingMem struct {
	resumes   []resumeCall
	records   []recordCall
	recordErr error
}

type resumeCall struct {
	scope execmem.Scope
	actor string
}
type recordCall struct {
	scope execmem.Scope
	entry execmem.Entry
}

func (m *recordingMem) Record(_ context.Context, s execmem.Scope, e execmem.Entry) (execmem.EntryRef, error) {
	m.records = append(m.records, recordCall{s, e})
	if m.recordErr != nil {
		return "", m.recordErr
	}
	return "ref-1", nil
}
func (m *recordingMem) Resume(_ context.Context, s execmem.Scope, actor string) (*execmem.Checkpoint, error) {
	m.resumes = append(m.resumes, resumeCall{s, actor})
	return nil, nil
}
func (m *recordingMem) Recall(context.Context, execmem.Query) ([]execmem.Entry, error) {
	return nil, nil
}
func (m *recordingMem) Search(context.Context, execmem.Scope, string, int) ([]execmem.Hit, error) {
	return nil, execmem.ErrUnsupported
}
func (m *recordingMem) Trace(context.Context, execmem.NodeRef, execmem.TraceSpec) (execmem.Subgraph, error) {
	return execmem.Subgraph{}, execmem.ErrUnsupported
}

func (m *recordingMem) recordOfKind(k execmem.EntryKind) (recordCall, bool) {
	for _, r := range m.records {
		if r.entry.Kind == k {
			return r, true
		}
	}
	return recordCall{}, false
}

// TestSubstrateStrategy_RecordsLifecycleThroughSeam is the C3 acceptance proof:
// a substrate actor's lifecycle (resume-first → spawn progress → terminal settle)
// is persisted through the execution-memory seam, keyed by the recycle task's
// session and the fresh dispatch run.
func TestSubstrateStrategy_RecordsLifecycleThroughSeam(t *testing.T) {
	mem := &recordingMem{}
	s := SubstrateStrategy{
		Dispatcher:   &fakeDispatcher{spawnID: "actor-7", statusSt: port.StateSucceeded},
		Image:        "img",
		PollInterval: time.Millisecond,
		ExecMem:      mem,
	}
	if err := s.Run(context.Background(), mediaWorkOrder()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	wantActor := contentremixerv1alpha1.ActorTemplateMedia
	wantSession := "recycle:ContentRemixer/Contentremixer#42"

	// Resume-first on the stable session anchor.
	if len(mem.resumes) != 1 {
		t.Fatalf("resume calls = %d, want 1", len(mem.resumes))
	}
	if mem.resumes[0].actor != wantActor || mem.resumes[0].scope.Session != wantSession {
		t.Errorf("resume = %+v, want actor %q session %q", mem.resumes[0], wantActor, wantSession)
	}

	// Progress recorded on the fresh dispatch run (the spawned actor id).
	prog, ok := mem.recordOfKind(execmem.KindProgress)
	if !ok {
		t.Fatalf("no progress record; records = %+v", mem.records)
	}
	if prog.entry.Actor != wantActor || prog.scope.Run != "actor-7" {
		t.Errorf("progress = %+v (scope %+v), want actor %q run actor-7", prog.entry, prog.scope, wantActor)
	}
	if prog.scope.Session != wantSession {
		t.Errorf("progress session = %q, want %q", prog.scope.Session, wantSession)
	}

	// Terminal settle carries the succeeded state.
	settle, ok := mem.recordOfKind(execmem.KindSettle)
	if !ok {
		t.Fatalf("no settle record; records = %+v", mem.records)
	}
	body, _ := settle.entry.Body.(map[string]any)
	if body["state"] != string(port.StateSucceeded) {
		t.Errorf("settle body = %+v, want state succeeded", settle.entry.Body)
	}
}

// TestSubstrateStrategy_MemoryIsBestEffort proves a memory outage never fails the
// run: a seam that errors on every Record still lets a succeeding actor return nil.
func TestSubstrateStrategy_MemoryIsBestEffort(t *testing.T) {
	mem := &recordingMem{recordErr: errors.New("memkeys down")}
	s := SubstrateStrategy{
		Dispatcher:   &fakeDispatcher{spawnID: "actor-9", statusSt: port.StateSucceeded},
		Image:        "img",
		PollInterval: time.Millisecond,
		ExecMem:      mem,
	}
	if err := s.Run(context.Background(), mediaWorkOrder()); err != nil {
		t.Fatalf("Run with failing memory = %v, want nil (best-effort)", err)
	}
	if len(mem.records) == 0 {
		t.Error("expected Record attempts even though they failed")
	}
}

// TestSubstrateStrategy_NilExecMemIsNoop proves the zero hook leaves the run
// unchanged (no panic, no requirement) when memory is unconfigured.
func TestSubstrateStrategy_NilExecMemIsNoop(t *testing.T) {
	s := SubstrateStrategy{
		Dispatcher:   &fakeDispatcher{spawnID: "actor-0", statusSt: port.StateSucceeded},
		Image:        "img",
		PollInterval: time.Millisecond,
	}
	if err := s.Run(context.Background(), mediaWorkOrder()); err != nil {
		t.Fatalf("Run with nil ExecMem = %v, want nil", err)
	}
}
