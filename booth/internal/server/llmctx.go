package server

import (
	"context"
	"net/http"
	"time"
)

// llmOpTimeout bounds a server-side LLM/embed operation that must survive a
// client disconnect. ISI-8718/ISI-8722 pinned the live onboarding failure to
// "context canceled": the demo's default model is slow (minutes for a style
// synthesis or a large accept-time embed), so when the browser or an
// intermediate proxy aborts the request, r.Context() is canceled and the
// in-flight embed/synthesis dies mid-write — surfacing as a generic 500 the
// onboarding wizard swallowed. Detaching these ops from the request's
// cancellation lets them finish durably server-side (the next poll / re-accept
// sees the result) while still bounding a runaway gateway call.
const llmOpTimeout = 10 * time.Minute

// detachLLMOp returns a context that carries the request's values (notably the
// trace span, so the operation stays on the same trace) but NOT its
// cancellation or deadline, bounded instead by llmOpTimeout. Use it for the
// handful of LLM/embed-bound handlers (accept-time embedding, style synthesis,
// content test, promote) where a client disconnect must not abort an
// expensive, state-mutating backend call. The caller MUST defer the returned
// cancel to release the timer.
func detachLLMOp(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), llmOpTimeout)
}
