package approve

import (
	"errors"
	"strings"
	"testing"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
)

func pngAtt(id string) appcontent.Attachment {
	return appcontent.Attachment{ID: id, ContentID: "c-1", Mime: "image/png", Bytes: []byte{0x89, 'P', 'N', 'G'}}
}

func TestRewriteAttachmentImages_RewritesCopiesAndPassesThrough(t *testing.T) {
	body := "intro\n\n![a diagram](/v1/attachments/asset-x)\n\n![public](https://cdn/ok.png)\n![rel](./local.png)\n"
	out, assets, err := rewriteAttachmentImages(body, "content/blog/my-post.md", func(id string) (appcontent.Attachment, error) {
		return pngAtt(id), nil
	})
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	// Booth URL rewritten relative to the article directory.
	if want := "![a diagram](assets/asset-x.png)"; !strings.Contains(out, want) {
		t.Fatalf("missing rewritten token %q in %q", want, out)
	}
	// Non-attachment URLs untouched.
	if !strings.Contains(out, "![public](https://cdn/ok.png)") || !strings.Contains(out, "![rel](./local.png)") {
		t.Fatalf("non-attachment images altered: %q", out)
	}
	if len(assets) != 1 || assets[0].Path != "content/blog/assets/asset-x.png" {
		t.Fatalf("asset path wrong: %+v", assets)
	}
}

// Same attachment referenced twice copies the bytes once (idempotent within a
// publish) but rewrites both tokens.
func TestRewriteAttachmentImages_DedupesRepeatedAttachment(t *testing.T) {
	body := "![one](/v1/attachments/asset-x)\n![two](/v1/attachments/asset-x)\n"
	n := 0
	out, assets, err := rewriteAttachmentImages(body, "post.md", func(id string) (appcontent.Attachment, error) {
		n++
		return pngAtt(id), nil
	})
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if n != 1 {
		t.Fatalf("resolve called %d times, want 1 (deduped)", n)
	}
	if len(assets) != 1 {
		t.Fatalf("want 1 asset, got %d", len(assets))
	}
	// Root-dir article: relative URL has no directory prefix.
	if !strings.Contains(out, "![one](assets/asset-x.png)") || !strings.Contains(out, "![two](assets/asset-x.png)") {
		t.Fatalf("both tokens should be rewritten: %q", out)
	}
	if assets[0].Path != "assets/asset-x.png" {
		t.Fatalf("root-dir asset path = %q", assets[0].Path)
	}
}

func TestRewriteAttachmentImages_FailsClosedOnResolveError(t *testing.T) {
	sentinel := errors.New("not found")
	_, _, err := rewriteAttachmentImages("![x](/v1/attachments/gone)", "p.md", func(string) (appcontent.Attachment, error) {
		return appcontent.Attachment{}, sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("want wrapped resolve error, got %v", err)
	}
}

func TestExtForMime(t *testing.T) {
	for mime, want := range map[string]string{
		"image/png":              ".png",
		"image/jpeg":             ".jpg",
		"image/svg+xml":          ".svg",
		"image/webp":             ".webp",
		"image/png; charset=foo": ".png",
		"application/pdf":        ".bin",
	} {
		if got := extForMime(mime); got != want {
			t.Fatalf("extForMime(%q) = %q, want %q", mime, got, want)
		}
	}
}
