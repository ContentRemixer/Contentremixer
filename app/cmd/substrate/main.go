// Command substrate is the in-repo substrate control plane (ISI-7507, board
// fork option B). It serves the actor-lifecycle HTTP contract
// (docs/substrate/control-plane-contract.md §3) over a durable Postgres store,
// running each actor as a Kubernetes Job of its template image. It is the
// backend the agentgateway front door (deploy/base/substrate) fronts and the
// endpoint the ISI-7397 SubstrateStrategy targets.
//
// Config (env):
//
//	SUBSTRATE_ADDR            listen address (default ":8080")
//	SUBSTRATE_STORE_DSN       Postgres DSN for the durable actor store (required)
//	SUBSTRATE_NAMESPACE       namespace to create actor Jobs in (default "contentremixer")
//	SUBSTRATE_ACTOR_SA        ServiceAccount the actor Jobs run as (optional)
//	SUBSTRATE_RESULT_TOKEN    shared bearer the actor /result callback must present
//	                          (ISI-8151); empty disables the endpoint (fail-closed)
//	SUBSTRATE_RESULT_ENDPOINT base URL injected into actors for the /result
//	                          callback (default the in-cluster Service)
//	SUBSTRATE_RESULT_TOKEN_SECRET_NAME  Secret projected into actor Jobs as the
//	                          SUBSTRATE_RESULT_TOKEN env (the shared bearer)
//	SUBSTRATE_RESULT_TOKEN_SECRET_KEY   key within that Secret (default "token")
//	LITELLM_ENDPOINT          LiteLLM gateway origin injected into media actor
//	                          Jobs as LITELLM_ENDPOINT (ISI-8302); empty => the
//	                          graphic skill falls back to the captioned card
//	LITELLM_API_KEY_SECRET_NAME  Secret projected into actor Jobs as LITELLM_API_KEY
//	LITELLM_API_KEY_SECRET_KEY   key within that Secret (default "api-key")
//	SUBSTRATE_WORKSPACE_ROOT  base dir holding per-actor writable checkouts
//	                          (<root>/<actorId>); enables workspace Suspend/Resume
//	                          (ISI-8597) when set together with the rustfs config
//	SUBSTRATE_SNAPSHOT_ENDPOINT  rustfs S3 origin for workspace snapshots
//	                          (e.g. http://rustfs.ate-system.svc:9000)
//	SUBSTRATE_SNAPSHOT_BUCKET    snapshot bucket (default "ate-snapshots")
//	SUBSTRATE_SNAPSHOT_REGION    SigV4 region for the snapshot store (default "us-east-1")
//	SUBSTRATE_SNAPSHOT_ACCESS_KEY / SUBSTRATE_SNAPSHOT_SECRET_KEY  rustfs S3 creds
//	                          (kagent-rustfs-credentials); both required to enable snapshots
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/ContentRemixer/Contentremixer/app/internal/otelinit"
	"github.com/ContentRemixer/Contentremixer/app/internal/substrate"
	"github.com/ContentRemixer/Contentremixer/app/internal/substrate/workspace"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("substrate control plane exited", slog.Any("err", err))
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	addr := envOr("SUBSTRATE_ADDR", ":8080")
	dsn := os.Getenv("SUBSTRATE_STORE_DSN")
	if dsn == "" {
		return fmt.Errorf("SUBSTRATE_STORE_DSN is required (the durable actor store)")
	}
	namespace := envOr("SUBSTRATE_NAMESPACE", "contentremixer")
	actorSA := os.Getenv("SUBSTRATE_ACTOR_SA")
	resultToken := os.Getenv("SUBSTRATE_RESULT_TOKEN")
	resultEndpoint := envOr("SUBSTRATE_RESULT_ENDPOINT",
		"http://substrate-control-plane."+namespace+".svc:8080")
	resultTokenSecret := os.Getenv("SUBSTRATE_RESULT_TOKEN_SECRET_NAME")
	resultTokenKey := envOr("SUBSTRATE_RESULT_TOKEN_SECRET_KEY", "token")
	// Model-backed graphic generation gateway (ISI-8302): the endpoint is a plain
	// value; the API key rides as a Secret ref (same indirection as the result
	// token) so it never lands in the actor Job spec as a literal. Both unset =>
	// the media actor's graphic skill falls back to the captioned card.
	litellmEndpoint := os.Getenv("LITELLM_ENDPOINT")
	litellmKeySecret := os.Getenv("LITELLM_API_KEY_SECRET_NAME")
	litellmKeyKey := envOr("LITELLM_API_KEY_SECRET_KEY", "api-key")

	ctx := context.Background()

	// Enable OTLP export (ISI-8323 A3) via the shared helper — same env gating,
	// providers and shutdown flush as the operator. Opt-in on
	// OTEL_EXPORTER_OTLP_ENDPOINT; a no-op otherwise, so non-cluster/e2e runs
	// stay clean. Default the service name so the substrate process is a distinct
	// service.name even if the deploy overlay omits it; an explicit env wins.
	if os.Getenv("OTEL_SERVICE_NAME") == "" {
		_ = os.Setenv("OTEL_SERVICE_NAME", "contentremixer-substrate")
	}
	otelShutdown, otelEnabled, err := otelinit.Setup(ctx)
	if err != nil {
		return fmt.Errorf("set up OTLP export: %w", err)
	}
	defer func() {
		// Best-effort flush of batched spans/metrics on exit; a fresh bounded
		// context since ctx may already be done.
		flushCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := otelShutdown(flushCtx); err != nil {
			log.Warn("error flushing OTLP telemetry on shutdown", slog.Any("err", err))
		}
	}()
	if otelEnabled {
		log.Info("OTLP export enabled", slog.String("endpoint", os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")))
	} else {
		log.Info("OTLP export disabled (no OTEL_EXPORTER_OTLP_ENDPOINT); telemetry is a no-op")
	}

	store, err := substrate.OpenPG(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer store.Close()

	// In-cluster (or kubeconfig) controller-runtime client for Job management.
	cfg, err := ctrlconfig.GetConfig()
	if err != nil {
		return fmt.Errorf("kube config: %w", err)
	}
	kc, err := client.New(cfg, client.Options{})
	if err != nil {
		return fmt.Errorf("kube client: %w", err)
	}
	rt := &substrate.K8sRuntime{
		Client:          kc,
		Namespace:       namespace,
		ServiceAccount:  actorSA,
		ResultEndpoint:  resultEndpoint,
		LiteLLMEndpoint: litellmEndpoint,
	}
	if resultTokenSecret != "" {
		rt.ResultTokenSecretRef = &substrate.SecretRef{Name: resultTokenSecret, Key: resultTokenKey}
	}
	if litellmKeySecret != "" {
		rt.LiteLLMAPIKeySecretRef = &substrate.SecretRef{Name: litellmKeySecret, Key: litellmKeyKey}
	}

	srv := substrate.NewServer(store, rt, log)
	srv.SetResultToken(resultToken)
	if resultToken == "" {
		log.Warn("SUBSTRATE_RESULT_TOKEN unset: actor /result callback disabled (fail-closed)")
	}

	// Workspace Suspend/Resume (ISI-8597): enabled only when a checkout root AND
	// rustfs snapshot creds are all set. Any unset => snapshotting stays off and
	// the control plane keeps the walking-skeleton teardown-and-respawn.
	if m := workspaceManager(log); m != nil {
		srv.SetWorkspace(m)
		log.Info("workspace Suspend/Resume enabled", slog.String("root", m.Root))
	}
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Info("substrate control plane listening",
		slog.String("addr", addr), slog.String("namespace", namespace))
	return httpServer.ListenAndServe()
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// workspaceManager builds the ISI-8597 workspace snapshot Manager from env, or
// returns nil (snapshotting disabled) when any required piece is missing. It
// fails open to the walking skeleton rather than erroring, so a cluster without
// the rustfs snapshot store still serves the §3 contract.
func workspaceManager(log *slog.Logger) *workspace.Manager {
	root := os.Getenv("SUBSTRATE_WORKSPACE_ROOT")
	endpoint := os.Getenv("SUBSTRATE_SNAPSHOT_ENDPOINT")
	accessKey := os.Getenv("SUBSTRATE_SNAPSHOT_ACCESS_KEY")
	secretKey := os.Getenv("SUBSTRATE_SNAPSHOT_SECRET_KEY")
	if root == "" || endpoint == "" || accessKey == "" || secretKey == "" {
		if root != "" || endpoint != "" {
			log.Warn("workspace Suspend/Resume disabled: SUBSTRATE_WORKSPACE_ROOT, SUBSTRATE_SNAPSHOT_ENDPOINT and creds must all be set")
		}
		return nil
	}
	return &workspace.Manager{
		Root: root,
		Snap: &workspace.S3Snapshotter{
			Endpoint:  endpoint,
			Bucket:    envOr("SUBSTRATE_SNAPSHOT_BUCKET", "ate-snapshots"),
			Region:    envOr("SUBSTRATE_SNAPSHOT_REGION", "us-east-1"),
			AccessKey: accessKey,
			SecretKey: secretKey,
		},
	}
}
