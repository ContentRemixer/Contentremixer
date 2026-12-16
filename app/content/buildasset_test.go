package content

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

// TestBuildAsset_VideoMP4FirstClass covers ISI-8365: a video/mp4 deliverable is
// stored first-class — the data-URL envelope mime is adopted, the raw bytes are
// decoded verbatim, and the deterministic id/URL are derived from the request.
func TestBuildAsset_VideoMP4FirstClass(t *testing.T) {
	// A minimal ISO-BMFF (mp4) "ftyp" box header followed by filler.
	raw := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'},
		bytes.Repeat([]byte{0xAB}, 64)...)

	t.Run("data-url envelope adopts video/mp4 mime", func(t *testing.T) {
		dataURL := "data:video/mp4;base64," + base64.StdEncoding.EncodeToString(raw)
		att, ref, err := BuildAsset("req-1", "c-1", dataURL, "", 0, 0)
		if err != nil {
			t.Fatalf("BuildAsset: %v", err)
		}
		if att.Mime != "video/mp4" || ref.Mime != "video/mp4" {
			t.Fatalf("mime: att=%q ref=%q, want video/mp4", att.Mime, ref.Mime)
		}
		if !bytes.Equal(att.Bytes, raw) {
			t.Fatalf("decoded bytes differ from source")
		}
		if att.ID != "asset-req-1" || ref.URL != "/v1/attachments/asset-req-1" {
			t.Fatalf("id/url: id=%q url=%q", att.ID, ref.URL)
		}
	})

	t.Run("explicit mime wins over bare base64", func(t *testing.T) {
		att, _, err := BuildAsset("req-2", "c-1", base64.StdEncoding.EncodeToString(raw), "video/mp4", 0, 0)
		if err != nil {
			t.Fatalf("BuildAsset: %v", err)
		}
		if att.Mime != "video/mp4" {
			t.Fatalf("mime: %q, want video/mp4", att.Mime)
		}
	})

	t.Run("a large mp4 round-trips (no inline cap in the store layer)", func(t *testing.T) {
		big := bytes.Repeat([]byte{0x01, 0x02, 0x03, 0x04}, 2*1024*1024) // 8 MiB
		dataURL := "data:video/mp4;base64," + base64.StdEncoding.EncodeToString(big)
		att, _, err := BuildAsset("req-3", "c-1", dataURL, "", 0, 0)
		if err != nil {
			t.Fatalf("BuildAsset large: %v", err)
		}
		if att.Mime != "video/mp4" || len(att.Bytes) != len(big) {
			t.Fatalf("large mp4: mime=%q len=%d (want video/mp4 len=%d)", att.Mime, len(att.Bytes), len(big))
		}
	})

	t.Run("data-url whitespace framing is stripped", func(t *testing.T) {
		b64 := base64.StdEncoding.EncodeToString(raw)
		// Wrap the payload like some MIME encoders do — must still decode.
		wrapped := "data:video/mp4;base64," + strings.Join([]string{b64[:8], b64[8:]}, "\n")
		att, _, err := BuildAsset("req-4", "c-1", wrapped, "", 0, 0)
		if err != nil {
			t.Fatalf("BuildAsset wrapped: %v", err)
		}
		if !bytes.Equal(att.Bytes, raw) {
			t.Fatalf("wrapped decode differs from source")
		}
	})
}
