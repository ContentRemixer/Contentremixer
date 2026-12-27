package workspace

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestSignV4CanonicalVector proves the hand-rolled SigV4 against AWS's own
// published "GET Object" example (docs: Examples of the complete Signature
// Version 4 signing process). If this matches, rustfs — which validates the
// same SigV4 — will accept our requests.
func TestSignV4CanonicalVector(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=0-9")

	when := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	signV4(req, nil,
		"AKIAIOSFODNN7EXAMPLE",
		"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		"us-east-1", "s3", when)

	const wantSig = "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	auth := req.Header.Get("Authorization")
	if !strings.Contains(auth, "Signature="+wantSig) {
		t.Fatalf("signature mismatch.\n got: %s\nwant Signature=%s", auth, wantSig)
	}
	if !strings.Contains(auth, "SignedHeaders=host;range;x-amz-content-sha256;x-amz-date") {
		t.Fatalf("signed headers mismatch: %s", auth)
	}
}

// TestS3SnapshotterRoundTrip exercises Save→Load against a stub S3 endpoint,
// and confirms a missing object surfaces ErrNoSnapshot.
func TestS3SnapshotterRoundTrip(t *testing.T) {
	store := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" || r.Header.Get("X-Amz-Content-Sha256") == "" {
			t.Errorf("request not signed: %+v", r.Header)
		}
		switch r.Method {
		case http.MethodPut:
			body, _ := io.ReadAll(r.Body)
			store[r.URL.Path] = body
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := store[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write(b)
		}
	}))
	defer srv.Close()

	s := &S3Snapshotter{Endpoint: srv.URL, Bucket: "ate-snapshots", AccessKey: "ak", SecretKey: "sk"}
	ctx := context.Background()

	if _, err := s.Load(ctx, "act_missing"); !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("missing object: want ErrNoSnapshot, got %v", err)
	}

	want := []byte("gzip-tar-bytes")
	if err := s.Save(ctx, "act_1", want); err != nil {
		t.Fatalf("save: %v", err)
	}
	// The object must land at bucket/<actor>/workspace.tar.
	if _, ok := store["/ate-snapshots/act_1/workspace.tar"]; !ok {
		t.Fatalf("object key wrong; have %v", keys(store))
	}
	got, err := s.Load(ctx, "act_1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("round-trip mismatch: got %q want %q", got, want)
	}
}

func keys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
