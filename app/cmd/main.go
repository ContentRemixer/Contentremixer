// The ContentRemixer operator manager (design §1): leader-elected manager,
// two reconcilers (ModelProfile, ReferenceRepo) and the admission webhook
// server for the two validating webhooks. The GitHub delivery receiver on
// :8443 is a separate non-admission HTTP server owned by subtask D.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
	"github.com/ContentRemixer/Contentremixer/app/internal/controller"
	"github.com/ContentRemixer/Contentremixer/app/internal/dispatch"
	"github.com/ContentRemixer/Contentremixer/app/internal/execmem"
	"github.com/ContentRemixer/Contentremixer/app/internal/fulfill"
	"github.com/ContentRemixer/Contentremixer/app/internal/githubapp"
	"github.com/ContentRemixer/Contentremixer/app/internal/githubapp/appauth"
	"github.com/ContentRemixer/Contentremixer/app/internal/litellm"
	"github.com/ContentRemixer/Contentremixer/app/internal/otelinit"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/analyzer"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/checker"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/checker/contentpolicy"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/gitsource"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/persona"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/pr"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/seo"
	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline/writer"
	"github.com/ContentRemixer/Contentremixer/app/internal/rag/embed"
	"github.com/ContentRemixer/Contentremixer/app/internal/rag/retrieve"
	"github.com/ContentRemixer/Contentremixer/app/internal/rag/store"
	opwebhook "github.com/ContentRemixer/Contentremixer/app/internal/webhook"
	"github.com/ContentRemixer/Contentremixer/app/memkeys"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

var version = "dev"

