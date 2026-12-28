package dispatch

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch/port"
	"github.com/ContentRemixer/Contentremixer/app/internal/execmem"
)

// reviewSessionID is the stable session anchor for one review-request media task:
// its request id identifies the logical work across any relaunch of the
// illustration actor (ADR-0006 §2).
func reviewSessionID(requestID string) string {
	return "review:" + strings.TrimSpace(requestID)
}

// ErrNotDesignKind is returned (wrapped with the offending kind) when a
// non-media order is routed to the media fulfiller. It is the symmetric peer
// of ErrNotContentKind: a content/review/generic order is prose, not a media
// asset, so the consumer routes it to the ContentFulfiller instead of
// requeuing. Callers can test for it with errors.Is. (The media kinds are
// KindDesign and — since ISI-8360 / WS-2 — KindVideo; the name is kept for
// back-compat with the dispatch metrics classifier.)
var ErrNotDesignKind = errors.New("dispatch: not a design kind")

// ErrNoAsset is returned when the substrate media actor reaches `succeeded` but
// reports no asset URL. It is a fail-closed guard (AC1 captures the asset URL):
// a blank deliverable must never be posted into the review thread, so the
// consumer requeues the request (transient) exactly as it would an actor error.
var ErrNoAsset = errors.New("dispatch: media actor succeeded but returned no asset URL")

// defaultMediaSkill is the Graphic Designer SkillKind the media actor runs for a
// design (illustration) order carrying no explicit skill (design §"What the
// assignees actually are": Graphic Designer → SkillKind graphic → ActorTemplate
// media).
const defaultMediaSkill = "graphic"

// defaultVideoSkill is the Video Creator media skill the actor runs for a
// KindVideo order (ISI-8354 §5 WS-2). It maps to the baked `video-designer` tool
// tree (tools/video-designer) and the `video-designer)` branch of the media-actor
// entrypoint (tools/media-actor/entrypoint.sh), which runs the WS-3 generator.
const defaultVideoSkill = "video-designer"

// skillForKind resolves the media skill an order's kind runs on when the
// fulfiller carries no explicit Skill override: KindVideo → the video skill,
// every other media kind (KindDesign) → the graphic skill. It is the per-kind
// peer of the consumer's fulfillerFor routing — the single place the media
// kind→skill mapping lives, so routing and the spawned skill never drift.
func skillForKind(kind appcontent.AgentRequestKind) string {
	if kind == appcontent.KindVideo {
		return defaultVideoSkill
	}
	return defaultMediaSkill
}

// MediaFulfiller fulfills design-kind (illustration) orders by running the
// substrate media actor (ISI-7395/7396) on our OWN substrate control plane and
// returning its asset URL as the Deliverable (ISI-8131 / story S4 of ISI-8130).
// It is the design-kind peer of ContentFulfiller behind the same S2 Fulfiller
// seam — but the deliverable is an image asset, not prose, and it opens NO PR:
// the consumer (S3) posts the asset into the request's review thread via the
// tenancy-checked thread callback.
//
// It carries the same substrate config as SubstrateStrategy (the recycle media
// path) and shares its spawn/await core (awaitActor); the two differ only in
// that MediaFulfiller builds its spawn body from a review-shaped FulfillmentOrder
// (brief + anchor + contentID — no repo/issue/PR) and READS the terminal asset
// URL rather than discarding the result.
//
// A nil/zero MediaFulfiller is never wired by the consumer: when the substrate
// endpoint + media-actor image are unset, main.go leaves the consumer's media
// fulfiller nil and design rows stay parked (S4 AC3, safe fail-closed).
type MediaFulfiller struct {
	// Dispatcher is the backend the media order runs on, behind the frozen
	// dispatch port (ISI-8429 §6.1). main.go builds it via dispatch.NewDispatcher
	// from DISPATCH_BACKEND (ISI-8602 WS-7): empty/"inhouse" => our batch/v1-Job
	// substrate (the default + permanent fallback); "agentsubstrate" => the adapter
	// pinned onto the same /v1/actors control plane. The fulfiller never learns
	// which backend satisfied it — the flip is config, not a change here. Required.
	Dispatcher port.Dispatcher
	// Image is the pinned media-actor workload image the actor runs
	// (ghcr.io/contentremixer/media-actor@sha256:…). Required.
	Image string
	// Skill is an explicit media skill-pack override the actor runs. When empty
	// (the production default — main.go leaves it unset) the skill is derived from
	// the order kind: KindDesign → "graphic", KindVideo → "video-designer"
	// (skillForKind). Set it only to pin a single-skill standalone/test fulfiller.
	Skill string
	// WorkerSelector optionally pins actors to media-class workers, passed
	// through verbatim on spawn.
	WorkerSelector map[string]string
	// TokenSecretRef projects a Secret into the actor pod as a reference, never a
	// literal (contract §3.1). Optional (nil => no token projected).
	TokenSecretRef *SecretRef
	// Model, when set, is called at fulfill time to resolve the LiteLLM model
	// alias the media actor's graphic skill generates through (ISI-8302),
	// forwarded on the spawn body as ImageModel → MEDIA_IMAGE_MODEL in the Job.
	// The operator implements it over the `graphic` Agent CRD ModelProfile (the
	// k8s read lives there, keeping this HTTP client layer CRD-free). A nil Model
	// or an empty result omits the model, so the skill falls back to the
	// captioned card (fail safe). Optional.
	Model func(ctx context.Context) string
	// PollInterval is the status-probe cadence; zero => 5s (awaitActor default).
	PollInterval time.Duration
	// ExecMem is the execution-memory seam (ADR-0006 / ISI-8605). Optional: nil =>
	// the fulfillment lifecycle runs unchanged. When wired, the illustration
	// actor's lifecycle is persisted through the seam, best-effort — the
	// review-request task is keyed by its request id (ADR-0006 §2).
	ExecMem execmem.Memory
}

