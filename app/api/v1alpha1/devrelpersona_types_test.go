package v1alpha1

import (
	"reflect"
	"testing"
)

// TestDevRelPersonaSpecDeepCopyContentKinds guards that the regenerated
// deepcopy performs a true copy of the ContentKinds slice (ISI-7424): a deep
// copy must be equal in value yet backed by a distinct array, so mutating the
// copy never writes through to the original.
func TestDevRelPersonaSpecDeepCopyContentKinds(t *testing.T) {
	orig := DevRelPersonaSpec{
		Owner:              OwnerRef{Subject: "alice"},
		PrimaryContentKind: PrimaryContentBlog,
		ContentKinds:       []PrimaryContentKind{PrimaryContentBlog, PrimaryContentVideo},
	}

	cp := orig.DeepCopy()
	if !reflect.DeepEqual(orig, *cp) {
		t.Fatalf("deepcopy differs from original:\n orig=%+v\n copy=%+v", orig, *cp)
	}

	// Mutating the copy must not affect the original — proves the slice was
	// copied, not aliased.
	cp.ContentKinds[0] = PrimaryContentTalk
	if orig.ContentKinds[0] != PrimaryContentBlog {
		t.Fatalf("mutating copy wrote through to original: %v", orig.ContentKinds)
	}
}

// TestDevRelPersonaSpecDeepCopyNilContentKinds confirms a nil ContentKinds
// round-trips to nil (backward compatibility: personas predating multi-select).
func TestDevRelPersonaSpecDeepCopyNilContentKinds(t *testing.T) {
	orig := DevRelPersonaSpec{Owner: OwnerRef{Subject: "bob"}}
	cp := orig.DeepCopy()
	if cp.ContentKinds != nil {
		t.Fatalf("nil ContentKinds should stay nil, got %v", cp.ContentKinds)
	}
}

// TestResolveDeliveryRoute exercises the ISI-8059 board constraints: many
// sources resolve to one destination, same-repo (F→F) is a valid route, and an
// unmatched source falls back (ok==false) rather than failing closed.
func TestResolveDeliveryRoute(t *testing.T) {
	spec := DevRelPersonaSpec{
		Owner: OwnerRef{Subject: "alice"},
		DeliveryRoutes: []DeliveryRoute{
			{SourceRepo: "org/E", DestinationRepo: "org/B"},
			{SourceRepo: "org/A", DestinationRepo: "org/B", PathTemplate: "blog/{slug}/index.md"},
			{SourceRepo: "org/F", DestinationRepo: "org/F"},
		},
	}

	cases := []struct {
		name       string
		source     string
		wantOK     bool
		wantDest   string
		wantPath   string
	}{
		{"many-to-one E->B", "org/E", true, "org/B", ""},
		{"many-to-one A->B with path", "org/A", true, "org/B", "blog/{slug}/index.md"},
		{"same-repo F->F", "org/F", true, "org/F", ""},
		{"unmatched falls back", "org/Z", false, "", ""},
		{"trimmed match", "  org/E  ", true, "org/B", ""},
		{"empty source no match", "", false, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, ok := spec.ResolveDeliveryRoute(tc.source)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if ok {
				if r.DestinationRepo != tc.wantDest {
					t.Fatalf("destination = %q, want %q", r.DestinationRepo, tc.wantDest)
				}
				if r.PathTemplate != tc.wantPath {
					t.Fatalf("pathTemplate = %q, want %q", r.PathTemplate, tc.wantPath)
				}
			}
		})
	}

	// Empty route table => every source falls back (never fails closed).
	empty := DevRelPersonaSpec{Owner: OwnerRef{Subject: "bob"}}
	if _, ok := empty.ResolveDeliveryRoute("org/A"); ok {
		t.Fatal("empty route table resolved a route; want fallback (ok==false)")
	}
}
