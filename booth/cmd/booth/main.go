// Command booth is the Booth API server: the single front door to the
// ContentRemixer CRs, enforcing the frozen design §6.3 authz predicate on every
// read and write (see internal/authz, internal/store).
//
// AuthN is the booth/auth provider (bcrypt user table + signed sessions, board
// decision #8a/#8b), bootstrapped from the k8s Secret via BootstrapFromEnv.
// AuthZ + the CR API are P3-1 (ISI-7149). Both live in this one module/binary.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	appv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	apptest "github.com/ContentRemixer/Contentremixer/app/contenttest"
	"github.com/ContentRemixer/Contentremixer/app/githubapp/appauth"
	"github.com/ContentRemixer/Contentremixer/app/memkeys"
	apppromote "github.com/ContentRemixer/Contentremixer/app/promote"

	"github.com/ContentRemixer/Contentremixer/app/review"

	"github.com/ContentRemixer/Contentremixer/booth/auth"
	"github.com/ContentRemixer/Contentremixer/booth/internal/approve"
	"github.com/ContentRemixer/Contentremixer/booth/internal/audit"
	"github.com/ContentRemixer/Contentremixer/booth/internal/content"
	"github.com/ContentRemixer/Contentremixer/booth/internal/contenttest"
	"github.com/ContentRemixer/Contentremixer/booth/internal/promote"
	"github.com/ContentRemixer/Contentremixer/booth/internal/scrapejobs"
	"github.com/ContentRemixer/Contentremixer/booth/internal/secrets"
	"github.com/ContentRemixer/Contentremixer/booth/internal/seed"
	"github.com/ContentRemixer/Contentremixer/booth/internal/seedissues"
	"github.com/ContentRemixer/Contentremixer/booth/internal/server"
	"github.com/ContentRemixer/Contentremixer/booth/internal/store"
	"github.com/ContentRemixer/Contentremixer/booth/internal/styleimport"
	"github.com/ContentRemixer/Contentremixer/booth/internal/teamengine"
	"github.com/ContentRemixer/Contentremixer/booth/internal/tutorialrun"
)

func main() {
	if err := run(); err != nil {
		slog.Error("booth exited with error", slog.Any("err", err))
		os.Exit(1)
	}
}

