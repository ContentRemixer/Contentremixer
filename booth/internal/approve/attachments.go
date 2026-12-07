package approve

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	appcontent "github.com/ContentRemixer/Contentremixer/app/content"
)

// attachmentImage matches a markdown image whose URL is a booth-internal
// attachment reference (ISI-8220): `![alt](/v1/attachments/<id>)`, optionally
// followed by a `"title"` or other trailing token inside the parens. Group 1 is
// the alt text, group 2 the attachment id, group 3 the preserved trailing part.
// An already-public `http(s)` image URL never starts with `/v1/attachments/`,
// so it never matches and passes through unchanged.
var attachmentImage = regexp.MustCompile(`!\[([^\]]*)\]\(/v1/attachments/([^)\s"]+)([^)]*)\)`)

// rewriteAttachmentImages rewrites every booth-internal attachment image token
// in bodyMd to a repo-relative path and returns the rewritten body plus the
// deduplicated set of assets to commit alongside the article (ISI-8220). The
// FE insert path (ISI-8210) writes the booth-internal URL `/v1/attachments/{id}`
// into the draft body — correct for in-app review/edit, but unreachable from a
// published article on GitHub. At ship time C3 copies the bytes into the repo
// and points the body at them instead.
//
// articlePath is the repo path the article file is written to. Assets are
// co-located under an `assets/` directory beside the article, and each token is
// rewritten to a path relative to the article's own directory, so the image
// resolves both in GitHub-rendered markdown (relative links resolve against the
// file's directory) and in typical static-site output — with no knowledge of
// the repo root and no booth-auth dependency.
//
// resolve fetches an attachment's bytes+mime by id (the §6.3-gated store read).
// A referenced attachment that cannot be resolved fails CLOSED (the resolve
// error is returned) rather than shipping a dangling booth URL that 404s in the
// published article. The copy is idempotent: the asset path is derived
// deterministically from the attachment id + mime, so re-publishing writes the
// same path with the same bytes.
func rewriteAttachmentImages(bodyMd, articlePath string, resolve func(id string) (appcontent.Attachment, error)) (string, []PublishAsset, error) {
	dir := path.Dir(strings.TrimLeft(articlePath, "/"))
	if dir == "." {
		dir = ""
	}

	seen := map[string]string{} // attachment id -> rewritten relative URL
	var assets []PublishAsset
	var firstErr error

	out := attachmentImage.ReplaceAllStringFunc(bodyMd, func(tok string) string {
		m := attachmentImage.FindStringSubmatch(tok)
		alt, id, tail := m[1], m[2], m[3]

		rel, ok := seen[id]
		if !ok {
			att, err := resolve(id)
			if err != nil {
				if firstErr == nil {
					firstErr = fmt.Errorf("design asset %q: %w", id, err)
				}
				return tok // leave unchanged; the caller fails on firstErr
			}
			name := assetFileName(id, att.Mime)
			repoPath := "assets/" + name
			if dir != "" {
				repoPath = dir + "/assets/" + name
			}
			rel = "assets/" + name
			seen[id] = rel
			assets = append(assets, PublishAsset{Path: repoPath, Data: att.Bytes})
		}
		return "![" + alt + "](" + rel + tail + ")"
	})
	if firstErr != nil {
		return "", nil, firstErr
	}
	return out, assets, nil
}

// assetFileName derives a deterministic, path-safe file name for a copied
// attachment: a sanitized id plus an extension inferred from the mime type. The
// same id+mime always yields the same name, which is what makes the copy
// idempotent across re-publishes.
func assetFileName(id, mime string) string {
	base := sanitizeSlug(id)
	if base == "" {
		base = "asset"
	}
	return base + extForMime(mime)
}

// sanitizeSlug keeps only path-safe characters, folding every other run to a
// single dash so the name is a single flat path segment.
func sanitizeSlug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

// extForMime maps an attachment mime type to a file extension. Unknown types
// fall back to ".bin" — the bytes still publish and the relative link still
// resolves; only the extension is generic.
func extForMime(mime string) string {
	switch strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0])) {
	case "image/png":
		return ".png"
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/svg+xml":
		return ".svg"
	default:
		return ".bin"
	}
}
