package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
	"github.com/ContentRemixer/Contentremixer/booth/auth"
	"github.com/ContentRemixer/Contentremixer/booth/internal/audit"
	"github.com/ContentRemixer/Contentremixer/booth/internal/store"
)

// The @mention directory is readable by any authenticated session (unlike the
// Admin-only /v1/users) and returns the fixed agent personas plus the username
// roster.
func TestMentionDirectory(t *testing.T) {
	h, codec := newTestServer(t)
	devTok := tokenFor(t, codec, "sub-alice", auth.RoleDevRel)

	// Anonymous → 401.
	if w := do(t, h, "GET", "/v1/mention-directory", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anon directory = %d, want 401", w.Code)
	}

	// A DevRel (not an Admin) may read it.
	w := do(t, h, "GET", "/v1/mention-directory", devTok, "")
	if w.Code != http.StatusOK {
		t.Fatalf("devrel directory = %d, want 200", w.Code)
	}
	var out mentionDirectoryResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode directory: %v", err)
	}
	if len(out.Agents) != 4 {
		t.Fatalf("agents = %d, want 4 board-approved kinds", len(out.Agents))
	}
	var sawGraphic, sawVideo bool
	for _, a := range out.Agents {
		if !a.IsAgent {
			t.Fatalf("agent %q not flagged isAgent", a.Name)
		}
		// Media capability signal (ISI-8367 WS-8): the two media personas carry
		// their request kind and fulfillable=true; text personas carry neither.
		if a.ID == "graphic-designer" && a.Name == "Graphic Designer" {
			sawGraphic = true
			if !a.Fulfillable || len(a.MediaKinds) != 1 || a.MediaKinds[0] != "design" {
				t.Fatalf("graphic-designer capability wrong: %+v", a)
			}
		}
		if a.ID == "video-creator" {
			sawVideo = true
			if !a.Fulfillable || len(a.MediaKinds) != 1 || a.MediaKinds[0] != "video" {
				t.Fatalf("video-creator capability wrong: %+v", a)
			}
		}
		if a.ID == "content-writer" && len(a.MediaKinds) != 0 {
			t.Fatalf("content-writer must carry no media kinds: %+v", a)
		}
	}
	if !sawGraphic || !sawVideo {
		t.Fatalf("agents missing a media persona: %+v", out.Agents)
	}
	// The seed Admin "admin" is always present as a person.
	var sawAdmin bool
	for _, p := range out.People {
		if p.IsAgent {
			t.Fatalf("person %q wrongly flagged isAgent", p.Name)
		}
		if p.ID == "admin" {
			sawAdmin = true
		}
	}
	if !sawAdmin {
		t.Fatalf("people missing seed admin: %+v", out.People)
	}
}

// listErrStore wraps a UserStore but fails List(), simulating a store whose
// people lookup is down (e.g. a future DB-backed store). Everything else
// delegates so auth/session still works.
type listErrStore struct{ auth.UserStore }

func (listErrStore) List() ([]auth.User, error) { return nil, errors.New("store offline") }

// A people-list failure must NOT take the static agent half of the directory
// down with it (ISI-8205): the handler used to 500 the whole response —
// agents included — on any Store.List() error, which is exactly how @mention
// autocomplete went dark. Degrade to agents-only, 200.
func TestMentionDirectoryUserListFailureDegradesToAgents(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	st := store.New(c, ns, audit.NewSlogLogger(nil))

	adminHash, err := auth.HashPassword("admin-pw")
	if err != nil {
		t.Fatal(err)
	}
	prov, err := auth.Bootstrap(auth.Config{
		SessionKey:    testKey,
		SessionTTL:    time.Hour,
		AdminUsername: "admin",
		AdminHash:     adminHash,
		SecureCookie:  false,
	})
	if err != nil {
		t.Fatal(err)
	}
	prov.Store = listErrStore{prov.Store}
	h := New(prov, st, nil, nil, nil, nil, nil, nil).Handler()
	devTok := tokenFor(t, prov.Codec, "sub-alice", auth.RoleDevRel)

	w := do(t, h, "GET", "/v1/mention-directory", devTok, "")
	if w.Code != http.StatusOK {
		t.Fatalf("directory with failing user store = %d, want 200 (agents still served)", w.Code)
	}
	var out mentionDirectoryResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode directory: %v", err)
	}
	if len(out.Agents) != 4 {
		t.Fatalf("agents = %d, want 4 even when the user list fails", len(out.Agents))
	}
	if len(out.People) != 0 {
		t.Fatalf("people = %d, want 0 when the user list fails", len(out.People))
	}
}
