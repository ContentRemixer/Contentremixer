package memkeys

import (
	"log/slog"
	"strings"
)

// Environment variables that configure a cluster workload's MemKeys recorder.
// They match the integration test's names and the B0 contract §4 (ISI-8445):
// an absent base URL or secret leaves the recorder nil (a no-op), so a
// deployment without the MemKeys wiring behaves exactly as before.
const (
	EnvBaseURL   = "MEMKEYS_BASE_URL"         // e.g. http://memkeys.memkeys.svc:3000
	EnvSecret    = "MEMKEYS_RUN_TOKEN_SECRET" // HS256 issuer secret (k8s secret memkeys-run-token)
	EnvCompanyID = "MEMKEYS_COMPANY_ID"       // → JWT company_id → tenant floor
	EnvSubject   = "MEMKEYS_SUBJECT"          // → JWT sub (workload id); defaults to defaultSubject
	EnvProject   = "MEMKEYS_PROJECT"          // entity.project base; defaults to Project
)

// RecorderFromEnv builds a best-effort Recorder from the MEMKEYS_* environment
// using getenv (pass os.Getenv). It returns nil — a valid no-op Recorder — when
// the base URL, secret, or company id is absent, so a workload without the
// MemKeys wiring (local dev, CI, a cluster before WS B5) simply does not record.
// defaultSubject names the workload for the JWT sub claim when MEMKEYS_SUBJECT
// is unset (e.g. "operator", "booth").
func RecorderFromEnv(getenv func(string) string, defaultSubject string, log *slog.Logger) *Recorder {
	client := ClientFromEnv(getenv, defaultSubject)
	if client == nil {
		return nil
	}
	return NewRecorder(client, strings.TrimSpace(getenv(EnvProject)), log)
}

// RecallerFromEnv builds a best-effort Recaller (ISI-8454 / WS B3, the read side)
// from the same MEMKEYS_* environment as RecorderFromEnv. It returns nil — a
// valid no-op Recaller — when the wiring is absent, so a deployment without
// MemKeys simply generates cold (exactly the pre-B3 behavior). The read side
// mints the SAME token as the write side: the server scopes every read to the
// JWT's company_id tenant floor, so no read-only key material is needed.
func RecallerFromEnv(getenv func(string) string, defaultSubject string, log *slog.Logger) *Recaller {
	client := ClientFromEnv(getenv, defaultSubject)
	if client == nil {
		return nil
	}
	return NewRecaller(client, strings.TrimSpace(getenv(EnvProject)), log)
}

// ClientFromEnv builds the shared MemKeys client from the MEMKEYS_* environment,
// or nil when the base URL, secret, or company id is absent (an unconfigured
// deployment). RecorderFromEnv (write side) and RecallerFromEnv (B3 read side)
// both wrap it; it is also the read-side entry point for a bare client — the
// booth "prior work" panel (WS B4, ISI-8455) needs the raw Fetch/Search, and
// being exported it is reachable cross-module from booth. defaultSubject names
// the workload for the JWT sub claim when MEMKEYS_SUBJECT is unset.
func ClientFromEnv(getenv func(string) string, defaultSubject string) *Client {
	base := strings.TrimSpace(getenv(EnvBaseURL))
	secret := strings.TrimSpace(getenv(EnvSecret))
	company := strings.TrimSpace(getenv(EnvCompanyID))
	if base == "" || secret == "" || company == "" {
		return nil
	}
	subject := strings.TrimSpace(getenv(EnvSubject))
	if subject == "" {
		subject = defaultSubject
	}
	return NewClient(base, &HS256TokenSource{
		Secret:    []byte(secret),
		CompanyID: company,
		Subject:   subject,
	})
}