// webhookCertDir is where the admission webhook serving certs are mounted
// (tls.crt / tls.key). Overridable for envtest.
var webhookCertDir = "/tmp/k8s-webhook-server/serving-certs"

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(contentremixerv1alpha1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// recycleRunner adapts the webhook's RouteRunner hook to the Dispatcher seam
// (ISI-7393): it translates an enqueued RouteRequest into a runtime-agnostic
// dispatch.WorkOrder and hands it to the Dispatcher, which picks the strategy
// by actor template (content => inline pipeline, media => k8s-Job stub). The
// operator keeps no knowledge of which runtime ran it (ISI-7389 §4).
type recycleRunner struct {
	dispatcher *dispatch.Dispatcher
}

func (a recycleRunner) RunRoute(ctx context.Context, req githubapp.RouteRequest) error {
	wo := dispatch.WorkOrder{
		Repo:        req.Repo,
		IssueNumber: req.IssueNumber,
		Inputs: dispatch.Inputs{
			SourcePath:   req.SourcePath,
			Notes:        req.Notes,
			InputFormat:  req.Route.InputFormat,
			OutputFormat: req.Route.OutputFormat,
			Token:        req.Token,
			PRTarget:     req.PRTarget,
		},
		Skill:         req.Route.Skill,
		ActorTemplate: req.Route.ActorTemplate,
		// MemoryRef is set only for a DevRel-scoped run (ISI-8689 Gap A): the
		// webhook resolved the route's bound persona to its owner subject. For a
		// platform-owned run both are empty, so this is the zero MemoryRef the
		// pre-seam path produced and recycle:blog stays byte-for-byte unchanged.
		// The owner/persona flow to the deposit terminus's RouteResolver
		// (ISI-8059), which stamps the cross-repo destination.
		MemoryRef: dispatch.MemoryRef{
			Owner:   contentremixerv1alpha1.OwnerRef{Subject: req.OwnerSubject},
			Persona: req.PersonaName,
		},
	}
	runtime, err := a.dispatcher.Dispatch(ctx, wo)
	if err != nil {
		return err
	}
	logf.FromContext(ctx).Info("dispatched recycle run", "repo", wo.Repo, "issue", wo.IssueNumber,
		"template", wo.ActorTemplate, "skill", wo.Skill, "runtime", string(runtime))
	return nil
}

func main() {
	var metricsAddr string
	var probeAddr string
	var certDir string
	var githubWebhookAddr string
	var recycleCheckout string
	var litellmEndpoint string
	var pgvectorDSN string
	var personaNamespace string
	var contentStyleNamespace string
	var contentPolicyNamespace string
	var contentDSN string
	var recycleDraftOwner string
	var substrateEndpoint string
	var mediaActorImage string
	var mediaImageModel string
	var agentNamespace string
	var fulfillPollInterval time.Duration
	var fulfillMaxRetries int
	var fulfillConcurrency int
	var enableLeaderElection bool
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.StringVar(&certDir, "webhook-cert-path", webhookCertDir, "Directory containing tls.crt/tls.key for the admission webhook server.")
	flag.StringVar(&githubWebhookAddr, "github-webhook-bind-address", ":8443", "The address the GitHub delivery receiver binds to (TLS terminated at the Ingress).")
	flag.StringVar(&recycleCheckout, "recycle-checkout", os.Getenv("RECYCLE_CHECKOUT_PATH"),
		"Local checkout of the reference repo (content/, styles/) the pipeline reads. Empty keeps the receiver ack-only.")
	flag.StringVar(&litellmEndpoint, "litellm-endpoint", os.Getenv("LITELLM_ENDPOINT"),
		"LiteLLM gateway origin the writer generates through (e.g. http://litellm:4000). Required for recycle runs.")
	flag.StringVar(&pgvectorDSN, "pgvector-dsn", os.Getenv("PGVECTOR_DSN"),
		"Postgres/pgvector DSN for persona voice retrieval (P2-D). Empty disables persona conditioning (recycle runs stay style-only, Phase-1).")
	flag.StringVar(&personaNamespace, "persona-namespace", os.Getenv("PERSONA_NAMESPACE"),
		"Namespace DevRelPersona CRs live in, for write-time conditioning lookup. Defaults to the pod namespace (POD_NAMESPACE) when empty.")
	flag.StringVar(&contentStyleNamespace, "contentstyle-namespace", os.Getenv("CONTENTSTYLE_NAMESPACE"),
		"Namespace ContentStyle CRs (global output-format style guides) live in, for write-time style resolution (ISI-7965 W2). Defaults to the pod namespace (POD_NAMESPACE) when empty. Empty keeps the writer repo-file sourced (transitional).")
	flag.StringVar(&contentPolicyNamespace, "contentpolicy-namespace", os.Getenv("CONTENTPOLICY_NAMESPACE"),
		"Namespace ContentPolicy CRs (global scrub allowlist/severity config) live in, for Check-time policy resolution (ISI-8051). Defaults to the pod namespace (POD_NAMESPACE) when empty. Empty keeps the checker on its built-in default scrub policy.")
	flag.StringVar(&contentDSN, "content-dsn", os.Getenv("CONTENT_DSN"),
		"Postgres DSN for the booth.contents table the recycle pipeline deposits ContentDrafts into (C2, ISI-7969). Defaults to PGVECTOR_DSN (the same Postgres Booth uses for BOOTH_CONTENT_DSN) when unset. Empty keeps the recycle terminus on the pre-C2 open-a-PR path.")
	flag.StringVar(&recycleDraftOwner, "recycle-draft-owner", os.Getenv("RECYCLE_DRAFT_OWNER"),
		"Owner subject stamped on deposited recycle drafts (§6.3 tenant). Recycle runs are platform-owned, so this is a sentinel (default system:recycle, Admin-visible) or a DevRel subject. Never empty — an empty owner is invisible to everyone but an Admin and rejected by the ingest seam.")
	flag.StringVar(&substrateEndpoint, "substrate-endpoint", os.Getenv("SUBSTRATE_ENDPOINT"),
		"Substrate control-plane base URL (agentgateway front door, e.g. http://substrate.contentremixer.svc:8080). Set with --media-actor-image to flip the media template from a k8s-Job to a substrate actor (ISI-7397). Empty keeps the k8s-Job path.")
	flag.StringVar(&mediaActorImage, "media-actor-image", os.Getenv("MEDIA_ACTOR_IMAGE"),
		"Pinned media-actor workload image the substrate actor runs (ghcr.io/contentremixer/media-actor@sha256:…). Required alongside --substrate-endpoint to enable the substrate media path.")
	flag.StringVar(&mediaImageModel, "media-image-model", os.Getenv("MEDIA_IMAGE_MODEL"),
		"Default LiteLLM model alias the media actor's graphic skill generates illustrations through (ISI-8302), forwarded on spawn as MEDIA_IMAGE_MODEL. The `graphic` Agent CRD's modelProfile (when set, non-\"default\") overrides it. Empty keeps the skill on the captioned-card fallback.")
	flag.StringVar(&agentNamespace, "agent-namespace", os.Getenv("AGENT_NAMESPACE"),
		"Namespace Agent CRs live in, for resolving the `graphic` Agent's modelProfile override (ISI-8302). Defaults to the pod namespace (POD_NAMESPACE) when empty.")
	flag.DurationVar(&fulfillPollInterval, "fulfill-poll-interval", envDuration("FULFILL_POLL_INTERVAL", fulfill.DefaultPollInterval),
		"How often the fulfillment consumer (ISI-8135 S3) lists `requested` agent-requests to dispatch. Only active when the content DSN is set.")
	flag.IntVar(&fulfillMaxRetries, "fulfill-max-retries", envInt("FULFILL_MAX_RETRIES", fulfill.DefaultMaxRetries),
		"Capped-retry budget for the fulfillment consumer: a transient fulfiller failure is retried this many times before the request moves to `failed`.")
	flag.IntVar(&fulfillConcurrency, "fulfill-concurrency", envInt("FULFILL_CONCURRENCY", fulfill.DefaultConcurrency),
		"How many claimed `requested` rows the fulfillment consumer (ISI-8422) dispatches concurrently. The pool size IS the concurrent-actor (media Job) cap; size it to media-worker node capacity. 1 reproduces the pre-ISI-8422 serial loop.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", true,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	// ISI-7945: client-go's defaults (QPS 5 / Burst 10) are too low for this
	// operator's watch fan-out (ModelProfile, ReferenceRepo, DevRelPersona,
	// Agent, AgentTeam + Deployment/ConfigMap/Secret). When the k8squad-test
	// apiserver is slow under load, lease-renewal requests queue behind the
	// rate limiter and the renew deadline expires ("client rate limiter Wait
	// returned an error: context deadline exceeded" → leader election lost →
	// crash-loop). Raise QPS/Burst and widen the lease window so a slow
	// round-trip no longer drops leadership. All tunable without a rebuild.
	var kubeAPIQPS float64
	var kubeAPIBurst int
	var leaseDurationSec int
	var renewDeadlineSec int
	var retryPeriodSec int
	flag.Float64Var(&kubeAPIQPS, "kube-api-qps", envFloat("KUBE_API_QPS", 50),
		"Client-go QPS to the apiserver (default 50, up from client-go's 5).")
	flag.IntVar(&kubeAPIBurst, "kube-api-burst", envInt("KUBE_API_BURST", 100),
		"Client-go burst to the apiserver (default 100, up from client-go's 10).")
	flag.IntVar(&leaseDurationSec, "leader-elect-lease-duration", envInt("LEADER_ELECT_LEASE_DURATION_SEC", 60),
		"Leader-election lease duration in seconds (default 60, up from controller-runtime's 15).")
	flag.IntVar(&renewDeadlineSec, "leader-elect-renew-deadline", envInt("LEADER_ELECT_RENEW_DEADLINE_SEC", 40),
		"Leader-election renew deadline in seconds (default 40, up from controller-runtime's 10). Must be < lease duration.")
	flag.IntVar(&retryPeriodSec, "leader-elect-retry-period", envInt("LEADER_ELECT_RETRY_PERIOD_SEC", 8),
		"Leader-election retry period in seconds (default 8, up from controller-runtime's 2).")
	opts := zap.Options{Development: false}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	// C2 (ISI-7969): the content DSN defaults to the pgvector DSN — Booth's
	// BOOTH_CONTENT_DSN points at the same Postgres, so the operator already has
	// the credential — and the draft owner to an Admin-visible sentinel.
	if contentDSN == "" {
		contentDSN = pgvectorDSN
	}
	if recycleDraftOwner == "" {
		recycleDraftOwner = "system:recycle"
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// Wire OTLP export (O11y-4) before anything records telemetry. Opt-in via
	// OTEL_EXPORTER_OTLP_ENDPOINT; a no-op otherwise, so non-cluster runs are
	// unaffected. Non-blocking dials: an unreachable Collector never stalls boot.
	// The wiring is the shared otelinit helper (ISI-8323 A3) — identical for the
	// operator and the substrate control plane.
	otelShutdown, otelEnabled, err := otelinit.Setup(context.Background())
	if err != nil {
		setupLog.Error(err, "unable to set up OTLP export")
		os.Exit(1)
	}
	if otelEnabled {
		setupLog.Info("OTLP export enabled", "endpoint", os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	} else {
		setupLog.Info("OTLP export disabled (no OTEL_EXPORTER_OTLP_ENDPOINT); telemetry is a no-op")
	}

	// ISI-7945: lift client-go rate limits off the rest.Config before the
	// manager builds its clients, so cache sync and lease renewal share the
	// higher budget.
	restCfg := ctrl.GetConfigOrDie()
	restCfg.QPS = float32(kubeAPIQPS)
	restCfg.Burst = kubeAPIBurst

	leaseDuration := time.Duration(leaseDurationSec) * time.Second
	renewDeadline := time.Duration(renewDeadlineSec) * time.Second
	retryPeriod := time.Duration(retryPeriodSec) * time.Second

	mgr, err := ctrl.NewManager(restCfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		WebhookServer: webhook.NewServer(webhook.Options{
			CertDir: certDir,
		}),
		LeaderElection:   enableLeaderElection,
		LeaderElectionID: "contentremixer-operator.lock",
		LeaseDuration:    &leaseDuration,
		RenewDeadline:    &renewDeadline,
		RetryPeriod:      &retryPeriod,
	})
	setupLog.Info("manager client-go tuning",
		"qps", kubeAPIQPS, "burst", kubeAPIBurst,
		"leaseDuration", leaseDuration, "renewDeadline", renewDeadline, "retryPeriod", retryPeriod)
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err := (&controller.ModelProfileReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "ModelProfile")
		os.Exit(1)
	}
	if err := (&controller.ReferenceRepoReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "ReferenceRepo")
		os.Exit(1)
	}
	if err := (&controller.DevRelPersonaReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "DevRelPersona")
		os.Exit(1)
	}

	mpValidator := &opwebhook.ModelProfileCustomValidator{Client: mgr.GetClient()}
	if err := mpValidator.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "ModelProfile")
		os.Exit(1)
	}
	rrValidator := &opwebhook.ReferenceRepoCustomValidator{}
	if err := rrValidator.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "ReferenceRepo")
		os.Exit(1)
	}
	dpValidator := &opwebhook.DevRelPersonaCustomValidator{}
	if err := dpValidator.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "DevRelPersona")
		os.Exit(1)
	}

	csValidator := &opwebhook.ContentStyleCustomValidator{Client: mgr.GetClient()}
	if err := csValidator.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "ContentStyle")
		os.Exit(1)
	}
	cpValidator := &opwebhook.ContentPolicyCustomValidator{Client: mgr.GetClient()}
	if err := cpValidator.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "ContentPolicy")
		os.Exit(1)
	}
	agValidator := &opwebhook.AgentCustomValidator{Client: mgr.GetClient()}
	if err := agValidator.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "Agent")
		os.Exit(1)
	}
	atValidator := &opwebhook.AgentTeamCustomValidator{Client: mgr.GetClient()}
	if err := atValidator.SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "AgentTeam")
		os.Exit(1)
	}
	// +kubebuilder:scaffold:builder

	// One signal-aware context drives startup dials (pgvector) and the manager.
	runCtx := ctrl.SetupSignalHandler()

	// GitHub delivery receiver (subtask D): non-admission HTTP server behind
	// the TLS Ingress, acks recycle:* issues with labelRoutes-resolved
	// formats. When a checkout + LiteLLM endpoint are configured, matched
	// routes also execute the recycle pipeline (E–H: analyzer → writer →
	// checker → PR assembly) on the run worker.
	ghServer := &githubapp.Server{Addr: githubWebhookAddr, Client: mgr.GetClient()}
	// DevRel-scoped recycle (ISI-8689 Gap A): resolve a route's bound persona to
	// its owner subject off the same persona namespace the writer conditioner and
	// delivery-route resolver use. A route with no persona binding stays
	// platform-owned, so this is inert for recycle:blog. No namespace => unwired
	// (every route platform-owned), the fail-safe default.
	if nsForPersona := personaNamespace; nsForPersona != "" || os.Getenv("POD_NAMESPACE") != "" {
		if nsForPersona == "" {
			nsForPersona = os.Getenv("POD_NAMESPACE")
		}
		ghServer.Personas = &githubapp.CRPersonaOwnerResolver{Reader: mgr.GetClient(), Namespace: nsForPersona}
		setupLog.Info("devrel-scoped recycle enabled", "personaNamespace", nsForPersona)
	}
	// GitHub App auth (ISI-7836): when the github-app Secret is projected
	// (GITHUB_APP_ID + GITHUB_APP_PRIVATE_KEY), mint installation tokens for
	// ReferenceRepos that omit spec.tokenRef. Configured-but-invalid fails loud;
	// unset leaves the operator PAT-only (every repo must carry a tokenRef).
	if appID := strings.TrimSpace(os.Getenv("GITHUB_APP_ID")); appID != "" {
		minter, err := appauth.New(appID, []byte(os.Getenv("GITHUB_APP_PRIVATE_KEY")))
		if err != nil {
			setupLog.Error(err, "GITHUB_APP_ID set but App private key is invalid")
			os.Exit(1)
		}
		ghServer.AppTokens = minter
		setupLog.Info("GitHub App auth enabled", "appID", appID)
	}
	if recycleCheckout != "" && litellmEndpoint != "" {
		// ISI-8123 S1: the analyzer resolves its content-source FS per
		// reference repo (owner/name → <base>/<owner>/<name>, falling back to the
		// base checkout), while the writer keeps a stable FS PINNED to the base
		// checkout for its skill-pack / asset reads (operator/code-repo assets;
		// the style guide is the ContentStyle CR, not a repo file — ISI-7979).
		// The two FS handles are deliberately separate so a per-webhook content
		// clone (S2, ISI-8159) never repoints the writer's skills. In the
		// single-repo deployment both root at RECYCLE_CHECKOUT_PATH, so behavior
		// is byte-for-byte unchanged.
		sourceResolver := &analyzer.LocalFSResolver{Base: recycleCheckout}
		writerFS := &analyzer.LocalFS{Root: recycleCheckout}
		gatewayClient := &litellm.Client{
			BaseURL:      litellmEndpoint,
			APIKey:       os.Getenv("LITELLM_API_KEY"),
			DefaultModel: os.Getenv("LITELLM_DEFAULT_MODEL"),
		}
		runWriter := &writer.Writer{
			FS:       writerFS,
			Generate: writer.LiteLLMGenerator(gatewayClient),
		}
		// ISI-7965 W2: the writer resolves the output-format style guide from
		// ContentStyle CRs (Admin-owned, GLOBAL scope) via the manager's cached
		// client, with the repo styles/<format>.md file as the transitional
		// fallback — fail-closed only when neither yields. An unset namespace
		// keeps the writer repo-file sourced (Phase-1).
		nsForStyle := contentStyleNamespace
		if nsForStyle == "" {
			nsForStyle = os.Getenv("POD_NAMESPACE")
		}
		if nsForStyle != "" {
			runWriter.Styles = &writer.ContentStyleResolver{Reader: mgr.GetClient(), Namespace: nsForStyle}
			setupLog.Info("contentstyle CR style resolution enabled", "namespace", nsForStyle)
		} else {
			setupLog.Info("contentstyle CR style resolution disabled: no namespace (set --contentstyle-namespace or POD_NAMESPACE); writer stays repo-file sourced")
		}
		// P2-D persona conditioning (design §5): best-effort voice overlay,
		// wired only when a pgvector DSN is configured (ISI-7148 deploy). Without
		// it, runWriter.Conditioner stays nil and runs are style-only (Phase-1).
		if pgvectorDSN != "" {
			nsForPersona := personaNamespace
			if nsForPersona == "" {
				nsForPersona = os.Getenv("POD_NAMESPACE")
			}
			// EMBED_DIM (ISI-7504) must match the live embedder's native output
			// (bge-m3 = 1024) so the query vector dimension equals the store's
			// column dimension (store.go Query asserts len(vec) == s.dim); 0/unset
			// → store.DefaultDim (1536). The query vector is produced by
			// embed.NewLiteLLM below at the model's native dim, so there is no
			// separate embed-stage dim to thread on this query-only path.
			embedDim, _ := strconv.Atoi(os.Getenv("EMBED_DIM"))
			vstore, err := store.Open(runCtx, pgvectorDSN, embedDim)
			if err != nil {
				setupLog.Error(err, "persona conditioning disabled: cannot open pgvector store (runs stay style-only)")
			} else if nsForPersona == "" {
				setupLog.Info("persona conditioning disabled: no persona namespace (set --persona-namespace or POD_NAMESPACE)")
			} else {
				retriever := retrieve.New(embed.NewLiteLLM(gatewayClient, embed.Alias), vstore)
				runWriter.Conditioner = &persona.Conditioner{
					Provider:  &persona.CRPersonaProvider{Reader: mgr.GetClient(), Namespace: nsForPersona},
					Retriever: retriever,
				}
				setupLog.Info("persona conditioning enabled", "personaNamespace", nsForPersona)
			}
		}
		// Scrub gate (subtask G). Built-in default policy, optionally overlaid by
		// a live ContentPolicy CR (ISI-8051) so operators tune the allowlist /
		// severities without editing Go. An unset namespace keeps the built-in
		// defaults; a resolver read error fails open to them (the gate stays live).
		scrubChecker := checker.New()
		nsForPolicy := contentPolicyNamespace
		if nsForPolicy == "" {
			nsForPolicy = os.Getenv("POD_NAMESPACE")
		}
		if nsForPolicy != "" {
			scrubChecker.WithResolver(&contentpolicy.Resolver{Reader: mgr.GetClient(), Namespace: nsForPolicy})
			setupLog.Info("contentpolicy CR scrub resolution enabled", "namespace", nsForPolicy)
		} else {
			setupLog.Info("contentpolicy CR scrub resolution disabled: no namespace (set --contentpolicy-namespace or POD_NAMESPACE); checker stays on built-in defaults")
		}
		contentRunner := &pr.Runner{
			// ISI-8123 S2 (ISI-8159): clone/refresh the webhook repo's content
			// into its per-repo dir (<base>/<owner>/<name>) at request time, with
			// the per-repo credential threaded through Run, so the analyzer reads
			// that repo's own content instead of the single pre-boot checkout.
			// go-git (pure Go) — the distroless image has no git binary. Metrics
			// are a no-op until an OTLP exporter is wired (ISI-8137 pattern).
			Source:    &gitsource.Cloner{Base: recycleCheckout, Metrics: gitsource.DefaultMetrics()},
			Analyzer:  &analyzer.Analyzer{Resolver: sourceResolver},
			Writer:    runWriter,
			Checker:   scrubChecker,
			Assembler: &pr.Assembler{GitHub: &pr.GitHubClient{}},
			Comments:  &githubapp.GitHubClient{},
		}
		// C2 (ISI-7969): when a content DSN is configured, the recycle terminus
		// DEPOSITS a ContentDraft into /content (source=recycle) instead of
		// opening a PR — the scrubber's findings ride along as annotations, not a
		// fail-closed block. Without it, the terminus stays on the pre-C2
		// assemble-a-PR path (which C3 also reuses on approval), so an operator
		// without the DSN is byte-for-byte unchanged.
		if contentDSN != "" {
			contentStore, err := appcontent.Open(runCtx, contentDSN)
			if err != nil {
				setupLog.Error(err, "recycle deposit disabled: cannot open content store (terminus falls back to opening a PR)")
			} else {
				defer contentStore.Close()
				contentRunner.Deposit = contentStore
				contentRunner.DraftOwner = recycleDraftOwner
				// ISI-8063: the same store records pipeline-run state so runs
				// that never deposit a draft (hard failures / in-flight) surface
				// in the Requests view (B1), not only as a GitHub issue comment.
				contentRunner.Runs = contentStore
				setupLog.Info("recycle terminus deposits ContentDrafts", "draftOwner", recycleDraftOwner)
				// Per-DevRel delivery routes (ISI-8059): resolve the draft's
				// destination from the owning persona's spec.deliveryRoutes at
				// deposit, instead of defaulting destination = source. Degrades to
				// same-repo when no persona/route matches, so Phase-1 platform-owned
				// recycle runs are unchanged. Reads DevRelPersona from the persona
				// namespace (same resolution as the writer conditioner).
				nsForRoutes := personaNamespace
				if nsForRoutes == "" {
					nsForRoutes = os.Getenv("POD_NAMESPACE")
				}
				if nsForRoutes != "" {
					contentRunner.Routes = &persona.RouteResolver{Reader: mgr.GetClient(), Namespace: nsForRoutes}
					setupLog.Info("per-DevRel delivery routes enabled", "personaNamespace", nsForRoutes)
				}
				// Fulfillment consumer (ISI-8135 S3): the operator control loop that
				// turns queued @mention/content agent-requests (ISI-7820) into prose
				// posted back into the request's review thread — on our own substrate,
				// reusing this already-open content store. Gated on the SAME content
				// DSN as recycle-deposit (fail-safe: no DSN ⇒ no consumer). It runs the
				// publish-free ContentFulfiller (S2) over a PROSE writer; design
				// rows run the substrate media actor when it is wired (S4 /
				// ISI-8131, below) and stay parked otherwise.
				//
				// ISI-8277: the fulfiller MUST use writer.ProseWriter, NOT the recycle
				// runWriter. The recycle writer is format-routed — it fails closed on an
				// empty rc.OutputFormat (which fulfillRunContext never sets) and requires
				// a ContentStyle guide — so wiring it here parked EVERY content/review/
				// generic request before any prose was generated. ProseWriter reuses the
				// same LiteLLM Generator but gates on none of that.
				//
				// Correctness rests on the ATOMIC claim (S1 ClaimRequest), not a lock:
				// the loop is safe without leader election. Added as a manager Runnable
				// so it inherits the manager context (shutdown) and, because the
				// operator is leader-elected, runs on the leader — a bonus, not a need.
				// Design-kind (illustration) fulfillment (S4 / ISI-8131): wired to
				// the substrate media actor on the SAME --substrate-endpoint +
				// --media-actor-image as the recycle media flip below. nil when
				// unset — the fail-closed default that leaves design rows parked
				// (S4 AC3). Same token-projection ref as the recycle media path.
				var mediaFulfiller dispatch.Fulfiller
				if substrateEndpoint != "" && mediaActorImage != "" {
					// Model-backed graphic generation (ISI-8302): resolve the image
					// model alias the actor generates through. The default comes from
					// --media-image-model; the `graphic` Agent CRD's modelProfile (when
					// set and not "default") overrides it live per fulfillment. Empty =>
					// no model env => captioned-card fallback.
					nsForAgent := agentNamespace
					if nsForAgent == "" {
						nsForAgent = os.Getenv("POD_NAMESPACE")
					}
					// ISI-8602 (WS-7 flip): the fulfillment media path dispatches
					// through the frozen port, backend selected by DISPATCH_BACKEND —
					// empty/"inhouse" (the default + permanent fallback) runs our
					// batch/v1-Job substrate; "agentsubstrate" runs the adapter pinned
					// onto the SAME /v1/actors control plane (ISI-8581). NewDispatcher
					// wraps either backend in the WS-6 ObservingDispatcher so the run
					// signals are one backend-labelled series across the flip. A bad
					// backend name is a startup error; we fail closed (leave the media
					// path nil → design rows park, S4 AC3) rather than silently drop.
					dispatchBackend := strings.TrimSpace(os.Getenv("DISPATCH_BACKEND"))
					mediaDispatcher, derr := dispatch.NewDispatcher(dispatch.BackendConfig{
						Backend:           dispatchBackend,
						SubstrateEndpoint: substrateEndpoint,
					})
					if derr != nil {
						setupLog.Error(derr, "media dispatcher config invalid — fulfillment media path disabled",
							"backend", dispatchBackend)
					} else {
						mediaFulfiller = dispatch.MediaFulfiller{
							Dispatcher:     mediaDispatcher,
							Image:          mediaActorImage,
							TokenSecretRef: mediaTokenSecretRef(),
							Model:          graphicModelResolver(mgr.GetAPIReader(), nsForAgent, mediaImageModel),
							// ISI-8605 / ADR-0006: the illustration actor's lifecycle flows
							// through the execution-memory seam. NoOp when MEMKEYS_* is unset
							// (same condition as the recorder/recaller) → unchanged behavior.
							ExecMem: execmem.FromEnv(os.Getenv, "operator"),
						}
						backendLabel := dispatchBackend
						if backendLabel == "" {
							backendLabel = "inhouse"
						}
						setupLog.Info("fulfillment media path enabled (design-kind via substrate actor)",
							"endpoint", substrateEndpoint, "image", mediaActorImage, "backend", backendLabel,
							"defaultModel", mediaImageModel, "agentNamespace", nsForAgent)
					}
				}
				// ISI-8335 (plan §4.1): wrap each fulfiller with the dispatch
				// observability layer so the dispatched/unsatisfiable/error outcomes
				// land on the requests_total counter + dispatch span. The no_handler
				// (park) outcome is recorded directly by the consumer via
				// DispatchMetrics below — it has no fulfiller to wrap.
				// ISI-8277: use writer.ProseWriter (not runWriter) — the recycle writer
				// is format-routed and fails closed on content/review/generic kinds.
				dispatchLog := ctrl.Log.WithName("dispatch")
				dispatchMetrics := dispatch.DefaultMetrics()
				contentFulfiller := dispatch.InstrumentedFulfiller{
					Fulfiller: dispatch.ContentFulfiller{Writer: &writer.ProseWriter{Generate: writer.LiteLLMGenerator(gatewayClient)}},
					Target:    dispatch.TargetContentFulfiller,
					Metrics:   dispatchMetrics,
					Log:       dispatchLog,
				}
				var wrappedMediaFulfiller dispatch.Fulfiller
				if mediaFulfiller != nil {
					wrappedMediaFulfiller = dispatch.InstrumentedFulfiller{
						Fulfiller: mediaFulfiller,
						Target:    dispatch.TargetMediaActor,
						Metrics:   dispatchMetrics,
						Log:       dispatchLog,
					}
				}
				// ISI-8453 (WS B2): best-effort MemKeys recorder for delivered
				// work artifacts. nil when MEMKEYS_* is unset (e.g. before WS B5
				// wires the issuer secret + egress) → the consumer simply does not
				// record. Logging is left to the recorder's swallow path (nil slog).
				memkeysRecorder := memkeys.RecorderFromEnv(os.Getenv, "operator", nil)
				if memkeysRecorder != nil {
					setupLog.Info("MemKeys fact recording enabled", "subject", "operator")
				}
				// ISI-8454 (WS B3): best-effort MemKeys recaller for writer
				// conditioning — reads prior facts BEFORE generation. nil under the
				// same unset-MEMKEYS_* condition as the recorder → the consumer
				// generates cold. Debug logging via the controller logger's sink.
				memkeysRecaller := memkeys.RecallerFromEnv(os.Getenv, "operator", slog.Default())
				if memkeysRecaller != nil {
					setupLog.Info("MemKeys recall conditioning enabled", "subject", "operator")
				}
				consumer := &fulfill.Consumer{
					Store:           contentStore,
					Fulfiller:       contentFulfiller,
					MediaFulfiller:  wrappedMediaFulfiller,
					PollInterval:    fulfillPollInterval,
					MaxRetries:      fulfillMaxRetries,
					Concurrency:     fulfillConcurrency,
					Log:             ctrl.Log.WithName("fulfill"),
					Metrics:         fulfill.DefaultMetrics(),
					DispatchMetrics: dispatchMetrics,
					// ISI-8453 (WS B2): record delivered work artifacts in MemKeys.
					// nil (no MEMKEYS_* env, e.g. before WS B5) → no-op.
					Facts: memkeysRecorder,
					// ISI-8454 (WS B3): condition the writer on recalled prior work.
					// nil → cold generation (fail-open).
					Memory: memkeysRecaller,
				}
				if err := mgr.Add(consumer); err != nil {
					setupLog.Error(err, "unable to add fulfillment consumer")
					os.Exit(1)
				}
				setupLog.Info("fulfillment consumer enabled",
					"pollInterval", fulfillPollInterval, "maxRetries", fulfillMaxRetries, "concurrency", fulfillConcurrency)
			}
		}
		// SEO enrichment (ISI-7806): a bounded post-write LLM pass that fills
		// Mix.Meta (description/canonical_url/primary_keyword/tags + JSON-LD)
		// through the same gateway. Config-gated on SEO_OPTIMIZE_MODEL (the
		// LiteLLM alias to use; mirrors the BOOTH_STYLE_SYNTH_MODEL precedent):
		// unset leaves the stage unwired and runs are byte-for-byte as before.
		// DEGRADE-NEVER-FAIL, so it never gates a run even when enabled.
		if seoModel := strings.TrimSpace(os.Getenv("SEO_OPTIMIZE_MODEL")); seoModel != "" {
			contentRunner.SEO = seo.New(gatewayClient, seoModel, seo.Guard{})
			setupLog.Info("SEO optimizer enabled", "model", seoModel)
		}
		// Dispatcher seam (ISI-7393): content => inline pipeline, media =>
		// either the k8s-Job strategy (default) or the substrate-actor strategy
		// (ISI-7397 P1 flip), selected purely by config here. Because both media
		// strategies satisfy the same dispatch.Strategy interface, the flip is
		// this one map entry — zero control-plane diff above this line (ADR-1).
		var mediaStrategy dispatch.Strategy = dispatch.MediaStrategy{}
		if substrateEndpoint != "" && mediaActorImage != "" {
			mediaStrategy = dispatch.SubstrateStrategy{
				// ISI-8602 (WS-7): the recycle media path is NOT part of the
				// agentsubstrate cutover — it is pinned to the inhouse dispatcher
				// explicitly (never DISPATCH_BACKEND). Holding the port here only
				// shares awaitActor with the fulfillment path.
				Dispatcher: dispatch.NewInhouseDispatcher(dispatch.NewSubstrateClient(substrateEndpoint)),
				Image:      mediaActorImage,
				// The per-repo PAT is projected into the actor pod as a Secret
				// ref, never sent as a literal (contract §3.1). The ref names the
				// same media PAT Secret the Job launcher mounts; unset leaves the
				// actor record-only (smoke paths).
				TokenSecretRef: mediaTokenSecretRef(),
				// ISI-8605 / ADR-0006: persist the recycle media actor's lifecycle
				// through the execution-memory seam. NoOp when MEMKEYS_* is unset.
				ExecMem: execmem.FromEnv(os.Getenv, "operator"),
			}
			setupLog.Info("media template flipped to substrate actor", "endpoint", substrateEndpoint, "image", mediaActorImage)
		}
		dispatcher := dispatch.New(map[string]dispatch.Strategy{
			contentremixerv1alpha1.ActorTemplateContent: dispatch.ContentStrategy{Pipeline: contentRunner},
			contentremixerv1alpha1.ActorTemplateMedia:   mediaStrategy,
		})
		ghServer.Runner = recycleRunner{dispatcher: dispatcher}
		setupLog.Info("recycle pipeline enabled", "checkout", recycleCheckout, "litellm", litellmEndpoint)
	} else {
		setupLog.Info("recycle pipeline ack-only (set --recycle-checkout and --litellm-endpoint to enable runs)")
	}
	if err := mgr.Add(ghServer); err != nil {
		setupLog.Error(err, "unable to add GitHub webhook receiver")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager", "version", version)
	runErr := mgr.Start(runCtx)
	// Flush batched spans/metrics before exit. Use a fresh context: runCtx is
	// already cancelled by the signal that stopped the manager, so reusing it
	// would abort the export. Best-effort — log, never mask the run error.
	flushCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := otelShutdown(flushCtx); err != nil {
		setupLog.Error(err, "error flushing OTLP telemetry on shutdown")
	}
	if runErr != nil {
		setupLog.Error(runErr, "problem running manager")
		os.Exit(1)
	}
}

