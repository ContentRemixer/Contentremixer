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
	client := NewClient(base, &HS256TokenSource{
		Secret:    []byte(secret),
		CompanyID: company,
		Subject:   subject,
	})
	return NewRecorder(client, getenv(EnvProject), log)
}
