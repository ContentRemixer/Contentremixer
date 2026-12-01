package server

import (
	"encoding/json"
	"net/http"
	"strings"
)

// routeName maps a CR kind to its lower-case plural path segment, matching the
// Kubernetes resource plural. "ModelProfile" -> "modelprofiles", "ReferenceRepo"
// -> "referencerepos", "ContentPolicy" -> "contentpolicies" (consonant + y ->
// ies, like the k8s plural the CRD/RBAC/webhook use).
func routeName(kind string) string {
	l := strings.ToLower(kind)
	if strings.HasSuffix(l, "y") && len(l) >= 2 && !isVowel(l[len(l)-2]) {
		return l[:len(l)-1] + "ies"
	}
	return l + "s"
}

func isVowel(b byte) bool {
	switch b {
	case 'a', 'e', 'i', 'o', 'u':
		return true
	}
	return false
}

// writeJSON serializes v as the response body with the given status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError writes a small JSON error envelope.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
