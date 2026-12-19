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
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/telepresenceio/watchable"
	"github.com/wso2/apk/adapter/config"
	gatewayapi "github.com/wso2/apk/adapter/internal/operator/gateway-api"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const mountedSecretTestNamespace = "apk-gateway"

// proxyMountedSecretFixture points the deployment configuration at two mounted Secrets.
func proxyMountedSecretFixture(t *testing.T) {
	t.Helper()

	conf := config.ReadConfigs()
	original := conf.Deployment.Gateway.Volumes
	t.Cleanup(func() {
		conf.Deployment.Gateway.Volumes = original
	})

	conf.Deployment.Gateway.Volumes.RouterKeystoreSecretVolume = "router-keystore"
	conf.Deployment.Gateway.Volumes.AdapterTruststoreSecretVolume = "adapter-truststore"
}

func proxyMountedSecret(name string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: mountedSecretTestNamespace, Name: name},
		Data:       data,
	}
}

// TestCollectProxyMountedSecrets covers the resource tree the runners are notified about. The
// tree is republished only when it changes, so a renewed certificate has to appear in it; the
// Secrets that carry the gateway runtime's own TLS material are referenced by no Gateway and
// are collected by nothing else.
func TestCollectProxyMountedSecrets(t *testing.T) {
	proxyMountedSecretFixture(t)

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))

	cli := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(
		proxyMountedSecret("router-keystore", map[string][]byte{"keystore.jks": []byte("router-one")}),
		proxyMountedSecret("adapter-truststore", map[string][]byte{"wso2carbon.pem": []byte("adapter-one")}),
	).Build()

	r := &gatewayReconcilerNew{client: cli, namespace: mountedSecretTestNamespace}

	collect := func() *gatewayapi.Resources {
		resources := gatewayapi.NewResources()
		require.NoError(t, r.collectProxyMountedSecrets(context.Background(), resources))
		return resources
	}

	before := collect()
	require.Len(t, before.Secrets, 2, "both mounted Secrets must be in the resource tree")

	// Renew one certificate in place, the way cert-manager does: same Secret, new data.
	renewed := proxyMountedSecret("adapter-truststore", map[string][]byte{"wso2carbon.pem": []byte("adapter-two")})
	renewed.ResourceVersion = before.Secrets[0].ResourceVersion
	require.NoError(t, cli.Update(context.Background(), renewed))

	after := collect()
	require.False(t, watchable.DeepEqual(*before, *after),
		"a renewed certificate must change the resource tree, or the runners are never notified")
	require.False(t, reflect.DeepEqual(before.Secrets, after.Secrets))
}

// TestCollectProxyMountedSecretsSkipsAbsent covers a reconcile that runs before cert-manager has
// created the certificates, and a mounted name that is not configured at all.
func TestCollectProxyMountedSecretsSkipsAbsent(t *testing.T) {
	proxyMountedSecretFixture(t)

	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))

	cli := fakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(
		proxyMountedSecret("router-keystore", map[string][]byte{"keystore.jks": []byte("router-one")}),
		proxyMountedSecret("unrelated-secret", map[string][]byte{"k": []byte("v")}),
	).Build()

	r := &gatewayReconcilerNew{client: cli, namespace: mountedSecretTestNamespace}

	resources := gatewayapi.NewResources()
	require.NoError(t, r.collectProxyMountedSecrets(context.Background(), resources))

	require.Len(t, resources.Secrets, 1)
	require.Equal(t, "router-keystore", resources.Secrets[0].Name,
		"only the configured mounted Secrets belong in the tree")
}
