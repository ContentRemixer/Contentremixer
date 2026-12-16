package substrate

import (
	"context"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func testActor() *Actor {
	return &Actor{
		ID:             "act_abc",
		ActorTemplate:  "media",
		Image:          "ghcr.io/x/media-actor:v1",
		Skill:          "video-designer",
		WorkOrder:      WorkOrder{Repo: "o/r", IssueNumber: 7, Inputs: Inputs{OutputFormat: "demo"}},
		MemoryRef:      MemoryRef{Owner: "o", Persona: "p"},
		WorkerSelector: map[string]string{"pool": "media"},
		TokenSecretRef: &SecretRef{Name: "repo-pat", Key: "token"},
	}
}

func TestK8sRuntimeSpawnCreatesHardenedJob(t *testing.T) {
	cl := fake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	rt := &K8sRuntime{Client: cl, Namespace: "contentremixer", ServiceAccount: "actor-sa"}
	a := testActor()

	name, err := rt.Spawn(context.Background(), a)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if name != "actor-act-abc" {
		t.Fatalf("job name = %q", name)
	}

	var job batchv1.Job
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: "contentremixer", Name: name}, &job); err != nil {
		t.Fatalf("job not created: %v", err)
	}
	pod := job.Spec.Template.Spec
	if pod.ServiceAccountName != "actor-sa" {
		t.Fatalf("sa = %q", pod.ServiceAccountName)
	}
	if pod.SecurityContext == nil || pod.SecurityContext.RunAsNonRoot == nil || !*pod.SecurityContext.RunAsNonRoot {
		t.Fatalf("pod not hardened runAsNonRoot")
	}
	c := pod.Containers[0]
	if c.SecurityContext == nil || c.SecurityContext.ReadOnlyRootFilesystem == nil || !*c.SecurityContext.ReadOnlyRootFilesystem {
		t.Fatalf("container not hardened readOnlyRootFilesystem")
	}
	if c.Image != a.Image {
		t.Fatalf("image = %q", c.Image)
	}
	if pod.NodeSelector["pool"] != "media" {
		t.Fatalf("worker selector not applied: %v", pod.NodeSelector)
	}
	// Token must ride as a SecretRef, never a literal (contract §3.1).
	var sawTokenRef bool
	for _, e := range c.Env {
		if e.Name == "GITHUB_TOKEN" {
			if e.Value != "" || e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil {
				t.Fatalf("GITHUB_TOKEN must be a SecretRef, got %+v", e)
			}
			sawTokenRef = true
		}
	}
	if !sawTokenRef {
		t.Fatalf("GITHUB_TOKEN env not projected")
	}
}

// A writable /tmp is the contract the media runtime image depends on
// (readOnlyRootFilesystem + HOME=/tmp): without it Chromium/npm die on
// `mkdtemp: EROFS` before the graphic skill runs (ISI-8154). Assert Spawn
// mounts a bounded emptyDir at /tmp.
func TestK8sRuntimeSpawnMountsWritableTmp(t *testing.T) {
	cl := fake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	rt := &K8sRuntime{Client: cl, Namespace: "contentremixer"}
	name, err := rt.Spawn(context.Background(), testActor())
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	var job batchv1.Job
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: "contentremixer", Name: name}, &job); err != nil {
		t.Fatalf("job not created: %v", err)
	}
	pod := job.Spec.Template.Spec

	var vol *corev1.Volume
	for i := range pod.Volumes {
		if pod.Volumes[i].Name == scratchVolumeName {
			vol = &pod.Volumes[i]
		}
	}
	if vol == nil {
		t.Fatalf("no %q volume on pod", scratchVolumeName)
	}
	if vol.EmptyDir == nil {
		t.Fatalf("%q volume must be an emptyDir", scratchVolumeName)
	}
	if vol.EmptyDir.SizeLimit == nil || vol.EmptyDir.SizeLimit.IsZero() {
		t.Fatalf("%q emptyDir must be size-bounded", scratchVolumeName)
	}

	var mounted bool
	for _, m := range pod.Containers[0].VolumeMounts {
		if m.Name == scratchVolumeName {
			if m.MountPath != scratchMountPath {
				t.Fatalf("%q mount path = %q, want %q", scratchVolumeName, m.MountPath, scratchMountPath)
			}
			mounted = true
		}
	}
	if !mounted {
		t.Fatalf("%q not mounted into the actor container", scratchVolumeName)
	}
}

