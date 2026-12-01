// ContentPolicy admission validation (ISI-8077, follow-up to ISI-8051 A1).
package webhook

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	contentremixerv1alpha1 "github.com/ContentRemixer/Contentremixer/app/api/v1alpha1"
)

// ContentPolicyCustomValidator enforces the ContentPolicy singleton invariant
// (ISI-8077): at most one ContentPolicy per namespace. ContentPolicy is GLOBAL
// scrub config (one allowlist/severity policy shared across reference repos,
// mirroring ContentStyle), so a second CR is an operator mistake, not a valid
// state. The checker's resolver already tolerates a multi-match (it picks the
// first by name deterministically), so this is hardening — it turns a silent
// "which one wins?" ambiguity into a clear admission error at author time.
//
// Field-level shape (rule ids, severity values, enum membership) is already
// enforced by the CRD OpenAPI schema; this webhook only adds the cross-object
// invariant OpenAPI cannot express, exactly like ContentStyleCustomValidator's
// per-format uniqueness check.
type ContentPolicyCustomValidator struct {
	Client client.Client
}

var _ admission.CustomValidator = &ContentPolicyCustomValidator{}

// SetupWithManager registers the validating webhook with the manager.
func (v *ContentPolicyCustomValidator) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr).
		For(&contentremixerv1alpha1.ContentPolicy{}).
		WithValidator(v).
		Complete()
}

// +kubebuilder:webhook:path=/validate-contentremixer-io-v1alpha1-contentpolicy,mutating=false,failurePolicy=fail,sideEffects=None,groups=contentremixer.io,resources=contentpolicies,verbs=create;update,versions=v1alpha1,name=vcontentpolicy-v1alpha1.contentremixer.io,admissionReviewVersions=v1

// ValidateCreate implements admission.CustomValidator.
func (v *ContentPolicyCustomValidator) ValidateCreate(ctx context.Context, obj runtime.Object) (admission.Warnings, error) {
	cp, ok := obj.(*contentremixerv1alpha1.ContentPolicy)
	if !ok {
		return nil, fmt.Errorf("expected a ContentPolicy but got %T", obj)
	}
	logf.FromContext(ctx).Info("validation for ContentPolicy create", "name", cp.Name)
	return nil, v.validate(ctx, cp)
}

// ValidateUpdate implements admission.CustomValidator.
func (v *ContentPolicyCustomValidator) ValidateUpdate(ctx context.Context, _, newObj runtime.Object) (admission.Warnings, error) {
	cp, ok := newObj.(*contentremixerv1alpha1.ContentPolicy)
	if !ok {
		return nil, fmt.Errorf("expected a ContentPolicy but got %T", newObj)
	}
	logf.FromContext(ctx).Info("validation for ContentPolicy update", "name", cp.Name)
	return nil, v.validate(ctx, cp)
}

// ValidateDelete implements admission.CustomValidator.
func (v *ContentPolicyCustomValidator) ValidateDelete(_ context.Context, _ runtime.Object) (admission.Warnings, error) {
	return nil, nil
}

// validate lists the OTHER ContentPolicies in the namespace and rejects the
// object when any already exists (singleton). An UPDATE of the sole CR passes:
// the existing object self-matches by UID or name and is skipped.
func (v *ContentPolicyCustomValidator) validate(ctx context.Context, cp *contentremixerv1alpha1.ContentPolicy) error {
	var all contentremixerv1alpha1.ContentPolicyList
	if err := v.Client.List(ctx, &all, client.InNamespace(cp.Namespace)); err != nil {
		return err
	}
	var errs field.ErrorList
	for i := range all.Items {
		other := all.Items[i]
		// Self-match: on UPDATE the existing object appears in the list (match
		// by UID or name); on CREATE no other object with the same name can
		// survive, so a name match is a safe self-skip in both paths.
		if other.UID == cp.UID || other.Name == cp.Name {
			continue
		}
		errs = append(errs, field.Forbidden(
			field.NewPath("metadata", "name"),
			fmt.Sprintf("a ContentPolicy (%s) already exists in namespace %q; ContentPolicy is a singleton (one global scrub policy per namespace) — edit the existing one instead", other.Name, cp.Namespace),
		))
		break
	}
	if len(errs) > 0 {
		return apierrors.NewInvalid(
			contentremixerv1alpha1.GroupVersion.WithKind("ContentPolicy").GroupKind(),
			cp.Name, errs)
	}
	return nil
}
