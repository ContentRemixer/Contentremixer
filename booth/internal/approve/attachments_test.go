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
	out, assets, err := rewriteAttachmentAssets(body, "content/blog/my-post.md", func(id string) (appcontent.Attachment, error) {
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
	out, assets, err := rewriteAttachmentAssets(body, "post.md", func(id string) (appcontent.Attachment, error) {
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
	_, _, err := rewriteAttachmentAssets("![x](/v1/attachments/gone)", "p.md", func(string) (appcontent.Attachment, error) {
		return appcontent.Attachment{}, sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("want wrapped resolve error, got %v", err)
	}
}

func mp4Att(id string) appcontent.Attachment {
	return appcontent.Attachment{ID: id, ContentID: "c-1", Mime: "video/mp4", Bytes: []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p'}}
}

// A delivered video embeds as a raw <video> tag (ISI-8366); publish rewrites only
// the src to a repo-relative .mp4, preserving the other attributes, copies the
// bytes, and leaves markdown images + public <video> srcs untouched.
func TestRewriteAttachmentAssets_RewritesVideoTag(t *testing.T) {
	body := "intro\n\n<video controls src=\"/v1/attachments/clip-1\" aria-label=\"demo reel\"></video>\n\n" +
		"![a diagram](/v1/attachments/asset-x)\n\n<video controls src=\"https://cdn/ok.mp4\"></video>\n"
	out, assets, err := rewriteAttachmentAssets(body, "content/blog/my-post.md", func(id string) (appcontent.Attachment, error) {
		if strings.HasPrefix(id, "clip") {
			return mp4Att(id), nil
		}
		return pngAtt(id), nil
	})
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if want := "<video controls src=\"assets/clip-1.mp4\" aria-label=\"demo reel\"></video>"; !strings.Contains(out, want) {
		t.Fatalf("missing rewritten video tag %q in %q", want, out)
	}
	if !strings.Contains(out, "![a diagram](assets/asset-x.png)") {
		t.Fatalf("image token not rewritten alongside video: %q", out)
	}
	// Public (non-attachment) video src passes through untouched.
	if !strings.Contains(out, "<video controls src=\"https://cdn/ok.mp4\"></video>") {
		t.Fatalf("public video src altered: %q", out)
	}
	if len(assets) != 2 {
		t.Fatalf("want 2 assets (video + image), got %d: %+v", len(assets), assets)
	}
	var gotMp4 bool
	for _, a := range assets {
		if a.Path == "content/blog/assets/clip-1.mp4" {
			gotMp4 = true
		}
	}
	if !gotMp4 {
		t.Fatalf("mp4 asset path missing: %+v", assets)
	}
}

func TestExtForMime(t *testing.T) {
	for mime, want := range map[string]string{
		"image/png":              ".png",
		"image/jpeg":             ".jpg",
		"image/svg+xml":          ".svg",
		"image/webp":             ".webp",
		"image/png; charset=foo": ".png",
		"video/mp4":              ".mp4",
		"video/webm":             ".webm",
		"application/pdf":        ".bin",
	} {
		if got := extForMime(mime); got != want {
			t.Fatalf("extForMime(%q) = %q, want %q", mime, got, want)
		}
	}
}
