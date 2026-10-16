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

package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	addonsv1alpha1 "github.com/slodygin/io-operator/api/v1alpha1"
)

const (
	// resyncInterval re-checks a pod periodically.
	//
	// The pod UID is stable for the pod's lifetime, but the cgroup directory is
	// not: a container restart, or a pod sandbox recreation, produces a new one.
	// Without a resync the limit would be lost on the first restart and never
	// reapplied, silently returning the pod to unlimited throughput.
	resyncInterval = 30 * time.Second

	// cgroupNotReadyDelay is how long to wait before looking again for a cgroup
	// that has not appeared yet. Pods are reconciled as soon as they are
	// scheduled, which is before the runtime has created their cgroups.
	cgroupNotReadyDelay = 5 * time.Second
)

// PodThrottleReconciler applies a PersistentVolumeClaimLimited throughput limit
// to the pods that mount the claim it generated.
//
// It runs as a DaemonSet with one instance per node rather than inside the
// controller manager, because the write has to land in the node's own cgroup
// hierarchy at /sys/fs/cgroup. A controller pod cannot reach another node's
// cgroupfs, so the manager is not the right place for this work.
type PodThrottleReconciler struct {
	client.Client
	Scheme *runtime.Scheme

	// NodeName is this agent's node, from the downward API. Pods scheduled
	// elsewhere are ignored.
	NodeName string

	// Recorder publishes events so a throttle being applied or lifted shows up
	// in `kubectl describe`.
	Recorder record.EventRecorder

	Cgroups *CgroupResolver
	Devices *DeviceResolver
}

// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch
// +kubebuilder:rbac:groups=addons.fdsa.in,resources=persistentvolumeclaimlimiteds,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// Reconcile brings the throttle on one pod in line with the limits requested by
// the claims it mounts.
func (r *PodThrottleReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	pod := &corev1.Pod{}
	if err := r.Get(ctx, req.NamespacedName, pod); err != nil {
		// A deleted pod takes its cgroup with it, so there is nothing to undo
		// and nothing to report.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// Another node's agent owns that pod.
	if pod.Spec.NodeName != r.NodeName {
		return ctrl.Result{}, nil
	}

	if pod.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}

	limit, claims, err := r.effectiveLimit(ctx, pod)
	if err != nil {
		return ctrl.Result{}, err
	}

	cgroupPath, err := r.Cgroups.PodCgroup(string(pod.UID))
	if err != nil {
		if errors.Is(err, ErrNoCgroupFound) {
			// The pod is scheduled but the runtime has not created its cgroup
			// yet. Wait instead of failing, so a burst of reconciles for
			// freshly created pods does not turn into retry noise.
			logger.V(1).Info("Waiting for the pod cgroup to appear", "pod", req.Name)

			return ctrl.Result{RequeueAfter: cgroupNotReadyDelay}, nil
		}

		return ctrl.Result{}, err
	}

	devices, err := r.Devices.DeviceNames()
	if err != nil {
		return ctrl.Result{}, err
	}

	throttle := NewThrottle(cgroupPath)

	// No claim-backed volume, or a claim that no longer asks for a limit:
	// make sure this pod is not left throttled by an earlier reconcile.
	if limit == 0 {
		released, err := throttle.Release(devices)
		if err != nil {
			return ctrl.Result{}, err
		}

		if released {
			logger.Info("Released write bandwidth limit", "pod", pod.Name, "reason", noLimitReason(claims))
			r.eventf(pod, corev1.EventTypeNormal, "ThrottleReleased",
				"Removed the write bandwidth limit; %s", noLimitReason(claims))
		}

		return ctrl.Result{RequeueAfter: resyncInterval}, nil
	}

	applied, err := throttle.Apply(devices, limit)
	if err != nil {
		return ctrl.Result{}, err
	}

	if applied {
		logger.Info("Applied write bandwidth limit",
			"pod", pod.Name, "bytesPerSecond", limit, "devices", devices)
		r.eventf(pod, corev1.EventTypeNormal, "ThrottleApplied",
			"Limited write bandwidth to %d bytes per second on %d device(s) for claim(s) %v",
			limit, len(devices), claims)
	}

	return ctrl.Result{RequeueAfter: resyncInterval}, nil
}

