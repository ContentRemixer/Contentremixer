// Package content is the Phase-4 content-collaboration domain (ISI-7208, plan
// §3.2/§3.3): working/draft Content documents, anchored inline comments,
// peer-review threads, and IllustrationRequests with their assign-to-agent work
// queue. Published artifacts live in GitHub via the existing PR path (ISI-7085);
// this package holds only the DB working state and the collaboration data
// around it (board decision §0.3: DB = content + collaboration, GitHub =
// published artifacts).
//
// It is a PUBLIC app package for the same reason app/review is: the Booth
// module (a separate Go module over `replace`) reaches these types and this
// store through this contract. This package performs NO authorization — the
// frozen §6.3 predicate is applied by the Booth gating store that wraps it
// (booth/internal/content), the same split the CRD store and app/review use.
package content

import "time"

// ContentStatus is the working lifecycle of a content document (plan §3.3: the
// DB holds working/draft state). The redesign (ISI-7968 / ISI-7887 Part 2)
// makes /content the hub for recycled + manual content, so the lifecycle runs
// one step further than the original B3 model: "approved" hands a draft off to
// the GitHub PR path (C3), and "published" is the terminal state C3 back-fills
// once the PR is open/merged.
type ContentStatus string

const (
	// ContentDraft — working document, not yet shared for peer review.
	ContentDraft ContentStatus = "draft"
	// ContentInReview — shared; comments and review threads expected.
	ContentInReview ContentStatus = "in_review"
	// ContentApproved — review passed; ready for the GitHub PR path (C3).
	ContentApproved ContentStatus = "approved"
	// ContentPublished — C3 opened/merged the PR; terminal working state.
	ContentPublished ContentStatus = "published"
)

// ValidContentStatus reports whether s is a known content status.
func ValidContentStatus(s ContentStatus) bool {
	switch s {
	case ContentDraft, ContentInReview, ContentApproved, ContentPublished:
		return true
	}
	return false
}

// IsPRHandoff reports whether s is a state that hands a draft to the GitHub PR
// path (C3): "approved" enters it, "published" is its terminal state. The
// PR-eligibility invariant — a draft needs a publish target before it may reach
// these states (ISI-7971) — is enforced at the write seam
// (booth/internal/content) and is source-agnostic: manual and recycled drafts
// obey the same rule, which is exactly what lets a manual draft ride the same
// review → approve → PR path as a recycled one.
func IsPRHandoff(s ContentStatus) bool {
	return s == ContentApproved || s == ContentPublished
}

// ContentSource records how a draft entered /content (ISI-7968). It is the
// discriminator the ingest seam stamps and is immutable after creation.
type ContentSource string

const (
	// SourceManual — authored in the web UI (the original B3 path). This is the
	// back-compat default: every row that predates ISI-7968 is a manual draft.
	SourceManual ContentSource = "manual"
	// SourceRecycle — deposited by the recycle flow (C2) from a GitHub issue.
	SourceRecycle ContentSource = "recycle"
)

// ValidContentSource reports whether s is a known content source.
func ValidContentSource(s ContentSource) bool {
	switch s {
	case SourceManual, SourceRecycle:
		return true
	}
	return false
}

// ThreadStatus is the lifecycle of a peer-review thread.
type ThreadStatus string

const (
	// ThreadOpen — the thread is still an active discussion.
	ThreadOpen ThreadStatus = "open"
	// ThreadResolved — the discussion concluded.
	ThreadResolved ThreadStatus = "resolved"
)

// ValidThreadStatus reports whether s is a known thread status.
func ValidThreadStatus(s ThreadStatus) bool {
	switch s {
	case ThreadOpen, ThreadResolved:
		return true
	}
	return false
}

// IllustrationStatus is the lifecycle of an illustration request (plan §3.2
// B3): requested by a DevRel, worked by the assigned agent, accepted back by
// the requester.
type IllustrationStatus string