func run() error {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(log)

	// OpenTelemetry (ISI-8338, plan §4.5): wire the OTLP exporters + resource so
	// the otelhttp RED metrics/server spans below and the active_runs gauge
	// export to the in-cluster Collector. Opt-in on OTEL_EXPORTER_OTLP_ENDPOINT —
	// a cheap no-op when unset, so local/test runs are unchanged.
	otelShutdown, err := setupOTLP(context.Background(), log)
	if err != nil {
		return fmt.Errorf("setup OTLP: %w", err)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := otelShutdown(sctx); err != nil {
			log.Warn("OTLP shutdown flush failed", slog.Any("err", err))
		}
	}()

	namespace := envOr("BOOTH_NAMESPACE", "content-remixer")
	addr := envOr("BOOTH_ADDR", ":8080")

	// AuthN provider: bcrypt user table + signed sessions, seeded Admin from the
	// mounted Secret (fails closed on a missing signing key / seed credential).
	prov, err := auth.BootstrapFromEnv(os.Getenv)
	if err != nil {
		return fmt.Errorf("bootstrap auth: %w", err)
	}

	// Kubernetes client, using the Booth ServiceAccount's in-cluster config (or
	// the ambient kubeconfig when run out-of-cluster). Per design §6.2, per-user
	// scoping is NOT k8s RBAC — this one SA client serves all callers and the
	// Booth API does the tenancy filtering.
	cfg, err := config.GetConfig()
	if err != nil {
		return fmt.Errorf("load kube config: %w", err)
	}
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return fmt.Errorf("register client-go scheme: %w", err)
	}
	if err := appv1alpha1.AddToScheme(scheme); err != nil {
		return fmt.Errorf("register contentremixer scheme: %w", err)
	}
	k8s, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("build k8s client: %w", err)
	}

	auditor := audit.NewSlogLogger(log)
	st := store.New(k8s, namespace, auditor)

	// One-time style migration importer (ISI-7965 W3): env-gated boot seed,
	// same pattern as the DevRel seed user (booth/auth). While
	// BOOTH_STYLE_IMPORT_DIR is set, the markdown guides in that directory
	// stay the source of truth and are (re)applied to the ContentStyle CRs on
	// every boot — idempotent, so a partial failure simply retries next boot.
	// W5 removes the env var at cutover, after which the Admin UI owns the
	// guides.
	if dir := os.Getenv(styleimport.EnvImportDir); dir != "" {
		ictx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		res, err := styleimport.Import(ictx, k8s, namespace, dir, log)
		cancel()
		if err != nil {
			log.Error("style import failed", slog.Any("err", err))
		} else {
			log.Info("style import done",
				slog.Int("created", res.Created),
				slog.Int("updated", res.Updated),
				slog.Int("unchanged", res.Unchanged),
				slog.Int("missing", res.Missing))
		}
	}

	// Seed the default Agents + AgentTeams (ISI-7800 §6 / ISI-7802), create-if-
	// absent so admin edits are never clobbered. Best-effort: a failure (e.g. the
	// Booth SA's RBAC for the new kinds not yet applied) is logged, not fatal —
	// nothing reads AgentTeam until the P3 engine loader, so Booth still serves.
	if err := seed.Defaults(context.Background(), k8s, namespace, log); err != nil {
		log.Warn("agent/team seed incomplete", slog.Any("err", err))
	}

	// Scraper-review surface (ISI-7207): wired only when a Postgres DSN is
	// configured (the live pgvector PG, ISI-7148). Without it, Booth boots as the
	// CR-only API and the scrape routes are simply absent. The raw review store is
	// returned too so the content-test surface shares it (StyleProfile rows live
	// in the same review DB).
	scrape, reviewStore, cleanup, err := buildScrapeStore(k8s, namespace, auditor, log)
	if err != nil {
		return err
	}
	if cleanup != nil {
		defer cleanup()
	}

	// Content-collaboration surface (ISI-7208): wired only when a Postgres
	// DSN is configured (the live pgvector PG, ISI-7148). Without it, Booth
	// boots as the CR-only API and the content routes are simply absent.
	contentStore, err := buildContentStore(os.Getenv("BOOTH_CONTENT_DSN"), auditor, log)
	if err != nil {
		return err
	}
	// First-class "N agents working" metric (ISI-8338, plan §4.5): the
	// active_runs gauge mirrors the GET /v1/active-runs aggregate. Only when the
	// content store is wired (needs BOOTH_CONTENT_DSN); a no-op MeterProvider
	// (OTLP disabled) makes the registration itself a no-op.
	if contentStore != nil {
		if err := registerActiveRunsGauge(contentStore, log); err != nil {
			log.Warn("active_runs gauge registration failed", slog.Any("err", err))
		}
	}

	// ISI-8453 (WS B2): best-effort MemKeys recorder for pipeline work-done facts
	// (review request-changes feedback, publish). nil when MEMKEYS_* is unset
	// (e.g. before WS B5 wires the issuer secret + egress) → no recording. Set on
	// the content store here; the DraftGate gets the same recorder below.
	memkeysRecorder := memkeys.RecorderFromEnv(os.Getenv, "booth", log)
	if contentStore != nil && memkeysRecorder != nil {
		contentStore.Facts = memkeysRecorder
		log.Info("MemKeys fact recording enabled", slog.String("subject", "booth"))
	}

	// Interactive content-test + persona-validate surface (ISI-7359): wired only
	// when the review store (StyleProfile rows) AND a LiteLLM gateway are both
	// configured. Without either, the routes are absent.
	contentTestStore := buildContentTestStore(reviewStore, st, auditor, log)

	// Promotion-suggestion surface (ISI-7369): validated content → suggested
	// LinkedIn post. Same enablement gate as content-test (review store + LiteLLM).
	promoteStore := buildPromoteStore(reviewStore, st, auditor, log)

	// Dual-approval surface (ISI-7153, P3-5): in-Booth approve reflected onto the
	// GitHub PR. Enabled only when a per-repo PAT is configured; otherwise the
	// /v1/approve route is absent (the GitHub-side review gate still applies).
	approveStore := buildApproveStore(st, auditor, log)

	srv := server.New(prov, st, scrape, contentStore, contentTestStore, promoteStore, approveStore, log)
	// ISI-8455 (WS B4): MemKeys read client for the content "Prior work" panel.
	// Same MEMKEYS_* env as the recorder above; nil (unwired) leaves the panel
	// serving a quiet "history unavailable" response.
	if memkeysReader := memkeys.ClientFromEnv(os.Getenv, "booth"); memkeysReader != nil {
		srv = srv.WithMemKeys(memkeysReader)
		log.Info("MemKeys prior-work panel enabled", slog.String("subject", "booth"))
	}
	// Multi-skill tutorial orchestration (ISI-7152, P3-4). Runs in-process with
	// no external dependency, so it is always wired; the gate stamps RunContext.
	// Owner from the session and reuses the P3-1 §6.3 predicate.
	srv = srv.WithTutorialRuns(tutorialrun.New(tutorialrun.NewMemoryRepo(), teamengine.New(k8s, namespace), auditor))
	// Approval→publish terminal action (ISI-7970 C3). Needs the content store
	// (the draft) and a GitHub credential. Prefers a GitHub App (ISI-8691): a
	// routing publisher mints a per-destination installation token so a draft
	// targeting another org's repo (e.g. isItObservable/isitobservable-website)
	// opens its PR under that org's install, not ContentRemixer's. Falls back to
	// the single long-lived PAT when no App is configured. Wired only when a
	// credential is present, else POST /v1/content/{id}/publish is unmounted.
	if contentStore != nil {
		if publisher, how := buildPublisher(log); publisher != nil {
			gate := approve.NewDraftGate(contentStore, publisher, auditor)
			gate.Facts = memkeysRecorder // ISI-8453 (WS B2): record publishes; nil = no-op
			srv = srv.WithDraftPublish(gate)
			log.Info("approval→publish enabled", slog.String("credential", how))
		} else {
			log.Info("approval→publish disabled: no GitHub App (GITHUB_APP_ID/PRIVATE_KEY) or BOOTH_GITHUB_TOKEN configured")
		}
	}
	// Write-only Secret-write path for the reference-repo create flow (ISI-7776
	// W2). Reuses the Booth SA's k8s client + namespace; the Secret-write SA RBAC
	// is granted in deploy. Always wired — the create flow needs it to produce a
	// working tokenRef+webhookSecretRef with no kubectl step.
	srv = srv.WithReferenceRepoSecrets(secrets.New(k8s, namespace, auditor))
	// Template-issue seeding for onboarding (ISI-7896, W3). Reuses the Booth SA's
	// k8s client to read the ReferenceRepo CR + its PAT Secret, then seeds the
	// versioned pack into the repo. Admin-gated + idempotent; always wired.
	srv = srv.WithReferenceRepoSeeder(seedissues.New(k8s, namespace, auditor))
	// Read-only skill-pack discovery (ISI-7856): GET /v1/skillpacks lists the packs
	// under <BOOTH_SKILLS_DIR>/*/SKILL.md so the Agent "Skills…" editor suggests
	// real packs. The image COPYs the repo-root skills/ to /skills (see
	// booth/Dockerfile) and the deployment sets BOOTH_SKILLS_DIR=/skills.
	// Degrade-never: a missing directory just yields an empty catalog.
	srv = srv.WithSkillPacks(os.DirFS(envOr("BOOTH_SKILLS_DIR", "/skills")))

	// otelhttp (ISI-8338, plan §4.5): standard semconv RED metrics
	// (http.server.request.duration, http.server.active_requests) + server spans
	// on every API route — no custom metric names. Health probes are filtered
	// out so k8s liveness/readiness traffic doesn't skew the RED signals. A no-op
	// provider (OTLP disabled) makes this a thin pass-through.
	handler := otelhttp.NewHandler(srv.Handler(), "booth",
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/healthz" && r.URL.Path != "/readyz"
		}),
	)
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	log.Info("booth listening", slog.String("addr", addr), slog.String("namespace", namespace))
	return httpServer.ListenAndServe()
}

