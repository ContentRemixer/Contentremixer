package webhook

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
)

// DevRelPersonaCustomValidator enforces the DevRelPersona admission rules
// (design §6 ownership, P2-A). It follows the Phase-1 ModelProfile/
// ReferenceRepo pattern: field-level enum/pattern checks live in the CRD
// OpenAPI schema and value defaulting is schema-driven (+kubebuilder:default),
// while this validating webhook adds the cross-field invariants OpenAPI
// cannot express:
//   - require owner: spec.owner.subject must be non-empty (unlike the
//     Admin-owned Phase-1 CRDs, a persona is always owned by a DevRel);
//   - reject unknown reference kind: a defence-in-depth re-check of the
//     CRD enum so the error message names the allowed kinds;
//   - reject unknown content-format-target content type: the same
//     defence-in-depth re-check for spec.contentFormatTargets (D1b, ISI-7370);
//   - reject unknown contentKinds item, and require primaryContentKind to be a
//     member of a non-empty contentKinds so the derived dominant can never
//     drift out of the multi-select set (ISI-7424). Empty contentKinds is
//     backward compatible — only primaryContentKind is considered, as before.
type DevRelPersonaCustomValidator struct{}

var _ admission.CustomValidator = &DevRelPersonaCustomValidator{}

// SetupWithManager registers the validating webhook with the manager.
func (v *DevRelPersonaCustomValidator) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr).
		For(&contentremixerv1alpha1.DevRelPersona{}).
		WithValidator(v).
		Complete()
}

// +kubebuilder:webhook:path=/validate-contentremixer-io-v1alpha1-devrelpersona,mutating=false,failurePolicy=fail,sideEffects=None,groups=contentremixer.io,resources=devrelpersonas,verbs=create;update,versions=v1alpha1,name=vdevrelpersona-v1alpha1.contentremixer.io,admissionReviewVersions=v1

// ValidateCreate implements admission.CustomValidator.
func (v *DevRelPersonaCustomValidator) ValidateCreate(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	p, ok := obj.(*contentremixerv1alpha1.DevRelPersona)
	if !ok {
		return nil, fmt.Errorf("expected a DevRelPersona but got %T", obj)
	}
	logf.FromContext(ctx).Info("validation for DevRelPersona create", "name", p.Name)
	return nil, validateDevRelPersona(p)
}

// ValidateUpdate implements admission.CustomValidator.
func (v *DevRelPersonaCustomValidator) ValidateUpdate(ctx context.Context, _, newObj runtime.Object) (admission.Warnings, error) {
	p, ok := newObj.(*contentremixerv1alpha1.DevRelPersona)
	if !ok {
		return nil, fmt.Errorf("expected a DevRelPersona but got %T", newObj)
	}
	logf.FromContext(ctx).Info("validation for DevRelPersona update", "name", p.Name)
	return nil, validateDevRelPersona(p)
}

// ValidateDelete implements admission.CustomValidator.
func (v *DevRelPersonaCustomValidator) ValidateDelete(_ context.Context, _ runtime.Object) (admission.Warnings, error) {
	return nil, nil
}

func validateDevRelPersona(p *contentremixerv1alpha1.DevRelPersona) error {
	var errs field.ErrorList

	if p.Spec.Owner.Subject == "" {
		errs = append(errs, field.Required(
			field.NewPath("spec", "owner", "subject"),
			"a DevRelPersona must be owned by a DevRel (spec.owner.subject is required)",
		))
	}

	for i, ref := range p.Spec.References {
		if !knownReferenceKind(ref.Kind) {
			errs = append(errs, field.NotSupported(
				field.NewPath("spec", "references").Index(i).Child("kind"),
				ref.Kind,
				contentremixerv1alpha1.KnownReferenceKinds,
			))
		}
	}

	for i, t := range p.Spec.ContentFormatTargets {
		if !knownContentFormatType(t.ContentType) {
			errs = append(errs, field.NotSupported(
				field.NewPath("spec", "contentFormatTargets").Index(i).Child("contentType"),
				t.ContentType,
				contentremixerv1alpha1.KnownContentFormatTypes,
			))
		}
	}

	for i, k := range p.Spec.ContentKinds {
		if !knownPrimaryContentKind(k) {
			errs = append(errs, field.NotSupported(
				field.NewPath("spec", "contentKinds").Index(i),
				k,
				contentremixerv1alpha1.KnownPrimaryContentKinds,
			))
		}
	}
	// When the multi-select set is provided, the derived dominant must live in it
	// (ISI-7424 auto-derive primary = first selected). Empty contentKinds stays
	// backward compatible: primaryContentKind is validated by the CRD enum alone.
	if len(p.Spec.ContentKinds) > 0 && p.Spec.PrimaryContentKind != "" &&
		!containsPrimaryContentKind(p.Spec.ContentKinds, p.Spec.PrimaryContentKind) {
		errs = append(errs, field.Invalid(
			field.NewPath("spec", "primaryContentKind"),
			p.Spec.PrimaryContentKind,
			"primaryContentKind must be one of spec.contentKinds when contentKinds is set",
		))
	}

	// Delivery routes (ISI-8059): sourceRepo/destinationRepo are required+non-empty
	// by the CRD; re-check the "owner/name" shape here so a malformed route is
	// rejected at admission rather than stamping a bad TargetRepo the publish path
	// only discovers at publish time. PathTemplate/branch fields are free-form.
	for i, rt := range p.Spec.DeliveryRoutes {
		if !looksLikeRepo(rt.SourceRepo) {
			errs = append(errs, field.Invalid(
				field.NewPath("spec", "deliveryRoutes").Index(i).Child("sourceRepo"),
				rt.SourceRepo, `must be a GitHub "owner/name" repository`))
		}
		if !looksLikeRepo(rt.DestinationRepo) {
			errs = append(errs, field.Invalid(
				field.NewPath("spec", "deliveryRoutes").Index(i).Child("destinationRepo"),
				rt.DestinationRepo, `must be a GitHub "owner/name" repository`))
		}
	}

	if len(errs) > 0 {
		return apierrors.NewInvalid(
			contentremixerv1alpha1.GroupVersion.WithKind("DevRelPersona").GroupKind(),
			p.Name, errs)
	}
	return nil
}

// looksLikeRepo reports whether s is a plausible GitHub "owner/name" slug: a
// single slash with non-empty, slash-free owner and name. Mirrors the publish
// path's repo guard so a route rejected here can never surprise publish later.
func looksLikeRepo(s string) bool {
	owner, name, ok := strings.Cut(strings.TrimSpace(s), "/")
	return ok && owner != "" && name != "" && !strings.Contains(name, "/")
}

func knownReferenceKind(kind string) bool {
	for _, k := range contentremixerv1alpha1.KnownReferenceKinds {
		if k == kind {
			return true
		}
	}
	return false
}

func knownContentFormatType(t contentremixerv1alpha1.ContentFormatType) bool {
	for _, k := range contentremixerv1alpha1.KnownContentFormatTypes {
		if k == t {
			return true
		}
	}
	return false
}

func knownPrimaryContentKind(k contentremixerv1alpha1.PrimaryContentKind) bool {
	return containsPrimaryContentKind(contentremixerv1alpha1.KnownPrimaryContentKinds, k)
}

func containsPrimaryContentKind(set []contentremixerv1alpha1.PrimaryContentKind, k contentremixerv1alpha1.PrimaryContentKind) bool {
	for _, v := range set {
		if v == k {
			return true
		}
	}
	return false
}
