package approve

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
)

// fakeMinter records the installation id it was asked for and returns a canned
// token, standing in for *appauth.Minter so routing is tested without RSA
// signing or a live /app/installations call.
type fakeMinter struct {
	tok   string
	err   error
	gotID int64
	calls int
}

func (f *fakeMinter) InstallationToken(_ context.Context, id int64) (string, error) {
	f.gotID = id
	f.calls++
	return f.tok, f.err
}

func newTestRouter(m tokenMinter, installs map[string]int64) *routingPublisher {
	norm := map[string]int64{}
	for o, id := range installs {
		norm[o] = id
	}
	return &routingPublisher{minter: m, installs: norm, apiURL: "https://example.test", http: http.DefaultClient}
}

func TestRoutingPublisherDelegateResolvesOwner(t *testing.T) {
	installs := map[string]int64{"contentremixer": 188677949, "isitobservable": 198953779}

	cases := []struct {
		repo   string
		wantID int64
	}{
		{"isItObservable/isitobservable-website", 198953779}, // case-insensitive owner match
		{"ContentRemixer/Contentremixer-Data", 188677949},
		{"contentremixer/lower", 188677949},
	}
	for _, c := range cases {
		m := &fakeMinter{tok: "tok-" + c.repo}
		r := newTestRouter(m, installs)
		g, err := r.delegate(context.Background(), c.repo)
		if err != nil {
			t.Fatalf("delegate(%q): unexpected error %v", c.repo, err)
		}
		if m.gotID != c.wantID {
			t.Errorf("delegate(%q): minted install %d, want %d", c.repo, m.gotID, c.wantID)
		}
		if g.Token != m.tok {
			t.Errorf("delegate(%q): publisher token = %q, want %q", c.repo, g.Token, m.tok)
		}
		if g.APIURL != "https://example.test" {
			t.Errorf("delegate(%q): APIURL = %q, want the router base", c.repo, g.APIURL)
		}
	}
}

func TestRoutingPublisherFailsClosed(t *testing.T) {
	installs := map[string]int64{"contentremixer": 188677949}

	cases := []struct {
		name string
		repo string
	}{
		{"unknown owner", "someoneelse/repo"},
		{"no slash", "owneronly"},
		{"empty name", "owner/"},
		{"empty owner", "/name"},
	}
	for _, c := range cases {
		m := &fakeMinter{tok: "unused"}
		r := newTestRouter(m, installs)
		_, err := r.delegate(context.Background(), c.repo)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: delegate(%q) err = %v, want ErrInvalid", c.name, c.repo, err)
		}
		if m.calls != 0 {
			t.Errorf("%s: delegate(%q) minted a token (%d calls) on an unroutable repo; must fail before minting", c.name, c.repo, m.calls)
		}
	}
}

func TestParseInstallMap(t *testing.T) {
	got, err := ParseInstallMap("ContentRemixer=188677949, isItObservable=198953779 ")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := map[string]int64{"ContentRemixer": 188677949, "isItObservable": 198953779}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ParseInstallMap = %v, want %v", got, want)
	}

	empty, err := ParseInstallMap("")
	if err != nil || len(empty) != 0 {
		t.Errorf("ParseInstallMap(\"\") = %v, %v; want empty map, nil", empty, err)
	}

	for _, bad := range []string{"ContentRemixer", "ContentRemixer=", "=188677949", "ContentRemixer=notanumber"} {
		if _, err := ParseInstallMap(bad); err == nil {
			t.Errorf("ParseInstallMap(%q) = nil error; want error on malformed entry", bad)
		}
	}
}