// buildScrapeStore wires the scraper-review gating store from env, or returns
// (nil, nil, nil, nil) when BOOTH_REVIEW_DSN is unset (feature off). It also
// returns the raw review store so the content-test surface can share it (the
// StyleProfile rows live in the same review DB); the returned cleanup closes the
// DB pools on shutdown.
func buildScrapeStore(k8s client.Client, namespace string, auditor audit.Logger, log *slog.Logger) (*scrapejobs.Store, *review.Store, func(), error) {
	dsn := os.Getenv("BOOTH_REVIEW_DSN")
	if dsn == "" {
		log.Info("scraper-review disabled: BOOTH_REVIEW_DSN not set")
		return nil, nil, nil, nil
	}
	ctx := context.Background()

	// Accept-time corpus sink: embed via LiteLLM + upsert into the persona
	// pgvector corpus (ISI-7146). Shares the same Postgres instance as review.
	// EMBED_DIM (ISI-7504) lets deploy match the live embedder's dimension
	// (bge-m3 = 1024) without a code change; 0/unset → store.DefaultDim (1536).
	embedDim, _ := strconv.Atoi(os.Getenv("EMBED_DIM"))
	corpus, err := review.NewCorpus(ctx, dsn,
		os.Getenv("BOOTH_LITELLM_URL"), os.Getenv("LITELLM_API_KEY"), embedDim)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open accept corpus: %w", err)
	}
	reviewStore, err := review.Open(ctx, dsn, review.WithCorpus(corpus))
	if err != nil {
		corpus.Close()
		return nil, nil, nil, fmt.Errorf("open review store: %w", err)
	}

	// ISI-8725: validate the `embed` route resolves and serves EMBED_DIM at boot
	// so a missing/misconfigured embedder surfaces ONCE here with an actionable
	// message rather than as an opaque per-accept 500 (ISI-8718). Non-fatal: a
	// transient gateway blip at boot must not crashloop Booth and take down the
	// list/review flows that need no embedder — but the WARN is loud and names
	// the fix (the chart now ships the `embed` ModelProfile; EMBED_DIM must match
	// the served model's output dimension).
	probeCtx, probeCancel := context.WithTimeout(ctx, 30*time.Second)
	if perr := corpus.Probe(probeCtx); perr != nil {
		log.Warn("accept-time embedder probe FAILED — accepting a source will 500 until fixed; "+
			"check the `embed` LiteLLM route resolves and serves EMBED_DIM",
			slog.Int("embedDim", embedDim), slog.Any("err", perr))
	} else {
		log.Info("accept-time embedder probe OK", slog.Int("embedDim", embedDim))
	}
	probeCancel()

	launcher := &scrapejobs.K8sLauncher{
		Client:         k8s,
		Namespace:      namespace,
		Image:          os.Getenv("BOOTH_SCRAPER_IMAGE"),
		ServiceAccount: envOr("BOOTH_SCRAPER_SA", "booth-scraper"),
		DSNSecretName:  envOr("BOOTH_REVIEW_DSN_SECRET_NAME", "booth-review-dsn"),
		DSNSecretKey:   envOr("BOOTH_REVIEW_DSN_SECRET_KEY", "dsn"),
	}
	cleanup := func() {
		reviewStore.Close()
		corpus.Close()
	}
	log.Info("scraper-review enabled")
	return scrapejobs.New(reviewStore, launcher, auditor), reviewStore, cleanup, nil
}