// Fulfill runs the media actor for a media order (KindDesign or KindVideo) and
// returns its asset URL as a Deliverable (AC1). It rejects a non-media kind with
// ErrNotDesignKind so the consumer routes rather than requeues; it returns any
// spawn/actor error
// verbatim (AC4) and fails closed with ErrNoAsset when the actor succeeds but
// reports no asset — both are transient to the consumer (requeue then capped →
// failed). It opens no PR and touches neither the DB nor the thread: posting the
// asset is the consumer's tenancy-checked job (AC2).
func (f MediaFulfiller) Fulfill(ctx context.Context, order FulfillmentOrder) (Deliverable, error) {
	if order.Kind != appcontent.KindDesign && order.Kind != appcontent.KindVideo {
		return Deliverable{}, fmt.Errorf("%w: %q", ErrNotDesignKind, order.Kind)
	}
	if f.Dispatcher == nil {
		return Deliverable{}, fmt.Errorf("media fulfiller: no dispatcher configured (request %s)", order.RequestID)
	}
	if strings.TrimSpace(f.Image) == "" {
		return Deliverable{}, fmt.Errorf("media fulfiller: no media-actor image configured (request %s)", order.RequestID)
	}

	// An explicit Skill override wins (standalone/test wiring); otherwise the
	// skill is derived from the order kind so one MediaFulfiller instance serves
	// both design (graphic) and video (video-designer) rows — the consumer routes
	// both media kinds here (fulfillerFor).
	skill := strings.TrimSpace(f.Skill)
	if skill == "" {
		skill = skillForKind(order.Kind)
	}

	// A review request is NOT git-shaped: no repo, no issue, no PR target. The
	// brief is the actor's instruction, the anchor quote is the inline content
	// context, and the contentID is provenance (mirrors fulfillSample/content).
	// Resolve the graphic ModelProfile alias (ISI-8302). Empty => no model env =>
	// the actor's graphic skill falls back to the captioned card.
	var model string
	if f.Model != nil {
		model = strings.TrimSpace(f.Model(ctx))
	}

	req := port.SpawnRequest{
		ActorTemplate: contentremixerv1alpha1.ActorTemplateMedia,
		Image:         f.Image,
		Skill:         skill,
		WorkOrder: port.WorkOrder{
			Inputs: port.Inputs{
				SourcePath: order.ContentID,
				Notes:      mediaBrief(order),
			},
		},
		ImageModel:     model,
		WorkerSelector: f.WorkerSelector,
		TokenSecretRef: toPortSecretRef(f.TokenSecretRef),
	}

	ref := fmt.Sprintf("(request %s, content %s)", order.RequestID, order.ContentID)
	hook := execMemHook{
		Mem:   f.ExecMem,
		Actor: actorForTemplate(contentremixerv1alpha1.ActorTemplateMedia),
		Scope: execmem.Scope{
			// A review request is the logical task; its request id is the stable
			// session anchor (ADR-0006 §2). It is not git-shaped, so no work item.
			Session: reviewSessionID(order.RequestID),
		},
	}
	res, err := awaitActor(ctx, f.Dispatcher, req, f.PollInterval, ref, hook)
	if err != nil {
		// Verbatim (AC4): no wrapping, no swallowing — S3 inspects/requeues it.
		return Deliverable{}, err
	}

	var url string
	if res != nil {
		url = strings.TrimSpace(res.AssetURL)
	}
	if url == "" {
		// Fail-closed: a succeeded actor with no asset is an actor/wiring bug.
		// Returning an error requeues (transient → capped → failed) rather than
		// posting a blank deliverable into the thread.
		return Deliverable{}, fmt.Errorf("%w %s", ErrNoAsset, ref)
	}
	return Deliverable{AssetURL: url}, nil
}

// mediaBrief folds the anchor quote AND any rework feedback into the brief so
// the media actor receives the free-text instruction, the inline span the
// mention was anchored to (design §"Feed the P1 fulfillment work-order (brief +
// anchor) into the actor"), and — on a rework run — the reviewer's requested
// changes (ISI-8232 / WS2). The three sections use fixed separators the graphic
// skill's parseBrief (tools/graphic-designer/lib/card.mjs) splits back out, in
// the SAME order they are appended here: brief, then "Anchored span:", then
// "Revision feedback:". An unanchored, never-reworked request carries the brief
// alone (back-compat with round-0 fulfillment).
func mediaBrief(order FulfillmentOrder) string {
	b := order.Brief
	if order.Anchor != nil {
		if quote := strings.TrimSpace(order.Anchor.Quote); quote != "" {
			b += "\n\nAnchored span: " + quote
		}
	}
	if fb := revisionFeedback(order.RevisionNotes); fb != "" {
		// Append the critique LAST so the actor regenerates against it (not from
		// scratch). parseBrief strips this trailing section before deriving the
		// card title from the original brief.
		b += "\n\nRevision feedback:\n" + fb
	}
	return b
}

// revisionFeedback flattens the append-only rework history into newline-joined
// feedback text (oldest-first, matching the stored order so the latest critique
// reads last). Blank notes are dropped. Empty history => "" (round-0 request,
// no feedback section is emitted).
func revisionFeedback(notes []appcontent.RevisionNote) string {
	lines := make([]string, 0, len(notes))
	for _, n := range notes {
		if note := strings.TrimSpace(n.Note); note != "" {
			lines = append(lines, note)
		}
	}
	return strings.Join(lines, "\n")
}
