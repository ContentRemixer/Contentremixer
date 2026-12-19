package memkeys

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestHS256TokenSourceMintsVerifiableJWT(t *testing.T) {
	secret := []byte("super-secret")
	fixed := time.Unix(1_700_000_000, 0)
	ts := &HS256TokenSource{
		Secret:    secret,
		CompanyID: "cr-tenant",
		Subject:   "media-actor",
		TTL:       time.Minute,
		Now:       func() time.Time { return fixed },
	}

	tok, err := ts.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3 JWT segments, got %d", len(parts))
	}

	// Header is the fixed HS256 header.
	hdr, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if string(hdr) != `{"alg":"HS256","typ":"JWT"}` {
		t.Fatalf("unexpected header: %s", hdr)
	}

	// Claims carry company_id, sub, and an exp == iat+TTL.
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("payload decode: %v", err)
	}
	var claims struct {
		CompanyID string `json:"company_id"`
		Sub       string `json:"sub"`
		Iat       int64  `json:"iat"`
		Exp       int64  `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("claims: %v", err)
	}
	if claims.CompanyID != "cr-tenant" || claims.Sub != "media-actor" {
		t.Fatalf("wrong claims: %+v", claims)
	}
	if claims.Iat != fixed.Unix() || claims.Exp != fixed.Add(time.Minute).Unix() {
		t.Fatalf("wrong temporal claims: iat=%d exp=%d", claims.Iat, claims.Exp)
	}

	// Signature verifies with the same secret — a server would accept it.
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[2]), []byte(want)) {
		t.Fatal("signature does not verify")
	}
}

func TestHS256TokenSourceDefaultsAndGuards(t *testing.T) {
	// Missing secret / claims are non-retriable input errors.
	for _, ts := range []*HS256TokenSource{
		{CompanyID: "t", Subject: "s"},        // no secret
		{Secret: []byte("k"), Subject: "s"},   // no company_id
		{Secret: []byte("k"), CompanyID: "t"}, // no sub
	} {
		if _, err := ts.Token(context.Background()); err == nil || Retriable(err) {
			t.Fatalf("expected non-retriable input error, got %v", err)
		}
	}

	// Zero TTL falls back to DefaultTokenTTL.
	fixed := time.Unix(1_700_000_000, 0)
	ts := &HS256TokenSource{Secret: []byte("k"), CompanyID: "t", Subject: "s", Now: func() time.Time { return fixed }}
	tok, err := ts.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	payload, _ := base64.RawURLEncoding.DecodeString(strings.Split(tok, ".")[1])
	var claims struct {
		Exp int64 `json:"exp"`
	}
	_ = json.Unmarshal(payload, &claims)
	if claims.Exp != fixed.Add(DefaultTokenTTL).Unix() {
		t.Fatalf("zero TTL did not default: exp=%d", claims.Exp)
	}
}
