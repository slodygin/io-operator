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

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	addonsv1alpha1 "github.com/slodygin/io-operator/api/v1alpha1"
)

var _ = Describe("PersistentVolumeClaimLimited Controller", func() {
	Context("When reconciling a resource", func() {
		const resourceName = "test-resource"

		ctx := context.Background()

		typeNamespacedName := types.NamespacedName{
			Name:      resourceName,
			Namespace: "default",
		}

		newResource := func() *addonsv1alpha1.PersistentVolumeClaimLimited {
			return &addonsv1alpha1.PersistentVolumeClaimLimited{
				ObjectMeta: metav1.ObjectMeta{
					Name:      resourceName,
					Namespace: "default",
				},
				Spec: addonsv1alpha1.PersistentVolumeClaimLimitedSpec{
					Storage:    resource.MustParse("3Gi"),
					SpeedLimit: "1Mis",
				},
			}
		}

		getResource := func() *addonsv1alpha1.PersistentVolumeClaimLimited {
			GinkgoHelper()

			latest := &addonsv1alpha1.PersistentVolumeClaimLimited{}
			ExpectWithOffset(1, k8sClient.Get(ctx, typeNamespacedName, latest)).To(Succeed())

			return latest
		}

		getClaim := func() *corev1.PersistentVolumeClaim {
			GinkgoHelper()

			claim := &corev1.PersistentVolumeClaim{}
			ExpectWithOffset(1, k8sClient.Get(ctx, typeNamespacedName, claim)).To(Succeed())

			return claim
		}

		deleteClaim := func() {
			GinkgoHelper()

			claim := &corev1.PersistentVolumeClaim{}
			if err := k8sClient.Get(ctx, typeNamespacedName, claim); err != nil {
				ExpectWithOffset(1, errors.IsNotFound(err)).To(BeTrue())

				return
			}

			claim.Finalizers = nil
			ExpectWithOffset(1, k8sClient.Update(ctx, claim)).To(Succeed())
			ExpectWithOffset(1, client.IgnoreNotFound(k8sClient.Delete(ctx, claim))).To(Succeed())

			EventuallyWithOffset(1, func() bool {
				err := k8sClient.Get(ctx, typeNamespacedName, &corev1.PersistentVolumeClaim{})

				return errors.IsNotFound(err)
			}).Should(BeTrue())
		}

		// newReconciler is a function rather than a value because k8sClient is only
		// populated in BeforeSuite: building the reconciler during tree construction
		// would dereference a nil client.
		newReconciler := func() *PersistentVolumeClaimLimitedReconciler {
			return &PersistentVolumeClaimLimitedReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
			}
		}

		req := reconcile.Request{NamespacedName: typeNamespacedName}

		// reconcileOnce shadows nothing on purpose: the reconcile package is
		// imported, so the helper carries a distinct name to avoid shadowing it.
		reconcileOnce := func() {
			GinkgoHelper()

			_, err := newReconciler().Reconcile(ctx, req)
			ExpectWithOffset(1, err).NotTo(HaveOccurred())
		}

		BeforeEach(func() {
			By("creating the custom resource for the Kind PersistentVolumeClaimLimited")
			Expect(k8sClient.Create(ctx, newResource())).To(Succeed())
		})

		AfterEach(func() {
			By("cleanup of the specific resource instance PersistentVolumeClaimLimited")
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, newResource()))).To(Succeed())

			// envtest runs neither the garbage collector nor the PV controller, so
			// a deleted claim keeps the pvc-protection finalizer and lingers in
			// Terminating forever. Strip the finalizer so the claim is really
			// gone: a lingering one would be picked up by the next spec and its
			// owner UID would point at the previous incarnation of the resource.
			deleteClaim()
		})

		It("should create a claim that requests the requested storage", func() {
			By("reconciling the created resource")
			reconcileOnce()

			claim := getClaim()

			Expect(claim.Spec.AccessModes).To(ContainElement(corev1.ReadWriteOnce))
			Expect(claim.Spec.Resources.Requests).To(HaveKey(corev1.ResourceStorage))
			Expect(claim.Spec.Resources.Requests.Storage().String()).To(Equal("3Gi"))
		})

		It("should annotate the claim with the requested speed limit", func() {
			reconcileOnce()

			claim := getClaim()

			Expect(claim.Annotations).To(HaveKeyWithValue(speedLimitAnnotation, "1Mis"))
			Expect(claim.Labels).To(HaveKeyWithValue("app.kubernetes.io/managed-by", "io-controller"))
		})

		It("should own the claim so deleting the resource garbage collects it", func() {
			reconcileOnce()

			claim := getClaim()

			Expect(metav1.IsControlledBy(claim, getResource())).To(BeTrue())
		})

		It("should be idempotent across repeated reconciles", func() {
			reconcileOnce()
			first := getClaim()

			reconcileOnce()
			second := getClaim()

			Expect(second.UID).To(Equal(first.UID))
		})

		It("should re-annotate the claim when the speed limit changes", func() {
			reconcileOnce()

			By("raising the requested speed limit")
			updated := getResource()
			updated.Spec.SpeedLimit = "8Mis"
			Expect(k8sClient.Update(ctx, updated)).To(Succeed())

			reconcileOnce()

			Expect(getClaim().Annotations).To(HaveKeyWithValue(speedLimitAnnotation, "8Mis"))
		})

		It("should report Progressing while the claim is not bound yet", func() {
			reconcileOnce()

			progressing := meta.FindStatusCondition(getResource().Status.Conditions, ConditionProgressing)
			Expect(progressing).NotTo(BeNil())
			Expect(progressing.Status).To(Equal(metav1.ConditionTrue))

			degraded := meta.FindStatusCondition(getResource().Status.Conditions, ConditionDegraded)
			Expect(degraded).NotTo(BeNil())
			Expect(degraded.Status).To(Equal(metav1.ConditionFalse))
		})

		It("should report Ready once the claim is bound", func() {
			reconcileOnce()

			By("marking the claim bound the way the control plane would")
			claim := getClaim()
			claim.Status.Phase = corev1.ClaimBound
			Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())

			reconcileOnce()

			ready := meta.FindStatusCondition(getResource().Status.Conditions, ConditionReady)
			Expect(ready).NotTo(BeNil())
			Expect(ready.Status).To(Equal(metav1.ConditionTrue))
			Expect(ready.ObservedGeneration).To(Equal(getResource().Generation))
		})

		It("should report Degraded when the claim is lost", func() {
			reconcileOnce()

			By("losing the bound volume")
			claim := getClaim()
			claim.Status.Phase = corev1.ClaimLost
			Expect(k8sClient.Status().Update(ctx, claim)).To(Succeed())

			reconcileOnce()

			degraded := meta.FindStatusCondition(getResource().Status.Conditions, ConditionDegraded)
			Expect(degraded).NotTo(BeNil())
			Expect(degraded.Status).To(Equal(metav1.ConditionTrue))
			Expect(degraded.Reason).To(Equal(ReasonClaimLost))
		})
	})

	Context("When the request cannot be satisfied", func() {
		ctx := context.Background()

		newReconciler := func() *PersistentVolumeClaimLimitedReconciler {
			return &PersistentVolumeClaimLimitedReconciler{
				Client: k8sClient,
				Scheme: k8sClient.Scheme(),
			}
		}

		typeNamespacedName := types.NamespacedName{Name: "invalid-resource", Namespace: "default"}

		// The reconciler re-reads the resource before writing status, so
		// assertions have to fetch it back rather than inspect the object that
		// was passed to Create.
		getResource := func() *addonsv1alpha1.PersistentVolumeClaimLimited {
			GinkgoHelper()

			latest := &addonsv1alpha1.PersistentVolumeClaimLimited{}
			ExpectWithOffset(1, k8sClient.Get(ctx, typeNamespacedName, latest)).To(Succeed())

			return latest
		}

		AfterEach(func() {
			// Invalid requests never produce a claim, but clean one up anyway in
			// case a future change creates one before validating.
			claim := &corev1.PersistentVolumeClaim{}
			if err := k8sClient.Get(ctx, typeNamespacedName, claim); err == nil {
				claim.Finalizers = nil
				Expect(k8sClient.Update(ctx, claim)).To(Succeed())
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, claim))).To(Succeed())
			}

			leftover := &addonsv1alpha1.PersistentVolumeClaimLimited{}
			if err := k8sClient.Get(ctx, typeNamespacedName, leftover); err == nil {
				Expect(k8sClient.Delete(ctx, leftover)).To(Succeed())
			}
		})

		It("should refuse to create a claim for a zero storage request", func() {
			By("creating a resource that asks for no storage")
			zeroStorage := &addonsv1alpha1.PersistentVolumeClaimLimited{
				ObjectMeta: metav1.ObjectMeta{Name: typeNamespacedName.Name, Namespace: typeNamespacedName.Namespace},
				Spec: addonsv1alpha1.PersistentVolumeClaimLimitedSpec{
					Storage:    resource.MustParse("0"),
					SpeedLimit: "1Mis",
				},
			}
			Expect(k8sClient.Create(ctx, zeroStorage)).To(Succeed())

			_, err := newReconciler().Reconcile(ctx, reconcile.Request{NamespacedName: typeNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			degraded := meta.FindStatusCondition(getResource().Status.Conditions, ConditionDegraded)
			Expect(degraded).NotTo(BeNil())
			Expect(degraded.Status).To(Equal(metav1.ConditionTrue))
			Expect(degraded.Reason).To(Equal("InvalidStorage"))

			By("leaving no claim behind")
			claim := &corev1.PersistentVolumeClaim{}
			err = k8sClient.Get(ctx, typeNamespacedName, claim)
			Expect(errors.IsNotFound(err)).To(BeTrue())
		})

		It("should reject a malformed speed limit at admission", func() {
			// The CRD pattern is the real guard here: a resource carrying a
			// decimal speed limit never reaches the reconciler. The reconciler
			// repeats the check only as defense in depth for objects that were
			// built in Go rather than admitted by the API server.
			malformed := &addonsv1alpha1.PersistentVolumeClaimLimited{
				ObjectMeta: metav1.ObjectMeta{Name: typeNamespacedName.Name, Namespace: typeNamespacedName.Namespace},
				Spec: addonsv1alpha1.PersistentVolumeClaimLimitedSpec{
					Storage:    resource.MustParse("3Gi"),
					SpeedLimit: "1MBs",
				},
			}

			err := k8sClient.Create(ctx, malformed)
			Expect(err).To(HaveOccurred())
			Expect(errors.IsInvalid(err)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring(addonsv1alpha1.SpeedLimitPattern))

			By("leaving no claim behind")
			claim := &corev1.PersistentVolumeClaim{}
			Expect(errors.IsNotFound(k8sClient.Get(ctx, typeNamespacedName, claim))).To(BeTrue())
		})
	})
})
