//go:build memkeys_integration

// Integration test against the live MemKeys server. Needs the real issuer
// secret and network reachability (WS B5 / ISI-8448). Run with:
//
//	MEMKEYS_BASE_URL=http://memkeys.memkeys.svc:3000 \
//	MEMKEYS_RUN_TOKEN_SECRET=<secret> \
//	MEMKEYS_COMPANY_ID=<contentremixer tenant> \
//	go test -tags memkeys_integration ./internal/memkeys/ -run Integration -v
//
// Skips (does not fail) when the env is absent, so it is safe in CI without the
// secret wired.
package memkeys

import (
	"context"
	"os"
	"testing"
	"time"
)

func integrationClient(t *testing.T) *Client {
	t.Helper()
	base := os.Getenv("MEMKEYS_BASE_URL")
	secret := os.Getenv("MEMKEYS_RUN_TOKEN_SECRET")
	company := os.Getenv("MEMKEYS_COMPANY_ID")
	if base == "" || secret == "" || company == "" {
		t.Skip("set MEMKEYS_BASE_URL, MEMKEYS_RUN_TOKEN_SECRET, MEMKEYS_COMPANY_ID to run")
	}
	return NewClient(base, &HS256TokenSource{
		Secret:    []byte(secret),
		CompanyID: company,
		Subject:   "contentremixer-integration-test",
		TTL:       time.Minute,
	}, WithTimeout(5*time.Second))
}

func TestIntegrationStoreThenFetch(t *testing.T) {
	c := integrationClient(t)
	ctx := context.Background()

	run := "itest-" + time.Now().UTC().Format("20060102T150405")
	stored, err := c.Store(ctx, Envelope{
		Source: Source{Kind: SourceRunSettle, EmittedAt: time.Now().UTC()},
		Entity: Entity{Project: "contentremixer", Issue: "ISI-8449", Run: run},
		Fact:   Fact{Type: FactOutcome, Body: "B1 memkeys client integration roundtrip"},
	})
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	if stored.FactID == "" {
		t.Fatalf("store returned no fact_id: %+v", stored)
	}

	got, err := c.Fetch(ctx, Keys{Run: run, Limit: 10})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(got.Facts) == 0 {
		t.Fatalf("fetch by run %q returned nothing", run)
	}
}