// buildContentTestStore wires the interactive content-test + persona-validate
// gating store (ISI-7359). It needs the review store (StyleProfile persistence)
// AND a LiteLLM gateway (the generator); with either absent the routes are
// unmounted. The per-subject rate guard caps BOOTH_CONTENT_TEST_RATE_PER_MIN
// generations/minute (default 10; <=0 disables). BOOTH_CONTENT_TEST_MODEL pins
// the model alias (empty = gateway default).
func buildContentTestStore(reviewStore *review.Store, st *store.Store, auditor audit.Logger, log *slog.Logger) *contenttest.Store {
	litellmURL := os.Getenv("BOOTH_LITELLM_URL")
	if reviewStore == nil || litellmURL == "" {
		log.Info("content-test disabled: needs BOOTH_REVIEW_DSN and BOOTH_LITELLM_URL")
		return nil
	}
	runner := apptest.NewRunner(litellmURL, os.Getenv("LITELLM_API_KEY"), os.Getenv("BOOTH_CONTENT_TEST_MODEL"))
	limiter := contenttest.NewLimiter(envIntOr("BOOTH_CONTENT_TEST_RATE_PER_MIN", 10), time.Minute)
	// D3 style-recognition synthesizer (ISI-7358) wired behind the same gateway
	// so the onboarding wizard (O6→O7, ISI-7361 D6) can synthesize + review a
	// style profile over HTTP. NewDefaultSynthesizer expresses the rate/cost
	// guard as primitives (0 = package defaults) so Booth need not import
	// app/internal/pipeline/style. BOOTH_STYLE_SYNTH_MODEL pins the model alias
	// (empty = gateway default); BOOTH_STYLE_SYNTH_MIN_INTERVAL_SEC overrides the
	// re-synthesis guard interval (0 = default).
	synth := review.NewDefaultSynthesizer(
		reviewStore, litellmURL, os.Getenv("LITELLM_API_KEY"), os.Getenv("BOOTH_STYLE_SYNTH_MODEL"),
		time.Duration(envIntOr("BOOTH_STYLE_SYNTH_MIN_INTERVAL_SEC", 0))*time.Second, 0, 0,
	)
	log.Info("content-test + style synthesis enabled")
	return contenttest.New(reviewStore, st, runner, synth, limiter, auditor)
}

