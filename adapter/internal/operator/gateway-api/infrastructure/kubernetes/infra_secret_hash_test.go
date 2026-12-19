/*
 *  Copyright (c) 2026, WSO2 LLC. (http://www.wso2.org) All Rights Reserved.
 *
 *  Licensed under the Apache License, Version 2.0 (the "License");
 *  you may not use this file except in compliance with the License.
 *  You may obtain a copy of the License at
 *
 *  http://www.apache.org/licenses/LICENSE-2.0
 *
 *  Unless required by applicable law or agreed to in writing, software
 *  distributed under the License is distributed on an "AS IS" BASIS,
 *  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 *  See the License for the specific language governing permissions and
 *  limitations under the License.
 */

package kubernetes

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const testNamespace = "apk-gateway"

func proxyDeploymentWithSecretVolume(secretName string) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "proxy"},
		Spec: appsv1.DeploymentSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Volumes: []corev1.Volume{{
						Name: "adapter-truststore-secret-volume",
						VolumeSource: corev1.VolumeSource{
							Secret: &corev1.SecretVolumeSource{SecretName: secretName},
						},
					}},
				},
			},
		},
	}
}

func testSecret(name string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: name},
		Data:       data,
	}
}

// A certificate renewed in place changes the Secret data without changing the Secret
// object's metadata, so the pod template has to change for the pods to be replaced.
func TestStampMountedSecretHashChangesWhenSecretChanges(t *testing.T) {
	ctx := context.Background()
	secret := testSecret("adapter-truststore", map[string][]byte{"tls.crt": []byte("old-cert")})
	cli := fakeclient.NewClientBuilder().WithObjects(secret).Build()
	infra := NewInfra(cli)

	deployment := proxyDeploymentWithSecretVolume("adapter-truststore")
	require.NoError(t, infra.stampMountedSecretHash(ctx, deployment))
	before, ok := deployment.Spec.Template.Annotations[MountedSecretHashAnnotation]
	require.True(t, ok, "the pod template should carry the mounted secret hash")
	assert.NotEmpty(t, before)

	// Stamping the same content again is stable, so a reconcile that changes nothing does
	// not roll the pods.
	again := proxyDeploymentWithSecretVolume("adapter-truststore")
	require.NoError(t, infra.stampMountedSecretHash(ctx, again))
	assert.Equal(t, before, again.Spec.Template.Annotations[MountedSecretHashAnnotation])

	// Renew the certificate the way cert-manager does: same object, new data.
	renewed := testSecret("adapter-truststore", map[string][]byte{"tls.crt": []byte("new-cert")})
	require.NoError(t, cli.Update(ctx, renewed))

	after := proxyDeploymentWithSecretVolume("adapter-truststore")
	require.NoError(t, infra.stampMountedSecretHash(ctx, after))
	assert.NotEqual(t, before, after.Spec.Template.Annotations[MountedSecretHashAnnotation],
		"a renewed certificate must change the pod template so the pods are replaced")
}

// Key order in the Secret data must not decide the hash, or unrelated reconciles would
// roll the pods.
func TestStampMountedSecretHashIgnoresKeyOrder(t *testing.T) {
	ctx := context.Background()
	first := testSecret("router-keystore", map[string][]byte{"tls.crt": []byte("c"), "tls.key": []byte("k")})
	second := testSecret("router-keystore", map[string][]byte{"tls.key": []byte("k"), "tls.crt": []byte("c")})

	cli := fakeclient.NewClientBuilder().WithObjects(first).Build()
	infra := NewInfra(cli)
	a := proxyDeploymentWithSecretVolume("router-keystore")
	require.NoError(t, infra.stampMountedSecretHash(ctx, a))

	cli2 := fakeclient.NewClientBuilder().WithObjects(second).Build()
	infra2 := NewInfra(cli2)
	b := proxyDeploymentWithSecretVolume("router-keystore")
	require.NoError(t, infra2.stampMountedSecretHash(ctx, b))

	assert.Equal(t, a.Spec.Template.Annotations[MountedSecretHashAnnotation],
		b.Spec.Template.Annotations[MountedSecretHashAnnotation])
}

// The certificates are issued by cert-manager and may not exist when the operator first
// reconciles; a missing Secret must not fail the reconcile or stamp an empty hash.
func TestStampMountedSecretHashSkipsMissingSecret(t *testing.T) {
	ctx := context.Background()
	cli := fakeclient.NewClientBuilder().Build()
	infra := NewInfra(cli)

	deployment := proxyDeploymentWithSecretVolume("not-created-yet")
	require.NoError(t, infra.stampMountedSecretHash(ctx, deployment))
	_, ok := deployment.Spec.Template.Annotations[MountedSecretHashAnnotation]
	assert.False(t, ok)
}

func TestMountedSecretNamesDedupesAndSorts(t *testing.T) {
	volumes := []corev1.Volume{
		{Name: "b", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "beta"}}},
		{Name: "a", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "alpha"}}},
		{Name: "a-again", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "alpha"}}},
		{Name: "projected", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			Sources: []corev1.VolumeProjection{{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "gamma"}}}},
		}}},
		{Name: "empty", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	}

	assert.Equal(t, []string{"alpha", "beta", "gamma"}, mountedSecretNames(volumes))
}

// The Secret watch used to carry a generation predicate. A Secret's generation does not
// change when its data does, so that predicate discarded the renewal this fix is about.
// This test pins the reason the predicate is not on the watch any more.
func TestSecretGenerationDoesNotChangeWithData(t *testing.T) {
	old := testSecret("adapter-truststore", map[string][]byte{"tls.crt": []byte("old-cert")})
	old.Generation = 1
	renewed := testSecret("adapter-truststore", map[string][]byte{"tls.crt": []byte("new-cert")})
	renewed.Generation = 1

	gen := predicate.TypedGenerationChangedPredicate[*corev1.Secret]{}
	assert.False(t, gen.Update(event.TypedUpdateEvent[*corev1.Secret]{ObjectOld: old, ObjectNew: renewed}),
		"a data-only Secret update is dropped by the generation predicate, which is why the watch does not use it")

	// The fake client must be able to store and update a Secret the same way for the other
	// tests in this file.
	cli := fakeclient.NewClientBuilder().WithObjects(old).Build()
	require.NoError(t, cli.Update(context.Background(), renewed))
	got := &corev1.Secret{}
	require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(renewed), got))
	assert.Equal(t, []byte("new-cert"), got.Data["tls.crt"])
}
