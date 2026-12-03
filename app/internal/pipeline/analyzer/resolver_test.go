package analyzer

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ContentRemixer/Contentremixer/app/internal/pipeline"
)

// TestLocalFSResolverRepoRoot covers the per-repo → base fallback matrix.
func TestLocalFSResolverRepoRoot(t *testing.T) {
	base := t.TempDir()
	// Pre-populate one per-repo checkout; S2 is what clones these at runtime.
	perRepo := filepath.Join(base, "octo", "demo")
	if err := os.MkdirAll(perRepo, 0o755); err != nil {
		t.Fatal(err)
	}

	r := &LocalFSResolver{Base: base}
	cases := []struct {
		name, repo, want string
	}{
		{"per-repo checkout exists", "octo/demo", perRepo},
		{"no per-repo checkout → base", "octo/missing", base},
		{"empty repo → base", "", base},
		{"malformed (no slash) → base", "octo", base},
		{"path escape rejected → base", "../etc/passwd", base},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := r.Resolve(tc.repo).(*LocalFS).Root
			if got != tc.want {
				t.Fatalf("Resolve(%q).Root = %q, want %q", tc.repo, got, tc.want)
			}
		})
	}
}

// TestPerRepoDir covers the shared owner/name → <base>/<owner>/<name> mapping
// the resolver and the S2 cloner both key on (ISI-8159): a valid identity maps
// and reports ok, everything malformed/escaping reports ok=false and base.
func TestPerRepoDir(t *testing.T) {
	base := "/checkout"
	cases := []struct {
		name, repo, want string
		wantOK           bool
	}{
		{"valid", "octo/demo", filepath.Join(base, "octo", "demo"), true},
		{"empty", "", base, false},
		{"no slash", "octo", base, false},
		{"escape owner", "../etc/passwd", base, false},
		{"escape name", "octo/..", base, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := PerRepoDir(base, tc.repo)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("PerRepoDir(%q) = (%q, %v), want (%q, %v)", tc.repo, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// TestAnalyzerResolvesPerRepo proves the analyzer reads through the resolved
// per-repo FS (not a fixed FS) when a Resolver is set.
func TestAnalyzerResolvesPerRepo(t *testing.T) {
	base := t.TempDir()
	repoRoot := filepath.Join(base, "octo", "demo", "content", "blog", "post")
	if err := os.MkdirAll(repoRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoRoot, "meta.yaml"),
		[]byte("files:\n  post: body.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoRoot, "body.md"),
		[]byte("# Hello from octo/demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	a := &Analyzer{Resolver: &LocalFSResolver{Base: base}}
	// Commit resolution needs a .git; this run only exercises FS selection +
	// body read, so point the per-repo checkout at a detached-HEAD stub.
	gitDir := filepath.Join(base, "octo", "demo", ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "HEAD"),
		[]byte("3ae0a89b00000000000000000000000000000000\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s, err := a.Analyze(context.Background(), pipeline.RunContext{
		Repo:        "octo/demo",
		SourcePath:  "content/blog/post",
		InputFormat: FormatBlog,
	})
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if s.Body != "# Hello from octo/demo\n" {
		t.Fatalf("Body = %q, want the per-repo body", s.Body)
	}
}
