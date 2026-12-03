package githubapp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
)

const (
	testSecret = "s3cr3t-hmac"
	testPAT    = "ghp_testtoken"
	testNS     = "contentremixer"
)

// recordingPoster captures the ack instead of hitting GitHub.
type recordingPoster struct {
	calls    int
	lastRepo string
	lastNum  int
	lastTok  string
	lastBody string
}

func (p *recordingPoster) PostComment(_ context.Context, repo string, num int, token, body string) error {
	p.calls++
	p.lastRepo, p.lastNum, p.lastTok, p.lastBody = repo, num, token, body
	return nil
}

func sign(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func newTestServer(t *testing.T) (*Server, *recordingPoster) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := contentremixerv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	repo := starterRepo()
	repo.ObjectMeta = metav1.ObjectMeta{Name: "crate", Namespace: testNS}
	repo.Spec.WebhookSecretRef = contentremixerv1alpha1.SecretKeyRef{Name: "github-webhook", Key: "hmac"}
	repo.Spec.TokenRef = &contentremixerv1alpha1.SecretKeyRef{Name: "github-pat", Key: "token"}

	secrets := []*corev1.Secret{
		{ObjectMeta: metav1.ObjectMeta{Name: "github-webhook", Namespace: testNS}, Data: map[string][]byte{"hmac": []byte(testSecret)}},
		{ObjectMeta: metav1.ObjectMeta{Name: "github-pat", Namespace: testNS}, Data: map[string][]byte{"token": []byte(testPAT)}},
	}

	cl := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(repo).
		WithObjects(repo, secrets[0], secrets[1]).Build()

	poster := &recordingPoster{}
	return &Server{Client: cl, Poster: poster}, poster
}

func post(t *testing.T, s *Server, event, sig string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, webhookPath, strings.NewReader(string(body)))
	if event != "" {
		req.Header.Set("X-GitHub-Event", event)
	}
	if sig != "" {
		req.Header.Set("X-Hub-Signature-256", sig)
	}
	rec := httptest.NewRecorder()
	s.handle(rec, req)
	return rec
}

func TestHandleMappedLabelPostsAck(t *testing.T) {
	s, poster := newTestServer(t)
	body := []byte(`{"action":"labeled","issue":{"number":42,"labels":[{"name":"recycle:blog"}]},"repository":{"full_name":"ContentRemixer/Contentremixer"}}`)

	rec := post(t, s, "issues", sign(body, testSecret), body)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if poster.calls != 1 {
		t.Fatalf("poster called %d times, want 1", poster.calls)
	}
	if poster.lastNum != 42 || poster.lastRepo != "ContentRemixer/Contentremixer" || poster.lastTok != testPAT {
		t.Errorf("ack routed wrong: repo=%q num=%d tok=%q", poster.lastRepo, poster.lastNum, poster.lastTok)
	}
	if !strings.Contains(poster.lastBody, "output `blog`") {
		t.Errorf("ack body missing resolved format:\n%s", poster.lastBody)
	}
}

func TestHandleUnmappedLabelAcksIgnored(t *testing.T) {
	s, poster := newTestServer(t)
	body := []byte(`{"action":"labeled","issue":{"number":7,"labels":[{"name":"recycle:podcast"}]},"repository":{"full_name":"ContentRemixer/Contentremixer"}}`)

	rec := post(t, s, "issues", sign(body, testSecret), body)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if poster.calls != 1 {
		t.Fatalf("poster called %d times, want 1 (ignored ack still acks)", poster.calls)
	}
	if !strings.Contains(poster.lastBody, "Ignored") || !strings.Contains(poster.lastBody, "recycle:podcast") {
		t.Errorf("ignored ack malformed:\n%s", poster.lastBody)
	}
}

func TestHandleBadSignatureRejected(t *testing.T) {
	s, poster := newTestServer(t)
	body := []byte(`{"action":"labeled","issue":{"number":1,"labels":[{"name":"recycle:blog"}]},"repository":{"full_name":"ContentRemixer/Contentremixer"}}`)

	rec := post(t, s, "issues", sign(body, "wrong-secret"), body)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if poster.calls != 0 {
		t.Errorf("poster called on bad signature (%d)", poster.calls)
	}
}

func TestHandleNoRecycleLabelsStaysQuiet(t *testing.T) {
	s, poster := newTestServer(t)
	body := []byte(`{"action":"opened","issue":{"number":9,"labels":[{"name":"bug"}]},"repository":{"full_name":"ContentRemixer/Contentremixer"}}`)

	rec := post(t, s, "issues", sign(body, testSecret), body)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if poster.calls != 0 {
		t.Errorf("acked an issue with no recycle labels (%d)", poster.calls)
	}
}