func TestK8sRuntimeSpawnInjectsResultCallback(t *testing.T) {
	cl := fake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	rt := &K8sRuntime{
		Client:               cl,
		Namespace:            "contentremixer",
		ResultEndpoint:       "http://substrate-control-plane.contentremixer.svc:8080/",
		ResultTokenSecretRef: &SecretRef{Name: "substrate-result", Key: "token"},
	}
	a := testActor()
	name, err := rt.Spawn(context.Background(), a)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	var job batchv1.Job
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: "contentremixer", Name: name}, &job); err != nil {
		t.Fatalf("job not created: %v", err)
	}
	env := map[string]string{}
	var tokenRef bool
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
		if e.Name == "SUBSTRATE_RESULT_TOKEN" {
			if e.Value != "" || e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil {
				t.Fatalf("SUBSTRATE_RESULT_TOKEN must ride as a SecretRef, got %+v", e)
			}
			tokenRef = true
		}
	}
	// The endpoint is per-actor and the trailing slash on the base is collapsed.
	want := "http://substrate-control-plane.contentremixer.svc:8080/v1/actors/" + a.ID + "/result"
	if env["SUBSTRATE_RESULT_ENDPOINT"] != want {
		t.Fatalf("SUBSTRATE_RESULT_ENDPOINT = %q, want %q", env["SUBSTRATE_RESULT_ENDPOINT"], want)
	}
	if !tokenRef {
		t.Fatalf("SUBSTRATE_RESULT_TOKEN env not projected")
	}
}

// Observe must return the stored Result on Succeeded (reported via /result),
// never nil — that is what carries a real Job's AssetURL back to status.
func TestK8sRuntimeObservePreservesReportedResult(t *testing.T) {
	a := testActor()
	a.JobName = jobNameFor(a.ID)
	a.Result = &Result{AssetURL: "https://cdn/x.png"}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: a.JobName, Namespace: "contentremixer"},
		Status:     batchv1.JobStatus{Succeeded: 1},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(job).Build()
	rt := &K8sRuntime{Client: cl, Namespace: "contentremixer"}
	st, _, res, _, err := rt.Observe(context.Background(), a)
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	if st != StateSucceeded || res == nil || res.AssetURL != "https://cdn/x.png" {
		t.Fatalf("reported result not preserved on success: state=%q res=%+v", st, res)
	}
}

func TestK8sRuntimeSpawnIdempotent(t *testing.T) {
	cl := fake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	rt := &K8sRuntime{Client: cl, Namespace: "contentremixer"}
	a := testActor()
	if _, err := rt.Spawn(context.Background(), a); err != nil {
		t.Fatalf("spawn 1: %v", err)
	}
	// Second spawn with the same id collides on the deterministic name → no error.
	if _, err := rt.Spawn(context.Background(), a); err != nil {
		t.Fatalf("spawn 2 (idempotent): %v", err)
	}
}

func TestK8sRuntimeObserveStates(t *testing.T) {
	a := testActor()
	a.JobName = jobNameFor(a.ID)
	cases := []struct {
		name   string
		status batchv1.JobStatus
		want   ActorState
	}{
		{"active", batchv1.JobStatus{Active: 1}, StateRunning},
		{"succeeded", batchv1.JobStatus{Succeeded: 1}, StateSucceeded},
		{"failed", batchv1.JobStatus{Failed: 1}, StateFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job := &batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{Name: a.JobName, Namespace: "contentremixer"},
				Status:     tc.status,
			}
			cl := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(job).Build()
			rt := &K8sRuntime{Client: cl, Namespace: "contentremixer"}
			st, _, _, _, err := rt.Observe(context.Background(), a)
			if err != nil {
				t.Fatalf("observe: %v", err)
			}
			if st != tc.want {
				t.Fatalf("state = %q, want %q", st, tc.want)
			}
		})
	}
}