// effectiveLimit returns the write bandwidth, in bytes per second, that the
// pod's claims collectively ask for, along with the names of those claims.
//
// When several claims back a single pod the strictest limit wins. A pod must
// never exceed any one of the limits it is held to, and picking the smallest
// makes the result independent of the order the volumes happen to be listed in.
func (r *PodThrottleReconciler) effectiveLimit(ctx context.Context, pod *corev1.Pod) (int64, []string, error) {
	logger := log.FromContext(ctx)

	var limit int64

	var claims []string

	for _, volume := range pod.Spec.Volumes {
		if volume.PersistentVolumeClaim == nil {
			continue
		}

		claimName := volume.PersistentVolumeClaim.ClaimName

		owner, err := r.pvclForClaim(ctx, pod.Namespace, claimName)
		if err != nil {
			if apierrors.IsNotFound(err) {
				// An emptyDir, projected or otherwise unrelated volume, or a
				// claim this operator does not manage.
				continue
			}

			return 0, nil, fmt.Errorf("resolve claim %s: %w", claimName, err)
		}

		speedLimit, err := owner.Spec.SpeedLimit.BytesPerSecond()
		if err != nil {
			// A malformed limit is rejected at admission, so this only happens
			// for a value written before the schema tightened. Refuse to guess a
			// limit, but do not fail the pod's reconcile over it.
			logger.Info("Ignoring malformed speed limit",
				"claim", claimName, "speedLimit", owner.Spec.SpeedLimit.String(), "error", err.Error())

			continue
		}

		claims = append(claims, claimName)

		if limit == 0 || speedLimit < limit {
			limit = speedLimit
		}
	}

	return limit, claims, nil
}

// pvclForClaim returns the PersistentVolumeClaimLimited that owns the named
// claim, or a NotFound error when the claim is not one of ours.
func (r *PodThrottleReconciler) pvclForClaim(ctx context.Context, namespace string, claimName string) (*addonsv1alpha1.PersistentVolumeClaimLimited, error) {
	claim := &corev1.PersistentVolumeClaim{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: claimName}, claim); err != nil {
		return nil, err
	}

	for _, reference := range claim.OwnerReferences {
		if reference.Kind != "PersistentVolumeClaimLimited" {
			continue
		}

		owner := &addonsv1alpha1.PersistentVolumeClaimLimited{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: reference.Name}, owner); err != nil {
			return nil, err
		}

		return owner, nil
	}

	return nil, apierrors.NewNotFound(
		corev1.Resource("persistentvolumeclaim"), claimName)
}

// eventf records an event against the pod, tolerating a missing recorder so the
// reconciler can be used in tests without one.
func (r *PodThrottleReconciler) eventf(pod *corev1.Pod, eventType string, reason string, messageFmt string, args ...any) {
	if r.Recorder == nil {
		return
	}

	r.Recorder.Eventf(pod, eventType, reason, messageFmt, args...)
}

func noLimitReason(claims []string) string {
	if len(claims) == 0 {
		return "the pod mounts no claim created by a PersistentVolumeClaimLimited"
	}

	return "the claims it mounts request no limit"
}

// SetupWithManager registers the agent with the manager.
//
// The agent runs with a single worker because its work is node-local and each
// write targets the same cgroup hierarchy: extra workers would only contend on
// the same io.max files.
func (r *PodThrottleReconciler) SetupWithManager(mgr manager.Manager) error {
	if err := r.Cgroups.VerifyIOController(); err != nil {
		return fmt.Errorf("cannot start the throttle agent: %w", err)
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Pod{}).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).
		Named("pod-throttle").
		Complete(r)
}

var _ client.Object = (*corev1.Pod)(nil)
