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
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	addonsv1alpha1 "github.com/slodygin/io-operator/api/v1alpha1"
)

const testNamespace = "default"

// pvcl builds a PersistentVolumeClaimLimited owned by nothing, for use as an
// owner reference target.
func pvcl(name string, speedLimit addonsv1alpha1.SpeedLimit) *addonsv1alpha1.PersistentVolumeClaimLimited {
	return &addonsv1alpha1.PersistentVolumeClaimLimited{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec: addonsv1alpha1.PersistentVolumeClaimLimitedSpec{
			Storage:    resource.MustParse("3Gi"),
			SpeedLimit: speedLimit,
		},
	}
}

// claim builds a PVC owned by the named PersistentVolumeClaimLimited, mirroring
// what the manager creates.
func claim(name string, ownerName string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: testNamespace,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "addons.fdsa.in/v1alpha1",
				Kind:       "PersistentVolumeClaimLimited",
				Name:       ownerName,
			}},
		},
	}
}

// podWithClaims builds a pod mounting the named claims, plus an emptyDir volume
// that must always be ignored.
func podWithClaims(name string, claimNames ...string) *corev1.Pod {
	volumes := make([]corev1.Volume, 0, len(claimNames)+1)
	volumes = append(volumes, corev1.Volume{
		Name:         "scratch",
		VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}},
	})

	for i, claimName := range claimNames {
		volumes = append(volumes, corev1.Volume{
			Name: "claim-" + string(rune('a'+i)),
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claimName},
			},
		})
	}

	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		Spec:       corev1.PodSpec{Volumes: volumes},
	}
}

func newFakeAgentClient(objects ...runtime.Object) *fake.ClientBuilder {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		panic(err)
	}

	if err := addonsv1alpha1.AddToScheme(scheme); err != nil {
		panic(err)
	}

	return fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objects...)
}

func TestEffectiveLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		objects   []runtime.Object
		claims    []string
		wantLimit int64
		wantNames int
	}{
		{
			name:      "single claim",
			objects:   []runtime.Object{pvcl("pvcl-a", "1Mis"), claim("claim-a", "pvcl-a")},
			claims:    []string{"claim-a"},
			wantLimit: 1 << 20,
			wantNames: 1,
		},
		{
			name: "several claims, strictest wins",
			objects: []runtime.Object{
				pvcl("pvcl-a", "10Mis"), claim("claim-a", "pvcl-a"),
				pvcl("pvcl-b", "2Mis"), claim("claim-b", "pvcl-b"),
			},
			claims:    []string{"claim-a", "claim-b"},
			wantLimit: 2 << 20,
			wantNames: 2,
		},
		{
			name: "limit does not depend on volume order",
			objects: []runtime.Object{
				pvcl("pvcl-a", "10Mis"), claim("claim-a", "pvcl-a"),
				pvcl("pvcl-b", "2Mis"), claim("claim-b", "pvcl-b"),
			},
			claims:    []string{"claim-b", "claim-a"},
			wantLimit: 2 << 20,
			wantNames: 2,
		},
		{
			name:      "claim not managed by this operator is ignored",
			objects:   []runtime.Object{claim("foreign", "someone-else")},
			claims:    []string{"foreign"},
			wantLimit: 0,
			wantNames: 0,
		},
		{
			name:      "pod with no claim volumes at all",
			objects:   nil,
			claims:    nil,
			wantLimit: 0,
			wantNames: 0,
		},
		{
			name:      "missing claim is skipped rather than failing",
			objects:   nil,
			claims:    []string{"does-not-exist"},
			wantLimit: 0,
			wantNames: 0,
		},
		{
			name: "malformed speed limit is skipped rather than failing the pod",
			// A value the current schema rejects, standing in for one written
			// before the pattern was tightened.
			objects:   []runtime.Object{pvcl("pvcl-a", "1MBs"), claim("claim-a", "pvcl-a")},
			claims:    []string{"claim-a"},
			wantLimit: 0,
			wantNames: 0,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			reconciler := &PodThrottleReconciler{
				Client: newFakeAgentClient(test.objects...).Build(),
			}

			got, names, err := reconciler.effectiveLimit(context.Background(), podWithClaims("consumer", test.claims...))
			if err != nil {
				t.Fatalf("effectiveLimit() error = %v, want nil", err)
			}

			if got != test.wantLimit {
				t.Errorf("effectiveLimit() = %d, want %d", got, test.wantLimit)
			}

			if len(names) != test.wantNames {
				t.Errorf("effectiveLimit() claims = %v, want %d of them", names, test.wantNames)
			}
		})
	}
}
