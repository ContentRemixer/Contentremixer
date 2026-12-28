package execmem

import "github.com/ContentRemixer/Contentremixer/app/memkeys"

// FromEnv builds the execution-memory port from the shared MEMKEYS_* environment
// (the same wiring RecorderFromEnv/RecallerFromEnv use). It returns a MemKeys-
// backed port when the base URL, secret, and company id are present, else NoOp —
// so an unconfigured deployment (local dev, CI, a cluster before the MemKeys
// wiring) behaves exactly as it did before the seam existed. The result is
// always non-nil, so a harness can hold a Memory unconditionally.
//
// defaultSubject names the workload for the JWT sub claim when MEMKEYS_SUBJECT is
// unset (e.g. "operator", "booth").
func FromEnv(getenv func(string) string, defaultSubject string) Memory {
	client := memkeys.ClientFromEnv(getenv, defaultSubject)
	if client == nil {
		return NoOp{}
	}
	return NewMemKeys(client)
}