func TestHandleUnknownRepoNoAck(t *testing.T) {
	s, poster := newTestServer(t)
	body := []byte(`{"action":"labeled","issue":{"number":1,"labels":[{"name":"recycle:blog"}]},"repository":{"full_name":"someone/else"}}`)

	// No matching ReferenceRepo => no secret to verify against => quiet 200.
	rec := post(t, s, "issues", sign(body, testSecret), body)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if poster.calls != 0 {
		t.Errorf("acked for a repo with no ReferenceRepo (%d)", poster.calls)
	}
}

func TestHandleNonIssuesEventIgnored(t *testing.T) {
	s, poster := newTestServer(t)
	rec := post(t, s, "ping", "", []byte(`{"zen":"hi"}`))
	if rec.Code != http.StatusOK || poster.calls != 0 {
		t.Errorf("ping not ignored: code=%d calls=%d", rec.Code, poster.calls)
	}
}

// installStatus reads back the ReferenceRepo install state from the server's client.
func installStatus(t *testing.T, s *Server) (bool, int64) {
	t.Helper()
	var cr contentremixerv1alpha1.ReferenceRepo
	if err := s.Client.Get(context.Background(), types.NamespacedName{Name: "crate", Namespace: testNS}, &cr); err != nil {
		t.Fatalf("get ReferenceRepo: %v", err)
	}
	return cr.Status.AppInstalled, cr.Status.InstallationID
}

func TestHandleInstallationCreatedRecordsStatus(t *testing.T) {
	s, _ := newTestServer(t)
	body := []byte(`{"action":"created","installation":{"id":424242},"repositories":[{"full_name":"ContentRemixer/Contentremixer"}]}`)

	rec := post(t, s, "installation", sign(body, testSecret), body)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	installed, id := installStatus(t, s)
	if !installed || id != 424242 {
		t.Fatalf("status not recorded: installed=%v id=%d, want true/424242", installed, id)
	}
}