// ISI-8302: Spawn wires the model-backed graphic generation seam — the
// per-actor MEDIA_IMAGE_MODEL plus the K8sRuntime-wide LITELLM_ENDPOINT (plain)
// and LITELLM_API_KEY (SecretRef, never a literal) — when all are configured.
func TestK8sRuntimeSpawnInjectsMediaModelEnv(t *testing.T) {
	cl := fake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	rt := &K8sRuntime{
		Client:                 cl,
		Namespace:              "contentremixer",
		LiteLLMEndpoint:        "http://litellm:4000",
		LiteLLMAPIKeySecretRef: &SecretRef{Name: "litellm-key", Key: "api-key"},
	}
	a := testActor()
	a.ImageModel = "gemini-image"

	name, err := rt.Spawn(context.Background(), a)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	var job batchv1.Job
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: "contentremixer", Name: name}, &job); err != nil {
		t.Fatalf("job not created: %v", err)
	}

	env := map[string]string{}
	var keyRef bool
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
		if e.Name == "LITELLM_API_KEY" {
			if e.Value != "" || e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil {
				t.Fatalf("LITELLM_API_KEY must ride as a SecretRef, got %+v", e)
			}
			if e.ValueFrom.SecretKeyRef.Name != "litellm-key" || e.ValueFrom.SecretKeyRef.Key != "api-key" {
				t.Fatalf("LITELLM_API_KEY secret ref = %+v", e.ValueFrom.SecretKeyRef)
			}
			keyRef = true
		}
	}
	if env["MEDIA_IMAGE_MODEL"] != "gemini-image" {
		t.Fatalf("MEDIA_IMAGE_MODEL = %q, want %q", env["MEDIA_IMAGE_MODEL"], "gemini-image")
	}
	if env["LITELLM_ENDPOINT"] != "http://litellm:4000" {
		t.Fatalf("LITELLM_ENDPOINT = %q", env["LITELLM_ENDPOINT"])
	}
	if !keyRef {
		t.Fatalf("LITELLM_API_KEY env not projected")
	}
}

// Symmetric fail-safe: with none of the three configured, Spawn emits none of
// them so the graphic skill falls back to the captioned card.
func TestK8sRuntimeSpawnOmitsMediaModelEnvWhenUnset(t *testing.T) {
	cl := fake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	rt := &K8sRuntime{Client: cl, Namespace: "contentremixer"}
	a := testActor() // ImageModel unset

	name, err := rt.Spawn(context.Background(), a)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	var job batchv1.Job
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: "contentremixer", Name: name}, &job); err != nil {
		t.Fatalf("job not created: %v", err)
	}
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		switch e.Name {
		case "MEDIA_IMAGE_MODEL", "MEDIA_VIDEO_MODEL", "LITELLM_ENDPOINT", "LITELLM_API_KEY":
			t.Fatalf("unconfigured media-model env leaked: %q", e.Name)
		}
	}
}

// ISI-8361: the video-creator skill routes through its own MEDIA_VIDEO_MODEL
// alias, independent of MEDIA_IMAGE_MODEL, so a video actor can carry a distinct
// ModelProfile without pulling in the graphic SVG route (or vice versa).
func TestK8sRuntimeSpawnInjectsVideoModelEnv(t *testing.T) {
	cl := fake.NewClientBuilder().WithScheme(scheme.Scheme).Build()
	rt := &K8sRuntime{Client: cl, Namespace: "contentremixer"}
	a := testActor()
	a.VideoModel = "video-creator"

	name, err := rt.Spawn(context.Background(), a)
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	var job batchv1.Job
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: "contentremixer", Name: name}, &job); err != nil {
		t.Fatalf("job not created: %v", err)
	}

	env := map[string]string{}
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["MEDIA_VIDEO_MODEL"] != "video-creator" {
		t.Fatalf("MEDIA_VIDEO_MODEL = %q, want %q", env["MEDIA_VIDEO_MODEL"], "video-creator")
	}
	if _, leaked := env["MEDIA_IMAGE_MODEL"]; leaked {
		t.Fatalf("MEDIA_IMAGE_MODEL leaked for a video-only actor")
	}
}

func TestK8sRuntimeTeardownIdempotent(t *testing.T) {
	a := testActor()
	a.JobName = jobNameFor(a.ID)
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: a.JobName, Namespace: "contentremixer"}}
	cl := fake.NewClientBuilder().WithScheme(scheme.Scheme).WithObjects(job).Build()
	rt := &K8sRuntime{Client: cl, Namespace: "contentremixer"}
	if err := rt.Teardown(context.Background(), a); err != nil {
		t.Fatalf("teardown: %v", err)
	}
	// Deleting an already-gone Job is not an error.
	if err := rt.Teardown(context.Background(), a); err != nil {
		t.Fatalf("teardown idempotent: %v", err)
	}
	// Prove it's gone.
	var got batchv1.Job
	if err := cl.Get(context.Background(), types.NamespacedName{Namespace: "contentremixer", Name: a.JobName}, &got); err == nil {
		t.Fatalf("job should be deleted")
	}
}