// mediaTokenSecretRef resolves the per-repo PAT Secret the substrate media actor
// projects for its flush-before-suspend push (contract §3.1). It reads
// MEDIA_TOKEN_SECRET_NAME / MEDIA_TOKEN_SECRET_KEY; when either is unset it
// returns nil (the actor records but cannot push — smoke paths). The token value
// itself never rides on the spawn body, only this reference.
func mediaTokenSecretRef() *dispatch.SecretRef {
	name := os.Getenv("MEDIA_TOKEN_SECRET_NAME")
	key := os.Getenv("MEDIA_TOKEN_SECRET_KEY")
	if name == "" || key == "" {
		return nil
	}
	return &dispatch.SecretRef{Name: name, Key: key}
}

// graphicModelResolver builds the MediaFulfiller.Model hook (ISI-8302): it
// returns the LiteLLM model alias the media actor's graphic skill generates
// through, resolving fresh on each design fulfillment. The default alias wins
// unless the `graphic` Agent CRD carries an explicit modelProfile override (a
// non-empty, non-"default" value — "default" stays on the operator default
// because the system-default ModelProfile is a text model, not an image one).
// A read error or no graphic Agent degrades to the default; an empty result
// (no default and no override) omits the model env, so the skill falls back to
// the captioned card (fail safe).
//
// The read uses the direct API reader, not the manager cache: design
// fulfillment is infrequent and this avoids a standing Agent informer in an
// operator that otherwise never watches Agents.
//
// ponytail: resolves per-fulfillment with a direct List; if design throughput
// ever grows hot, cache the alias with a short TTL rather than Listing each time.
func graphicModelResolver(reader client.Reader, namespace, defaultAlias string) func(context.Context) string {
	defaultAlias = strings.TrimSpace(defaultAlias)
	return func(ctx context.Context) string {
		if namespace == "" {
			return defaultAlias
		}
		var agents contentremixerv1alpha1.AgentList
		if err := reader.List(ctx, &agents, client.InNamespace(namespace)); err != nil {
			logf.FromContext(ctx).V(1).Info("graphic model resolve: list agents failed; using default",
				"err", err, "default", defaultAlias)
			return defaultAlias
		}
		for i := range agents.Items {
			a := &agents.Items[i]
			if a.Spec.SkillKind != contentremixerv1alpha1.SkillKindGraphic {
				continue
			}
			if mp := strings.TrimSpace(a.Spec.ModelProfile); mp != "" && mp != "default" {
				return mp
			}
			// A graphic Agent on the "default"/empty profile defers to the
			// operator default; keep scanning in case another graphic Agent
			// carries an explicit override.
		}
		return defaultAlias
	}
}

// envInt returns the integer value of env var key, or def when unset/unparseable.
func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// envFloat returns the float value of env var key, or def when unset/unparseable.
func envFloat(key string, def float64) float64 {
	if v := os.Getenv(key); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return def
}

// envDuration returns the duration value of env var key (e.g. "30s"), or def
// when unset/unparseable.
func envDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return def
}