func TestHandleInstallationRepositoriesAddedAndRemoved(t *testing.T) {
	s, _ := newTestServer(t)

	add := []byte(`{"action":"added","installation":{"id":777},"repositories_added":[{"full_name":"ContentRemixer/Contentremixer"}]}`)
	if rec := post(t, s, "installation_repositories", sign(add, testSecret), add); rec.Code != http.StatusOK {
		t.Fatalf("added: status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if installed, id := installStatus(t, s); !installed || id != 777 {
		t.Fatalf("after add: installed=%v id=%d, want true/777", installed, id)
	}

	rm := []byte(`{"action":"removed","installation":{"id":777},"repositories_removed":[{"full_name":"ContentRemixer/Contentremixer"}]}`)
	if rec := post(t, s, "installation_repositories", sign(rm, testSecret), rm); rec.Code != http.StatusOK {
		t.Fatalf("removed: status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if installed, id := installStatus(t, s); installed || id != 0 {
		t.Fatalf("after remove: installed=%v id=%d, want false/0", installed, id)
	}
}

func TestHandleInstallationDeletedClearsStatus(t *testing.T) {
	s, _ := newTestServer(t)
	// First install, then delete.
	add := []byte(`{"action":"created","installation":{"id":9},"repositories":[{"full_name":"ContentRemixer/Contentremixer"}]}`)
	post(t, s, "installation", sign(add, testSecret), add)
	del := []byte(`{"action":"deleted","installation":{"id":9},"repositories":[{"full_name":"ContentRemixer/Contentremixer"}]}`)

	rec := post(t, s, "installation", sign(del, testSecret), del)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if installed, id := installStatus(t, s); installed || id != 0 {
		t.Fatalf("after delete: installed=%v id=%d, want false/0", installed, id)
	}
}

func TestHandleInstallationBadSignatureRejected(t *testing.T) {
	s, _ := newTestServer(t)
	body := []byte(`{"action":"created","installation":{"id":1},"repositories":[{"full_name":"ContentRemixer/Contentremixer"}]}`)

	rec := post(t, s, "installation", sign(body, "wrong-secret"), body)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if installed, _ := installStatus(t, s); installed {
		t.Error("install state flipped on a forged (bad-signature) delivery")
	}
}

func TestHandleInstallationUnknownRepoIgnored(t *testing.T) {
	s, _ := newTestServer(t)
	body := []byte(`{"action":"created","installation":{"id":5},"repositories":[{"full_name":"someone/else"}]}`)

	// No matching ReferenceRepo => nothing to verify/record => quiet 200.
	rec := post(t, s, "installation", sign(body, testSecret), body)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if installed, _ := installStatus(t, s); installed {
		t.Error("recorded install for a repo with no ReferenceRepo")
	}
}

// postWithLog drives one delivery with X-GitHub-Delivery set and a captured
// logger wired into the request context, returning the recorder plus every log
// line funcr emitted. Used to assert the ISI-8114 rejection triage fields.
func postWithLog(t *testing.T, s *Server, event, delivery, sig string, body []byte) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	var lines []string
	logger := funcr.New(func(prefix, args string) { lines = append(lines, prefix+" "+args) }, funcr.Options{})

	req := httptest.NewRequest(http.MethodPost, webhookPath, strings.NewReader(string(body)))
	if event != "" {
		req.Header.Set("X-GitHub-Event", event)
	}
	if delivery != "" {
		req.Header.Set("X-GitHub-Delivery", delivery)
	}
	if sig != "" {
		req.Header.Set("X-Hub-Signature-256", sig)
	}
	req = req.WithContext(logf.IntoContext(req.Context(), logger))
	rec := httptest.NewRecorder()
	s.handle(rec, req)
	return rec, lines
}

// TestRejectionLogsTriageFields is the ISI-8114 self-check: a rejected delivery
// (here a bad signature, and a 400 bad payload that used to leave NO log line)
// must emit one structured line carrying event type, delivery GUID, HMAC state,
// reason and source — and never the raw payload. Success stays quiet.
func TestRejectionLogsTriageFields(t *testing.T) {
	findReject := func(t *testing.T, lines []string) string {
		t.Helper()
		for _, l := range lines {
			if strings.Contains(l, "rejected webhook delivery") {
				return l
			}
		}
		t.Fatalf("no rejection log line emitted; got %d lines: %v", len(lines), lines)
		return ""
	}

	t.Run("bad signature 401", func(t *testing.T) {
		s, _ := newTestServer(t)
		body := []byte(`{"action":"labeled","issue":{"number":1,"labels":[{"name":"recycle:blog"}]},"repository":{"full_name":"ContentRemixer/Contentremixer"}}`)
		rec, lines := postWithLog(t, s, "issues", "guid-abc-123", sign(body, "wrong-secret"), body)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", rec.Code)
		}
		line := findReject(t, lines)
		for _, want := range []string{`"event"="issues"`, `"delivery"="guid-abc-123"`, `"hmac"="fail"`, `"status"=401`, "signature verification failed"} {
			if !strings.Contains(line, want) {
				t.Errorf("rejection log missing %q in:\n%s", want, line)
			}
		}
		if strings.Contains(line, "recycle:blog") || strings.Contains(line, "full_name") {
			t.Errorf("rejection log leaked raw payload:\n%s", line)
		}
	})

	t.Run("bad payload 400 is no longer silent", func(t *testing.T) {
		s, _ := newTestServer(t)
		rec, lines := postWithLog(t, s, "issues", "guid-xyz-9", "", []byte(`{not json`))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		line := findReject(t, lines)
		for _, want := range []string{`"event"="issues"`, `"delivery"="guid-xyz-9"`, `"hmac"="unchecked"`, `"status"=400`} {
			if !strings.Contains(line, want) {
				t.Errorf("rejection log missing %q in:\n%s", want, line)
			}
		}
	})

	t.Run("success stays quiet", func(t *testing.T) {
		s, _ := newTestServer(t)
		body := []byte(`{"action":"labeled","issue":{"number":42,"labels":[{"name":"recycle:blog"}]},"repository":{"full_name":"ContentRemixer/Contentremixer"}}`)
		rec, lines := postWithLog(t, s, "issues", "guid-ok", sign(body, testSecret), body)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		for _, l := range lines {
			if strings.Contains(l, "rejected webhook delivery") {
				t.Errorf("success path emitted a rejection log:\n%s", l)
			}
		}
	})
}

func TestValidSignature(t *testing.T) {
	body := []byte("payload")
	good := sign(body, testSecret)
	if !validSignature(good, body, []byte(testSecret)) {
		t.Error("valid signature rejected")
	}
	if validSignature(good, []byte("tampered"), []byte(testSecret)) {
		t.Error("signature accepted over tampered body")
	}
	if validSignature("md5=abc", body, []byte(testSecret)) {
		t.Error("non-sha256 prefix accepted")
	}
	if validSignature(good, body, nil) {
		t.Error("empty secret accepted")
	}
}
