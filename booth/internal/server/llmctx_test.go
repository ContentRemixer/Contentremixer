package server

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"
)

// detachLLMOp must survive the request context being canceled (a client/proxy
// disconnect) — the regression ISI-8718/ISI-8722 traced to accept-embed and
// synthesis dying with "context canceled" when the edge aborted.
func TestDetachLLMOpSurvivesRequestCancel(t *testing.T) {
	reqCtx, cancelReq := context.WithCancel(context.Background())
	r := httptest.NewRequest("POST", "/v1/devrelpersonas/x/style-profile/synthesize", nil).
		WithContext(reqCtx)

	ctx, cancel := detachLLMOp(r)
	defer cancel()

	// Simulate the client/proxy disconnecting while the LLM call is in flight.
	cancelReq()

	select {
	case <-ctx.Done():
		t.Fatalf("detached context was canceled by the request disconnect: %v", ctx.Err())
	default:
	}

	// It must still be bounded by llmOpTimeout, not deadline-free.
	dl, ok := ctx.Deadline()
	if !ok {
		t.Fatal("detached context has no deadline; a runaway gateway call would never be bounded")
	}
	if rem := time.Until(dl); rem <= 0 || rem > llmOpTimeout+time.Second {
		t.Fatalf("detached deadline %v out of expected bound (0, %v]", rem, llmOpTimeout)
	}
}

// Cancel must still release the detached context so the timer is not leaked.
func TestDetachLLMOpCancelReleases(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/content-test", nil)
	ctx, cancel := detachLLMOp(r)
	cancel()
	select {
	case <-ctx.Done():
	default:
		t.Fatal("cancel() did not cancel the detached context")
	}
	if ctx.Err() != context.Canceled {
		t.Fatalf("expected context.Canceled after cancel(), got %v", ctx.Err())
	}
}