// buildPromoteStore wires the promotion-suggestion gating store (ISI-7369). Like
// content-test it needs the review store (StyleProfile persistence) AND a LiteLLM
// gateway (the generator); with either absent the route is unmounted. The
// per-subject rate guard caps BOOTH_PROMOTE_RATE_PER_MIN generations/minute
// (default 10; <=0 disables) — it reuses contenttest.Limiter, the one in-memory
// sliding-window guard. BOOTH_PROMOTE_MODEL pins the model alias (empty =
// gateway default).
func buildPromoteStore(reviewStore *review.Store, st *store.Store, auditor audit.Logger, log *slog.Logger) *promote.Store {
	litellmURL := os.Getenv("BOOTH_LITELLM_URL")
	if reviewStore == nil || litellmURL == "" {
		log.Info("promote disabled: needs BOOTH_REVIEW_DSN and BOOTH_LITELLM_URL")
		return nil
	}
	w := apppromote.NewWriter(litellmURL, os.Getenv("LITELLM_API_KEY"), os.Getenv("BOOTH_PROMOTE_MODEL"))
	limiter := contenttest.NewLimiter(envIntOr("BOOTH_PROMOTE_RATE_PER_MIN", 10), time.Minute)
	log.Info("promote enabled")
	return promote.New(reviewStore, st, w, limiter, auditor)
}

