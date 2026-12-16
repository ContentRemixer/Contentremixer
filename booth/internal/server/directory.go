package server

import (
	"net/http"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
)

// mountDirectory wires the @mention directory the comment composer sources
// (plan §6 P2, ISI-7819). Unlike /v1/users (Admin-only, W6) this is a thin,
// read-only directory any authenticated reviewer can read: the agent half is
// the board-approved fixed persona set, the people half is the username roster
// (no hashes, no roles beyond what /v1/users already exposes). It is NOT a CRUD
// surface — only a lookup the popover filters client-side.
func (s *Server) mountDirectory(mux *http.ServeMux) {
	mux.Handle("GET /v1/mention-directory", s.protect(s.mentionDirectory))
}

// mentionEntry is one directory row. IsAgent drives the Agents/People split and
// the agent:// vs person:// URI the composer emits.
type mentionEntry struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Role    string `json:"role,omitempty"`
	IsAgent bool   `json:"isAgent"`
	// Produces (ISI-8287) is what an agent persona emits ("text"/"media"); the
	// composer disables media personas since a comment assignment can only be
	// fulfilled with prose. Empty for people.
	Produces string `json:"produces,omitempty"`
	// MediaKinds + Fulfillable (ISI-8367 WS-8) are the media-assignee capability
	// signal: MediaKinds is the set of request kinds the persona produces (e.g.
	// ["design"] / ["video"]) and Fulfillable reports whether a live fulfiller
	// services it today. The request dialog populates its assignee dropdown from
	// the media personas that are fulfillable; the create path fails closed on a
	// pair with no live fulfiller. Empty/false for people and text personas.
	MediaKinds  []string `json:"mediaKinds,omitempty"`
	Fulfillable bool     `json:"fulfillable,omitempty"`
}

// mentionDirectoryResponse is the GET /v1/mention-directory body: the two
// namespaces the popover shows as separate groups.
type mentionDirectoryResponse struct {
	Agents []mentionEntry `json:"agents"`
	People []mentionEntry `json:"people"`
}

func (s *Server) mentionDirectory(w http.ResponseWriter, r *http.Request) {
	if _, ok := session(r); !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated")
		return
	}

	agents := appcontent.DefaultAgentDirectory()
	out := mentionDirectoryResponse{
		Agents: make([]mentionEntry, 0, len(agents)),
		People: []mentionEntry{},
	}
	for _, a := range agents {
		kinds := make([]string, 0, len(a.MediaKinds))
		for _, k := range a.MediaKinds {
			kinds = append(kinds, string(k))
		}
		out.Agents = append(out.Agents, mentionEntry{
			ID: a.Ref, Name: a.Label, Role: "Agent", IsAgent: true,
			Produces: string(a.Produces), MediaKinds: kinds, Fulfillable: a.Fulfillable,
		})
	}

	// The agent half is static and independent of the user store, so a people
	// lookup failure must NOT take agent mentions down with it (ISI-8205): the
	// old code returned 500 for the whole directory — including agents — on any
	// Store.List() error, which is exactly how @mention autocomplete could go
	// dark. Degrade to agents-only and log, rather than failing the request.
	if users, err := s.auth.Store.List(); err != nil {
		s.log.Error("booth mention directory: user list failed; serving agents only", "err", err)
	} else {
		for _, u := range users {
			out.People = append(out.People, mentionEntry{ID: u.Username, Name: u.Username, Role: string(u.Role)})
		}
	}

	writeJSON(w, http.StatusOK, out)
}