const (
	// IllustrationRequested — queued for the assigned agent.
	IllustrationRequested IllustrationStatus = "requested"
	// IllustrationInProgress — the assigned agent is working the item.
	IllustrationInProgress IllustrationStatus = "in_progress"
	// IllustrationDelivered — the agent delivered; awaiting the owner's call.
	IllustrationDelivered IllustrationStatus = "delivered"
	// IllustrationAccepted — the owner accepted the delivery.
	IllustrationAccepted IllustrationStatus = "accepted"
	// IllustrationCancelled — the owner cancelled the request.
	IllustrationCancelled IllustrationStatus = "cancelled"
	// IllustrationFailed — terminal: the fulfillment consumer exhausted its
	// capped retries without delivering (ISI-8133 S1). last_error records the
	// final failure so an exhausted request is visible in the queue/UI rather
	// than sitting forever at requested.
	IllustrationFailed IllustrationStatus = "failed"
)

// ValidIllustrationStatus reports whether s is a known illustration status.
func ValidIllustrationStatus(s IllustrationStatus) bool {
	switch s {
	case IllustrationRequested, IllustrationInProgress, IllustrationDelivered,
		IllustrationAccepted, IllustrationCancelled, IllustrationFailed:
		return true
	}
	return false
}

// DefaultAssigneeAgent is the agent persona a new agent request is assigned to
// when the caller does not name one (plan §3.2 B3: "request illustration"
// assigns the Graphic Designer; a kind=design request keeps that default).
const DefaultAssigneeAgent = "Graphic Designer"

// DefaultAssigneeForKind is the media persona a request of the given kind
// defaults to when the caller names no assignee (ISI-8367 WS-8): the first
// fulfillable directory persona whose MediaKinds cover the kind (a video request
// → the Video Creator), falling back to the Graphic Designer otherwise.
// Fulfillment routes by kind, not by the assignee label, so this only sets the
// queue the row lands in — but a kind-aware default keeps the stored assignee
// coherent with the fail-closed media guard (MediaFulfillableByLabel): an
// unassigned video request must not default to the design persona and then be
// rejected as an incoherent pair.
func DefaultAssigneeForKind(kind AgentRequestKind) string {
	for _, a := range DefaultAgentDirectory() {
		if !a.Fulfillable {
			continue
		}
		for _, k := range a.MediaKinds {
			if k == kind {
				return a.Label
			}
		}
	}
	return DefaultAssigneeAgent
}

// AgentRequestKind types an anchored work request by the agent discipline it
// routes to (ISI-7820 / ISI-7780 plan §6 P3). It is the generalization of the
// original illustration-only request: kind=design IS today's illustration flow,
// and the other kinds route the same anchored-work machinery to other agents.
type AgentRequestKind string

const (
	// KindDesign — an illustration/graphics request (the original flow;
	// defaults to the Graphic Designer). Back-compat: a request with no kind
	// is treated as design.
	KindDesign AgentRequestKind = "design"
	// KindContent — a writing/content request (e.g. the DevRel Writer).
	KindContent AgentRequestKind = "content"
	// KindReview — a review request (e.g. the Code Reviewer).
	KindReview AgentRequestKind = "review"
	// KindVideo — a video-creation request (the media Video Creator;
	// ISI-8354 Option C). Routes the same anchored-work machinery to the
	// media actor like KindDesign, but produces a video asset.
	KindVideo AgentRequestKind = "video"
	// KindGeneric — an untyped request routed purely by assigned agent.
	KindGeneric AgentRequestKind = "generic"
)

// ValidAgentRequestKind reports whether k is a known request kind.
func ValidAgentRequestKind(k AgentRequestKind) bool {
	switch k {
	case KindDesign, KindContent, KindReview, KindVideo, KindGeneric:
		return true
	}
	return false
}