// buildApproveStore wires the dual-approval gating store (ISI-7153, P3-5). It
// needs a per-repo GitHub PAT (BOOTH_GITHUB_TOKEN) to reflect approvals onto
// PRs; without it the /v1/approve route is unmounted and the GitHub-side review
// gate stands alone. BOOTH_GITHUB_API_URL overrides the REST base (GitHub
// Enterprise); empty → public GitHub. The persona store (always built) is the
// §6.3 authorization anchor.
func buildApproveStore(st *store.Store, auditor audit.Logger, log *slog.Logger) *approve.Store {
	token := os.Getenv("BOOTH_GITHUB_TOKEN")
	if token == "" {
		log.Info("dual-approval disabled: BOOTH_GITHUB_TOKEN not set")
		return nil
	}
	refl := approve.NewGitHubReflector(token, os.Getenv("BOOTH_GITHUB_API_URL"))
	log.Info("dual-approval enabled")
	return approve.New(st, refl, auditor)
}

// buildPublisher chooses the approval→publish GitHub credential (ISI-8691). It
// prefers a GitHub App: when GITHUB_APP_ID + GITHUB_APP_PRIVATE_KEY are set it
// builds an appauth.Minter and a per-owner routing publisher from
// BOOTH_GITHUB_INSTALL_MAP (e.g. "ContentRemixer=188677949,isItObservable=198953779"),
// so cross-repo publishes mint a token under the destination org's install. It
// falls back to the single long-lived PAT (BOOTH_GITHUB_TOKEN) when no App is
// configured, preserving current single-org behavior. Returns (nil, "") when
// neither credential is present. The second result labels which was chosen for
// the startup log.
func buildPublisher(log *slog.Logger) (approve.Publisher, string) {
	apiURL := os.Getenv("BOOTH_GITHUB_API_URL")
	appID := os.Getenv("GITHUB_APP_ID")
	pem := os.Getenv("GITHUB_APP_PRIVATE_KEY")
	if appID != "" && pem != "" {
		installs, err := approve.ParseInstallMap(os.Getenv("BOOTH_GITHUB_INSTALL_MAP"))
		switch {
		case err != nil:
			log.Error("approval→publish: invalid BOOTH_GITHUB_INSTALL_MAP; GitHub App publisher not wired", slog.Any("err", err))
		case len(installs) == 0:
			log.Error("approval→publish: BOOTH_GITHUB_INSTALL_MAP empty; GitHub App publisher needs owner→install mappings")
		default:
			minter, err := appauth.New(appID, []byte(pem))
			if err != nil {
				log.Error("approval→publish: building GitHub App minter", slog.Any("err", err))
			} else {
				if apiURL != "" {
					minter.BaseURL = apiURL // keep the token-exchange base in sync with the REST base (GH Enterprise/tests)
				}
				return approve.NewRoutingPublisher(minter, installs, apiURL), "github-app"
			}
		}
	}
	if token := os.Getenv("BOOTH_GITHUB_TOKEN"); token != "" {
		return approve.NewGitHubPublisher(token, apiURL), "pat"
	}
	return nil, ""
}

// buildContentStore wires the content-collaboration gating store from a
// DSN, or returns (nil, nil) when dsn is empty (feature off).
func buildContentStore(dsn string, auditor audit.Logger, log *slog.Logger) (*content.Store, error) {
	if dsn == "" {
		log.Info("content collaboration disabled: BOOTH_CONTENT_DSN not set")
		return nil, nil
	}
	repo, err := appcontent.Open(context.Background(), dsn)
	if err != nil {
		return nil, fmt.Errorf("open content store: %w", err)
	}
	return content.New(repo, auditor), nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// envIntOr parses key as an int, falling back to def when unset or malformed.
func envIntOr(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}
