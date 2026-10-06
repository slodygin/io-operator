/*
Copyright 2026 TODO(lodygin): assign copyright.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	addonsv1alpha1 "github.com/slodygin/io-operator/api/v1alpha1"
)

// Condition types reported on PersistentVolumeClaimLimited. They follow the
// standard Kubernetes API conventions for status conditions.
const (
	// ConditionReady is True once the backing claim is bound and serving at
	// the requested limit.
	ConditionReady = "Ready"

	// ConditionProgressing is True while the backing claim is still waiting to
	// be provisioned and bound.
	ConditionProgressing = "Progressing"

	// ConditionDegraded is True when the resource cannot be satisfied, for
	// example because the requested throughput is malformed or the claim was
	// lost.
	ConditionDegraded = "Degraded"
)

// ReasonClaimLost is the reason used on every condition when the backing claim
// lost its bound volume.
const ReasonClaimLost = "ClaimLost"

// speedLimitAnnotation records the requested throughput on the generated claim.
//
// Kubernetes has no first-class field for a bandwidth cap on a
// PersistentVolumeClaim, so the limit is carried as an annotation. That keeps
// the intent visible to CSI drivers and other tooling that know how to read it,
// but it is not enforced by the API server: a claim with this annotation still
// gets whatever throughput its storage class provides. Enforcing it needs
// driver support or an intermediary that shapes traffic, which is out of scope
// for this operator.
const speedLimitAnnotation = "addons.fdsa.in/speed-limit"

// claimLabels are applied to every generated PersistentVolumeClaim so the
// claims this operator owns can be found with a label selector.
var claimLabels = map[string]string{
	"app.kubernetes.io/managed-by": "io-controller",
	"app.kubernetes.io/part-of":    "io-controller",
}

// PersistentVolumeClaimLimitedReconciler reconciles a PersistentVolumeClaimLimited object
type PersistentVolumeClaimLimitedReconciler struct {
	client.Client
	Scheme *runtime.Scheme
}

// +kubebuilder:rbac:groups=addons.fdsa.in,resources=persistentvolumeclaimlimiteds,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=addons.fdsa.in,resources=persistentvolumeclaimlimiteds/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=addons.fdsa.in,resources=persistentvolumeclaimlimiteds/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// For each PersistentVolumeClaimLimited it ensures a PersistentVolumeClaim
// exists that requests the requested storage, annotated with the requested
// throughput, and reports progress through the status conditions.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.1/pkg/reconcile
func (r *PersistentVolumeClaimLimitedReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	pvcl := &addonsv1alpha1.PersistentVolumeClaimLimited{}
	if err := r.Get(ctx, req.NamespacedName, pvcl); err != nil {
		// A deleted resource has nothing left to reconcile. Its claim is
		// removed by the garbage collector through the owner reference.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Validate before creating anything, so an invalid resource never leaves a
	// half-configured claim behind.
	speedBytes, err := pvcl.Spec.SpeedLimit.BytesPerSecond()
	if err != nil {
		return ctrl.Result{}, r.degrade(ctx, pvcl, "InvalidSpeedLimit", err.Error())
	}

	if pvcl.Spec.Storage.IsZero() {
		return ctrl.Result{}, r.degrade(ctx, pvcl, "InvalidStorage", "spec.storage must request more than zero bytes")
	}

	claim, err := r.ensureClaim(ctx, pvcl)
	if err != nil {
		return ctrl.Result{}, r.degrade(ctx, pvcl, "ClaimFailed", err.Error())
	}

	// Reflect the claim's phase back onto the custom resource. The claim is
	// reconciled separately, so the speed is recomputed here only to keep the
	// log line informative.
	log.V(1).Info("Reconciled claim",
		"claim", claim.Name, "phase", claim.Status.Phase, "speedBytesPerSecond", speedBytes)

	return ctrl.Result{}, r.updateConditions(ctx, pvcl, claim)
}

// ensureClaim creates the backing PersistentVolumeClaim if it is missing, and
// otherwise leaves the existing one in place. The claim keeps the name of the
// custom resource so the mapping between the two is obvious from `kubectl get`.
//
// A claim's spec is immutable in practice: a bound claim rejects changes to
// access modes and, unless the storage class allows expansion, to its size.
// Rather than fighting the API server on every reconcile, an existing claim is
// treated as authoritative and only re-annotated when its recorded throughput
// drifts from the requested one.
func (r *PersistentVolumeClaimLimitedReconciler) ensureClaim(
	ctx context.Context,
	pvcl *addonsv1alpha1.PersistentVolumeClaimLimited,
) (*corev1.PersistentVolumeClaim, error) {
	log := logf.FromContext(ctx)

	existing := &corev1.PersistentVolumeClaim{}
	err := r.Get(ctx, client.ObjectKeyFromObject(pvcl), existing)

	switch {
	case apierrors.IsNotFound(err):
		desired := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name:        pvcl.Name,
				Namespace:   pvcl.Namespace,
				Labels:      claimLabels,
				Annotations: map[string]string{speedLimitAnnotation: pvcl.Spec.SpeedLimit.String()},
			},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources: corev1.VolumeResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceStorage: pvcl.Spec.Storage,
					},
				},
			},
		}

		// Garbage collection removes the claim when the custom resource is
		// deleted, so no finalizer is needed here.
		if err := ctrl.SetControllerReference(pvcl, desired, r.Scheme); err != nil {
			return nil, fmt.Errorf("set controller reference on claim: %w", err)
		}

		if err := r.Create(ctx, desired); err != nil {
			return nil, fmt.Errorf("create claim: %w", err)
		}

		log.Info("Created claim",
			"claim", desired.Name, "storage", pvcl.Spec.Storage.String(), "speedLimit", pvcl.Spec.SpeedLimit.String())

		return desired, nil

	case err != nil:
		return nil, fmt.Errorf("get claim: %w", err)

	case existing.Annotations[speedLimitAnnotation] != pvcl.Spec.SpeedLimit.String():
		// The claim already exists and its spec cannot be rewritten, but the
		// annotation is mutable and carries the requested throughput.
		patched := existing.DeepCopy()
		if patched.Annotations == nil {
			patched.Annotations = map[string]string{}
		}

		patched.Annotations[speedLimitAnnotation] = pvcl.Spec.SpeedLimit.String()

		if err := r.Patch(ctx, patched, client.MergeFrom(existing)); err != nil {
			return nil, fmt.Errorf("annotate claim: %w", err)
		}

		log.Info("Updated claim speed limit annotation",
			"claim", patched.Name, "speedLimit", pvcl.Spec.SpeedLimit.String())

		return patched, nil

	default:
		return existing, nil
	}
}

// updateConditions translates the claim's phase into the standard conditions on
// the custom resource.
func (r *PersistentVolumeClaimLimitedReconciler) updateConditions(
	ctx context.Context,
	pvcl *addonsv1alpha1.PersistentVolumeClaimLimited,
	claim *corev1.PersistentVolumeClaim,
) error {
	ready := metav1.Condition{
		Type:    ConditionReady,
		Status:  metav1.ConditionFalse,
		Reason:  "ClaimNotBound",
		Message: "Waiting for the backing PersistentVolumeClaim to be bound",
	}

	progressing := metav1.Condition{
		Type:    ConditionProgressing,
		Status:  metav1.ConditionTrue,
		Reason:  "ClaimPending",
		Message: "The backing PersistentVolumeClaim has not been bound yet",
	}

	degraded := metav1.Condition{
		Type:    ConditionDegraded,
		Status:  metav1.ConditionFalse,
		Reason:  "NoProblem",
		Message: "The requested storage and throughput are valid",
	}

	switch claim.Status.Phase {
	case corev1.ClaimBound:
		ready.Status = metav1.ConditionTrue
		ready.Reason = "ClaimBound"
		ready.Message = "The backing PersistentVolumeClaim is bound"
		progressing.Status = metav1.ConditionFalse
		progressing.Reason = "ReconcileComplete"
		progressing.Message = "The claim is bound and no further work is pending"

	case corev1.ClaimPending:
		// Left at the defaults: pending means progressing and not ready yet.

	case corev1.ClaimLost:
		ready.Status = metav1.ConditionFalse
		ready.Reason = ReasonClaimLost
		ready.Message = "The backing PersistentVolumeClaim lost its bound volume"
		progressing.Status = metav1.ConditionFalse
		progressing.Reason = ReasonClaimLost
		progressing.Message = "No progress is possible until the claim is replaced"
		degraded.Status = metav1.ConditionTrue
		degraded.Reason = ReasonClaimLost
		degraded.Message = "The backing PersistentVolumeClaim lost its bound volume"

	default:
		// A claim with no phase yet has only just been submitted.
		ready.Message = fmt.Sprintf("The backing PersistentVolumeClaim is in phase %q", claim.Status.Phase)
	}

	return r.setConditions(ctx, pvcl, ready, progressing, degraded)
}

// degrade reports an unreconcilable resource through the status conditions and
// records an event, then stops without requeueing. Returning an error here would
// requeue the same invalid resource forever; a user has to edit the spec for
// anything to change, and that edit triggers a fresh reconcile on its own.
func (r *PersistentVolumeClaimLimitedReconciler) degrade(
	ctx context.Context,
	pvcl *addonsv1alpha1.PersistentVolumeClaimLimited,
	reason string,
	message string,
) error {
	logf.FromContext(ctx).Info("Cannot reconcile request", "reason", reason, "message", message)

	if err := r.setConditions(ctx, pvcl,
		metav1.Condition{
			Type:    ConditionReady,
			Status:  metav1.ConditionFalse,
			Reason:  reason,
			Message: message,
		},
		metav1.Condition{
			Type:    ConditionProgressing,
			Status:  metav1.ConditionFalse,
			Reason:  reason,
			Message: message,
		},
		metav1.Condition{
			Type:    ConditionDegraded,
			Status:  metav1.ConditionTrue,
			Reason:  reason,
			Message: message,
		},
	); err != nil {
		return err
	}

	return nil
}

// setConditions writes the given conditions onto the custom resource's status,
// skipping the update when nothing actually changed so an unchanged status does
// not wake the controller up again.
func (r *PersistentVolumeClaimLimitedReconciler) setConditions(
	ctx context.Context,
	pvcl *addonsv1alpha1.PersistentVolumeClaimLimited,
	conditions ...metav1.Condition,
) error {
	// Keep a whole-object copy: MergeFrom diffs two client.Objects, and the
	// status subresource alone is not one.
	before := pvcl.DeepCopy()

	changed := false
	for _, condition := range conditions {
		condition.ObservedGeneration = pvcl.Generation
		if meta.SetStatusCondition(&pvcl.Status.Conditions, condition) {
			changed = true
		}
	}

	if !changed {
		return nil
	}

	// Patch rather than update: a patch only carries the status subresource, so
	// it cannot clobber a concurrent spec change, and a conflicting write from a
	// sibling reconcile no longer aborts the whole loop. The claim is created
	// and owned by this resource, so a status write racing another writer is
	// harmless either way; the next reconcile settles on the same conditions.
	if err := r.Status().Patch(ctx, pvcl, client.MergeFrom(before)); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}

		return fmt.Errorf("patch status conditions: %w", err)
	}

	return nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *PersistentVolumeClaimLimitedReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&addonsv1alpha1.PersistentVolumeClaimLimited{}).
		Owns(&corev1.PersistentVolumeClaim{}).
		Named("persistentvolumeclaimlimited").
		Complete(r)
}