// Content is one working draft in /content — the hub for recycled + manual
// content (ISI-7968). OwnerSubject is the tenancy key the Booth gate evaluates
// §6.3 against. The fields after Status are the ISI-7968 additions; they are
// optional and zero-valued for pre-redesign (manual) rows, which is how the
// model stays back-compatible with the original B3 web-UI documents.
//
// Content is the ContentDraft entity the ISI-7968 redesign refers to: there is
// one table (booth.contents) and one reader model for recycled + manual drafts,
// not a parallel ContentDraft table. Downstream workstreams (C2/C3/C5) deposit
// and read it through the ingest seam (booth/internal/content.Deposit).
type Content struct {
	ID           string        `json:"id"`
	OwnerSubject string        `json:"owner"`
	Title        string        `json:"title"`
	BodyMD       string        `json:"bodyMd"`
	Status       ContentStatus `json:"status"`

	// Source is how the draft entered /content; stamped by the ingest seam and
	// immutable thereafter. Empty is read back as SourceManual (back-compat).
	Source ContentSource `json:"source"`
	// Origin is where a recycled draft came from (nil for manual drafts); set
	// at ingest by C2, immutable thereafter.
	Origin *Origin `json:"origin,omitempty"`
	// TargetRepo / TargetPath name where the draft is destined to be published
	// (the file C3's PR writes). Empty until known.
	TargetRepo string `json:"targetRepo,omitempty"`
	TargetPath string `json:"targetPath,omitempty"`
	// BranchPrefix / BaseBranch carry the per-DevRel delivery route's publish
	// branch config (ISI-8066, ISI-8059 follow-up), stamped at deposit when a
	// route matches. Empty keeps the publisher's defaults ("content/" prefix,
	// "main" base), so pre-redesign and unrouted drafts are unaffected.
	BranchPrefix string `json:"branchPrefix,omitempty"`
	BaseBranch   string `json:"baseBranch,omitempty"`
	// ScrubFindings are secret/PII-scrub annotations populated by C2. C1 owns
	// only the column; the finding shape is intentionally minimal and additive.
	ScrubFindings []ScrubFinding `json:"scrubFindings,omitempty"`
	// PRURL is the publishing PR, back-filled by C3 when the draft is shipped.
	PRURL string `json:"prUrl,omitempty"`
	// SourceMD is the source text a recycled draft was generated from (the
	// pipeline Sample.Body), captured at ingest and immutable thereafter so a
	// reviewer compares against the exact material used rather than a live,
	// mutable GitHub issue (ISI-8056/B2). Empty for manual drafts.
	SourceMD string `json:"sourceMd,omitempty"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Origin locates the GitHub issue a recycled draft was generated from (C2).
type Origin struct {
	Repo  string `json:"repo"`            // "owner/name"
	Issue int    `json:"issue,omitempty"` // issue number, 0 if not issue-scoped
	// Format is the resolved output format (writer style) this draft was
	// generated for — part of the dedup key so one issue labelled for several
	// formats (recycle:blog + recycle:short) yields one draft PER format rather
	// than collapsing to one (ISI-8124). Empty for manual drafts and for recycle
	// drafts deposited before formats were part of the key.
	Format string `json:"format,omitempty"`
}

// Severity values a ScrubFinding carries. These mirror the generation-side
// checker (app/internal/pipeline.SeverityBlock/SeverityWarn) but are redeclared
// here so app/content — the package shared by Booth and the operator — needs no
// operator-internal import. One reconciled policy spans both gates (ISI-8053):
//   - SeverityBlock: a hard block. Gates publish until an authorized reviewer
//     explicitly waives it (or it is resolved by a re-scrub that drops it).
//   - SeverityWarn: advisory only. Surfaced on the draft and optionally
//     waivable, but NEVER blocks publish.
//
// Any other (empty/unknown) severity is treated as blocking — fail-closed, so a
// malformed or unlabelled finding is never silently published over.
const (
	SeverityBlock = "block"
	SeverityWarn  = "warn"
)

// ScrubFinding is one secret/PII-scrub annotation on a draft body. C2 owns the
// detection and populates these; C1 defines a minimal, forward-compatible shape
// so the column exists and round-trips. Anchor pins the finding to BodyMD when
// the finding is span-local (nil for document-level findings).
//
// Waived/WaivedBy are the C3/C4 gate contract (ISI-7970): a block-severity
// finding blocks the approval→publish terminal action until it is RESOLVED or
// explicitly WAIVED; a warn-severity finding is advisory and never blocks
// (ISI-8053). "Resolved" is removal — C2/C4 re-scrub a fixed body and the
// finding drops out of the slice. "Waived" is an explicit, attributable
// keep-but-accept decision a reviewer records through C4's review UX. Both are
// additive JSONB fields (scrub_findings round-trips the whole struct), so no
// migration is needed and pre-ISI-7970 rows read back as unwaived. The gate is
// Blocks()/UnresolvedFindings().
type ScrubFinding struct {
	Rule     string  `json:"rule"`               // detector id, e.g. "aws-access-key"
	Severity string  `json:"severity,omitempty"` // SeverityBlock | SeverityWarn (empty => blocks, fail-closed)
	Message  string  `json:"message,omitempty"`  // human-readable detail
	Anchor   *Anchor `json:"anchor,omitempty"`   // span in BodyMD, if local
	// Waived marks the finding as explicitly accepted by a reviewer (C4), so it
	// no longer blocks publish. WaivedBy records who accepted it (§6.4 audit
	// anchor); set together with Waived.
	Waived   bool   `json:"waived,omitempty"`
	WaivedBy string `json:"waivedBy,omitempty"`
}

// Blocks reports whether this finding still gates the approval→publish action
// (ISI-7970 C3, reconciled ISI-8053). The policy matches the generation gate
// (app/internal/pipeline/checker: Passed=false only on a block-severity
// violation): a SeverityWarn finding is advisory and never blocks publish,
// while every other severity blocks until it is RESOLVED (removed from the
// slice by a re-scrub of a fixed body) or explicitly WAIVED by a reviewer.
// Fail-closed: an empty/unknown severity is treated as blocking, so nothing
// unlabelled is silently published over. A waived warn is a reviewer no-op for
// the gate (warn never blocked) but is still an allowed, attributable record.
func (f ScrubFinding) Blocks() bool { return f.Severity != SeverityWarn && !f.Waived }

// UnresolvedFindings returns the subset of findings that still block publish
// (every finding for which Blocks() is true: unwaived block/unknown severity;
// warn is excluded as advisory). An empty result means the scrub gate is clear.
// It never returns the input slice, so callers can surface the blockers verbatim.
func UnresolvedFindings(findings []ScrubFinding) []ScrubFinding {
	var out []ScrubFinding
	for _, f := range findings {
		if f.Blocks() {
			out = append(out, f)
		}
	}
	return out
}

// ContentPatch is the set of mutable draft columns UpdateContent can set. A nil
// field keeps the stored value, so one struct serves both the interactive PUT
// (title/body/status) and the internal back-fill seams (target, scrubFindings,
// prUrl, status) C2/C3 call. Source and Origin are deliberately absent: they
// are stamped once at ingest and never patched.
type ContentPatch struct {
	Title         *string
	BodyMD        *string
	Status        *ContentStatus
	TargetRepo    *string
	TargetPath    *string
	BranchPrefix  *string
	BaseBranch    *string
	ScrubFindings []ScrubFinding // non-nil replaces the stored slice
	PRURL         *string

	// Author / AuthorRole attribute a revision captured when BodyMD actually
	// changes (ISI-8179 S1); they are ignored when the body is unchanged (no
	// revision is captured) or unset (recorded empty). Summary is an optional
	// human label for that captured revision — e.g. the restore note
	// RestoreRevision sets. These never touch a contents column.
	Author     string
	AuthorRole string
	Summary    *string

	// ExpectUpdatedAt, when non-nil, turns the write into an optimistic-lock
	// CAS: the UPDATE only fires if the row's updated_at still equals this
	// value, else UpdateContent returns ErrConflict. It lets a read-modify-write
	// caller (C4 WaiveFinding) detect a racing full-slice writer (C2 Backfill
	// re-scrub) instead of silently clobbering it. Nil keeps last-writer-wins.
	ExpectUpdatedAt *time.Time
}

// Anchor pins a comment (or illustration request) to a text range of the
// document body: inclusive start / exclusive end character offsets into BodyMD
// plus the quoted span, so the anchor still renders meaningfully after minor
// edits (Google-Docs-style inline comments, plan §3.2 B3).
type Anchor struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Quote string `json:"quote,omitempty"`
	// Stale marks an anchor the remapping engine could no longer place after a
	// body edit — the quoted span was deleted or rewritten (ISI-8180 S2). The
	// thread/finding is kept (never deleted) but flagged so the UI shows it as
	// orphaned instead of pointing at the wrong text. A later edit that
	// reintroduces the quote clears the flag.
	Stale bool `json:"stale,omitempty"`
}

// MentionKind distinguishes the two directory namespaces a mention can target
// (plan §6 P2): an agent persona or a human person.
type MentionKind string

const (
	// MentionAgent references an agent persona (URI scheme agent://). A bare
	// agent mention only notifies in P2; P3 turns it into tracked work.
	MentionAgent MentionKind = "agent"
	// MentionPerson references a human user (URI scheme person://).
	MentionPerson MentionKind = "person"
)

// ValidMentionKind reports whether k is a known mention namespace.
func ValidMentionKind(k MentionKind) bool {
	switch k {
	case MentionAgent, MentionPerson:
		return true
	}
	return false
}

// Mention is a structured reference to an agent or person embedded in a comment
// body (plan §6 P2). It is persisted as a span alongside the prose so P3 can
// resolve mentions to tracked work server-side WITHOUT re-parsing the markdown:
// Kind+Ref name the directory entry, Label is the display name captured at
// mention time, and [Start,End) are character offsets into Body pointing at the
// `[@Label](<kind>://<ref>)` machine form.
type Mention struct {
	Kind  MentionKind `json:"kind"`
	Ref   string      `json:"ref"`
	Label string      `json:"label"`
	Start int         `json:"start"`
	End   int         `json:"end"`
}

// AgentOutput marks what a directory persona produces. The comment-assign hook
// (ISI-8262) always spawns a kind=generic request the operator's
// ContentFulfiller satisfies with PROSE; a media persona would get wrong-type
// prose posted back into the thread and the comment auto-resolved (ISI-8287,
// follow-up from the ISI-8281 requeue-storm investigation — confusing, not a
// crash). Text personas are fulfillable through that path today; media personas
// are not (there is no comment→media fulfiller yet).
type AgentOutput string

const (
	AgentOutputText  AgentOutput = "text"
	AgentOutputMedia AgentOutput = "media"
)

// AgentMention is one entry in the agent half of the @mention directory (plan
// §6 P2). Ref is the stable id used in the agent://<ref> URI and the one P3
// resolves to an AgentRequest; Label is the display name. Produces (ISI-8287)
// is what the persona emits, so the comment-assign path can refuse an assignee
// it cannot fulfill and the directory endpoint can disable it client-side.
//
// MediaKinds + Fulfillable (ISI-8367 WS-8) are the media-assignee capability
// signal: MediaKinds is the set of AgentRequestKind media disciplines the
// persona produces (empty for a text persona), and Fulfillable reports whether
// a live fulfiller services that output today. Together they let the request
// dialog populate an assignee dropdown with only the media personas that can
// actually service the request (design-capable + fulfillable) and let the
// create path fail closed on an assignee/kind pair with no live fulfiller
// (MediaFulfillableByLabel), mirroring the comment-assign guard (ISI-8287).
type AgentMention struct {
	Ref         string             `json:"ref"`
	Label       string             `json:"label"`
	Produces    AgentOutput        `json:"produces,omitempty"`
	MediaKinds  []AgentRequestKind `json:"mediaKinds,omitempty"`
	Fulfillable bool               `json:"fulfillable"`
}

// DefaultAgentDirectory is the board-approved set of agent personas the first
// `@` offers (plan §6 P2): Graphic Designer, Content Writer, Video Creator,
// Code Reviewer. Kept here, in the domain, so the directory endpoint (P2) and
// the mention→AgentRequest resolver (P3) share one source of truth for the
// agent://<ref> namespace. The Graphic Designer ref aligns with
// DefaultAssigneeAgent, the existing illustration-request assignee.
//
// The two media personas carry their MediaKinds + Fulfillable=true now that the
// full video media path is wired (ISI-8354 WS-1..7): Graphic Designer serves
// KindDesign, Video Creator serves KindVideo, and the single MediaFulfiller
// routes both media kinds to the baked media actor (skillForKind, ISI-8360).
// The text personas carry no MediaKinds (they can't be media-assigned) but stay
// Fulfillable through the comment-assign ContentFulfiller (ISI-8262).
func DefaultAgentDirectory() []AgentMention {
	return []AgentMention{
		{Ref: "graphic-designer", Label: DefaultAssigneeAgent, Produces: AgentOutputMedia, MediaKinds: []AgentRequestKind{KindDesign}, Fulfillable: true},
		{Ref: "content-writer", Label: "Content Writer", Produces: AgentOutputText, Fulfillable: true},
		{Ref: "video-creator", Label: "Video Creator", Produces: AgentOutputMedia, MediaKinds: []AgentRequestKind{KindVideo}, Fulfillable: true},
		{Ref: "code-reviewer", Label: "Code Reviewer", Produces: AgentOutputText, Fulfillable: true},
	}
}

// MediaFulfillableByLabel is the fail-closed guard the illustration-request
// create path shares with the directory capability signal (ISI-8367 WS-8): it
// reports whether the agent persona identified by its display Label can produce
// a media asset of kind AND a live fulfiller services that kind (the persona's
// MediaKinds includes kind and it is Fulfillable). An assignee/kind pair that
// fails this — e.g. a KindVideo request aimed at the Graphic Designer, or any
// media kind aimed at a text persona — has no live fulfiller and is rejected
// rather than parked forever, mirroring the comment-assign guard (ISI-8287). An
// unknown label (a live CRD agent beyond the static directory) returns false:
// the dialog only offers directory personas, so an off-roster media assignee is
// treated as unfulfillable here too. Non-media kinds are not this guard's
// concern — the create path only consults it for media kinds.
func MediaFulfillableByLabel(label string, kind AgentRequestKind) bool {
	for _, a := range DefaultAgentDirectory() {
		if a.Label != label {
			continue
		}
		if !a.Fulfillable {
			return false
		}
		for _, k := range a.MediaKinds {
			if k == kind {
				return true
			}
		}
		return false
	}
	return false
}

// AgentMentionByRef returns the board-approved persona for ref. ok is false for
// an unknown ref — e.g. a live CRD agent beyond the static directory — which the
// comment-assign guard leaves unguarded (ISI-8287): the known media personas are
// the confusing case; mapping arbitrary agents to their ActorTemplate is the
// upgrade path.
func AgentMentionByRef(ref string) (AgentMention, bool) {
	for _, a := range DefaultAgentDirectory() {
		if a.Ref == ref {
			return a, true
		}
	}
	return AgentMention{}, false
}

// Comment is one anchored inline comment. AuthorSubject is who wrote it; the
// §6.3 gate reads the PARENT content's owner for visibility (peer review:
// anyone who can read the document can read and add comments). Mentions holds
// the structured @mention spans parsed from Body at write time (plan §6 P2).
type Comment struct {
	ID            string    `json:"id"`
	ContentID     string    `json:"contentId"`
	AuthorSubject string    `json:"author"`
	Body          string    `json:"body"`
	Anchor        Anchor    `json:"anchor"`
	Mentions      []Mention `json:"mentions,omitempty"`
	Resolved      bool      `json:"resolved"`
	CreatedAt     time.Time `json:"createdAt"`
	// ParentID links a reply to its root comment (ISI-8261 WS1, spec §2: every
	// comment is a thread; a reply is a child of the root). Empty on a root.
	ParentID string `json:"parentId,omitempty"`
	// Assignee is the one DevRel/Admin/Agent a thread (root) is handed to
	// (spec §4). Nil = unassigned. Only meaningful on a root comment.
	Assignee *Assignee `json:"assignee,omitempty"`
	// Replies are a root's ordered reply chain, oldest-first. Populated by the
	// list-comments-with-replies path (nested view); empty on a reply itself.
	Replies []Comment `json:"replies,omitempty"`
}

// Assignee is who a comment thread is handed to (ISI-8261 WS1, spec §4). Kind
// reuses the @mention namespace — MentionAgent for a specific agent persona,
// MentionPerson for a human (DevRel/Admin are person-role audiences, spec §4).
// Ref is the directory id (agent://<ref> / person://<ref>); Label is the display
// name captured at assign time. Assigning an agent is the hook WS2 dispatches on.
type Assignee struct {
	Kind  MentionKind `json:"kind"`
	Ref   string      `json:"ref"`
	Label string      `json:"label"`
}

// ReviewThread is one peer-review thread on a document. Messages carry the
// conversation; the gate returns threads with their messages attached.
type ReviewThread struct {
	ID        string          `json:"id"`
	ContentID string          `json:"contentId"`
	Subject   string          `json:"subject"`
	Status    ThreadStatus    `json:"status"`
	CreatedBy string          `json:"createdBy"`
	Messages  []ReviewMessage `json:"messages"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// ReviewMessage is one reply inside a peer-review thread. IsAgent marks a
// message authored by an agent — in particular the deliverable an assigned
// agent posts back into the thread when it completes an AgentRequest (ISI-7820
// result callback). Its inline rendering is ISI-7821 (P4); P3 only persists it.
type ReviewMessage struct {
	ID            string    `json:"id"`
	ThreadID      string    `json:"threadId"`
	AuthorSubject string    `json:"author"`
	Body          string    `json:"body"`
	IsAgent       bool      `json:"isAgent"`
	CreatedAt     time.Time `json:"createdAt"`
}

// ReviewVerdict is one reviewer's persisted ship/no-ship decision on a document
// (ISI-8280, spec §9 item 4 — replaces the ReviewPanel façade that only flipped
// the document status and persisted nothing). Rows are append-only so the full
// verdict history is retained; ListReviewVerdicts surfaces the latest verdict
// per reviewer for the panel. Verdict is one of "approved" | "changes-requested"
// | "commented".
type ReviewVerdict struct {
	ID              string    `json:"id"`
	ContentID       string    `json:"contentId"`
	ReviewerSubject string    `json:"reviewer"`
	Verdict         string    `json:"verdict"`
	Note            string    `json:"note"`
	CreatedAt       time.Time `json:"createdAt"`
}

// AgentRequest is one anchored, tracked work request routed to an agent's
// work-queue (ISI-7820; the generalization of the original illustration
// request, plan §3.2 B3 + §6 P3). Kind types the discipline (design/content/
// review/generic); kind=design reproduces the original illustration behavior.
// OwnerSubject is the requester; AssignedAgent is the agent persona working the
// item — the agent work queue (GET /v1/agent-requests?assignee=…) lists by it,
// and the gate treats the assignee as a §6.3 clause-2 owner of the work item.
// ThreadID, when set, links the request to the peer-review thread the mention
// was made in, so the agent's deliverable posts back into that same thread.
type AgentRequest struct {
	ID            string             `json:"id"`
	ContentID     string             `json:"contentId"`
	OwnerSubject  string             `json:"owner"`
	AssignedAgent string             `json:"assignedAgent"`
	Kind          AgentRequestKind   `json:"kind"`
	Status        IllustrationStatus `json:"status"`
	// Phase is the coarse, UI-facing substrate scheduling phase of an IN-FLIGHT
	// run (ISI-8313 / ISI-8260 §5), derived from Status via ActiveRunPhase:
	// `queued` (requested) or `running` (in_progress). Empty for every settled
	// request (delivered/accepted/failed/cancelled). It is the WS0 (ISI-8310)
	// source of truth the comment lifecycle chip reads for the Assigned-vs-Working
	// distinction instead of re-deriving the mapping from Status on the FE; the
	// chip falls back to Status for the terminal (Replied/Resolved/Failed) states.
	Phase    ActivePhase `json:"phase,omitempty"`
	Brief    string      `json:"brief"`
	Anchor   *Anchor     `json:"anchor,omitempty"`
	ThreadID string      `json:"threadId,omitempty"`
	// CommentID, when set, links the request to the COMMENT thread it was
	// dispatched from (ISI-8262 WS2): assigning an agent to a comment spawns a
	// request carrying this link, and on delivery the agent's reply posts back as
	// a child comment of CommentID and the comment is auto-resolved. Mutually
	// exclusive with ThreadID in practice — the comment-assignment path sets
	// CommentID, the review-thread/illustration path sets ThreadID. Empty for
	// every pre-ISI-8262 request (back-compat).
	CommentID string `json:"commentId,omitempty"`
	// RetryCount / LastError are the fulfillment consumer's retry bookkeeping
	// (ISI-8133 S1): each failed fulfillment increments RetryCount and records
	// LastError, until a caller-supplied cap moves the row to IllustrationFailed.
	// Zero/empty for requests that have never been through a failed fulfillment.
	RetryCount int    `json:"retryCount,omitempty"`
	LastError  string `json:"lastError,omitempty"`
	// Asset* are the first-class design-asset reference (ISI-8207, Phase 1 BE):
	// a delivered design persists its generated image as a stored blob served by
	// URL (AssetURL → GET /v1/attachments/{id}), NOT as base64 inlined in a
	// thread comment. AssetMime is the blob's content type; AssetWidth/Height are
	// the pixel dimensions when known. All empty/zero for text-only deliverables
	// and pre-ISI-8207 rows (back-compat). Serializing these into the content
	// read API + wiring the media actor to populate them is the sibling story.
	AssetURL    string `json:"assetUrl,omitempty"`
	AssetMime   string `json:"assetMime,omitempty"`
	AssetWidth  int    `json:"assetWidth,omitempty"`
	AssetHeight int    `json:"assetHeight,omitempty"`
	// RevisionNotes is the APPEND-ONLY history of owner request-changes rounds
	// (ISI-8230): each time the owner sends a delivered design back for rework
	// (delivered → requested) the feedback is appended here, so successive rework
	// rounds stay visible rather than overwriting one another. Empty for requests
	// that were never sent back. Oldest-first (append order). The same feedback is
	// also posted into the linked review thread for the human conversation; this
	// field is the request-scoped history the FE renders (WS3) without re-reading
	// the thread.
	RevisionNotes []RevisionNote `json:"revisionNotes,omitempty"`
	CreatedAt     time.Time      `json:"createdAt"`
	UpdatedAt     time.Time      `json:"updatedAt"`
}

// RevisionNote is one owner request-changes round on a delivered design
// (ISI-8230). Note is the reviewer's feedback; By is the owner subject that
// asked for the change; At is when. Appended to AgentRequest.RevisionNotes —
// never overwritten — so the rework history reads oldest-first.
type RevisionNote struct {
	Note string    `json:"note"`
	By   string    `json:"by"`
	At   time.Time `json:"at"`
}

// Attachment is one stored binary asset served by URL (ISI-8207, Phase 1 BE):
// the bytes of a delivered design live here (booth.attachments) rather than
// base64-inlined into a review-thread comment, which removes the data-URL
// truncation bug class (ISI-8177). ContentID scopes the blob to its draft for
// §6.3 authorization; Bytes is the raw image. The read model omits Bytes from
// JSON — the bytes are streamed by the serving route, never JSON-encoded.
type Attachment struct {
	ID        string    `json:"id"`
	ContentID string    `json:"contentId"`
	Mime      string    `json:"mime"`
	Width     int       `json:"width,omitempty"`
	Height    int       `json:"height,omitempty"`
	Bytes     []byte    `json:"-"`
	CreatedAt time.Time `json:"createdAt"`
}

// IllustrationRequest is the back-compat name for AgentRequest: the original
// illustration flow is an AgentRequest with Kind=design. Existing callers,
// tests, and the FE type keep compiling against this alias.
type IllustrationRequest = AgentRequest
