package workspace

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// S3Snapshotter is the live rustfs transport: it PUTs/GETs the workspace
// archive as an S3 object at <bucket>/<actorID>/workspace.tar over the rustfs
// endpoint (rustfs.ate-system.svc:9000, bucket ate-snapshots, creds
// kagent-rustfs-credentials — ISI-8400/ISI-8592). rustfs is S3-compatible, so
// we speak S3 directly rather than adding MinIO (no MinIO — board directive);
// the request signing is a minimal, self-contained AWS SigV4 (no new dep) and
// is proven against the canonical AWS test vector in s3_test.go.
//
// Only two verbs are used (PutObject, GetObject), path-style, no multipart — a
// single git checkout tar is comfortably one object. Anything richer belongs in
// a real SDK, which we deliberately avoid for this bounded surface.
type S3Snapshotter struct {
	// Endpoint is the rustfs origin, e.g. "http://rustfs.ate-system.svc:9000".
	// No trailing slash. http:// is in-cluster (service mesh handles transport);
	// https:// works too.
	Endpoint string
	// Bucket is the snapshot bucket, "ate-snapshots".
	Bucket string
	// Region is the SigV4 region. rustfs ignores it semantically but it MUST
	// match what the credentials were minted for; defaults to "us-east-1".
	Region string
	// AccessKey / SecretKey are the S3 credentials (kagent-rustfs-credentials).
	AccessKey string
	SecretKey string
	// HTTP is the client; defaults to a 60s-timeout client when nil (a checkout
	// tar upload is larger than a control-plane call).
	HTTP *http.Client
	// now is injectable for the signing test; defaults to time.Now.
	now func() time.Time
}

var _ Snapshotter = (*S3Snapshotter)(nil)

func (s *S3Snapshotter) httpClient() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return &http.Client{Timeout: 60 * time.Second}
}

func (s *S3Snapshotter) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// objectKey is <actorID>/workspace.tar — the per-actor key within the bucket.
func objectKey(actorID string) string { return actorID + "/" + ObjectName }

// Save implements Snapshotter via S3 PutObject.
func (s *S3Snapshotter) Save(ctx context.Context, actorID string, archive []byte) error {
	req, err := s.newRequest(ctx, http.MethodPut, objectKey(actorID), archive)
	if err != nil {
		return err
	}
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return fmt.Errorf("workspace: s3 put %s: %w", actorID, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("workspace: s3 put %s: %s: %s", actorID, resp.Status, readBodyErr(resp.Body))
	}
	return nil
}

// Load implements Snapshotter via S3 GetObject. A 404 maps to ErrNoSnapshot.
func (s *S3Snapshotter) Load(ctx context.Context, actorID string) ([]byte, error) {
	req, err := s.newRequest(ctx, http.MethodGet, objectKey(actorID), nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("workspace: s3 get %s: %w", actorID, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNoSnapshot
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("workspace: s3 get %s: %s: %s", actorID, resp.Status, readBodyErr(resp.Body))
	}
	return io.ReadAll(resp.Body)
}

// newRequest builds and SigV4-signs a path-style S3 request for key under the
// bucket. body is nil for GET.
func (s *S3Snapshotter) newRequest(ctx context.Context, method, key string, body []byte) (*http.Request, error) {
	region := s.Region
	if region == "" {
		region = "us-east-1"
	}
	url := strings.TrimRight(s.Endpoint, "/") + "/" + s.Bucket + "/" + encodePath(key)
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	signV4(req, body, s.AccessKey, s.SecretKey, region, "s3", s.clock().UTC())
	return req, nil
}

// signV4 signs req in place with AWS Signature Version 4 (header auth). It signs
// the host header, x-amz-date, x-amz-content-sha256, and every other header
// already set on req — so callers control the signed set by what they attach.
// payload is the request body (nil/empty => the sha256 of the empty string, the
// correct hash for a bodyless GET).
func signV4(req *http.Request, payload []byte, accessKey, secretKey, region, service string, t time.Time) {
	amzDate := t.Format("20060102T150405Z")
	dateStamp := t.Format("20060102")

	payloadHash := hex.EncodeToString(sha256sum(payload))
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	// Collect headers to sign: host + everything on the request.
	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	signed := map[string]string{"host": host}
	for k, v := range req.Header {
		signed[strings.ToLower(k)] = strings.TrimSpace(strings.Join(v, ","))
	}
	names := make([]string, 0, len(signed))
	for k := range signed {
		names = append(names, k)
	}
	sort.Strings(names)

	var canonHeaders strings.Builder
	for _, n := range names {
		canonHeaders.WriteString(n)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(signed[n])
		canonHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(names, ";")

	canonicalURI := req.URL.EscapedPath()
	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		req.URL.RawQuery, // empty for our two verbs
		canonHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := strings.Join([]string{dateStamp, region, service, "aws4_request"}, "/")
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(sha256sum([]byte(canonicalRequest))),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, scope, signedHeaders, signature,
	))
}

func sha256sum(b []byte) []byte {
	h := sha256.Sum256(b)
	return h[:]
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}

// encodePath URI-encodes each path segment per RFC 3986 (unreserved chars pass
// through), preserving the '/' separators — the canonical-URI encoding S3
// SigV4 expects for an object key.
func encodePath(key string) string {
	segs := strings.Split(key, "/")
	for i, seg := range segs {
		segs[i] = encodeSegment(seg)
	}
	return strings.Join(segs, "/")
}

func encodeSegment(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

func readBodyErr(r io.Reader) string {
	raw, _ := io.ReadAll(io.LimitReader(r, 1<<12))
	msg := strings.TrimSpace(string(raw))
	if msg == "" {
		return "no body"
	}
	return msg
}
