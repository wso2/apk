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

package gatewayapi

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/wso2/apk/adapter/config"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// mountedSecretFixture sets the deployment configuration to name two mounted Secrets and
// returns the namespace the operator runs in.
func mountedSecretFixture(t *testing.T) string {
	t.Helper()

	const namespace = "apk-gateway"
	conf := config.ReadConfigs()
	originalVolumes := conf.Deployment.Gateway.Volumes
	originalNamespace := conf.Deployment.Gateway.Namespace
	t.Cleanup(func() {
		conf.Deployment.Gateway.Volumes = originalVolumes
		conf.Deployment.Gateway.Namespace = originalNamespace
	})

	conf.Deployment.Gateway.Volumes.RouterKeystoreSecretVolume = "router-keystore"
	conf.Deployment.Gateway.Volumes.AdapterTruststoreSecretVolume = "adapter-truststore"
	conf.Deployment.Gateway.Namespace = namespace

	return namespace
}

func mountedSecret(namespace, name string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Data:       data,
	}
}

// TestProxyMountedSecretHashChangesWithContent is the property the rollout depends on: a
// renewed certificate changes the hash, and reading the same content again does not.
func TestProxyMountedSecretHashChangesWithContent(t *testing.T) {
	namespace := mountedSecretFixture(t)

	before, ok := ProxyMountedSecretHash([]*corev1.Secret{
		mountedSecret(namespace, "adapter-truststore", map[string][]byte{"wso2carbon.pem": []byte("cert-one")}),
	})
	require.True(t, ok, "a present mounted Secret must be stamped")

	renewed, ok := ProxyMountedSecretHash([]*corev1.Secret{
		mountedSecret(namespace, "adapter-truststore", map[string][]byte{"wso2carbon.pem": []byte("cert-two")}),
	})
	require.True(t, ok)
	require.NotEqual(t, before, renewed, "a renewed certificate must change the hash")

	reread, ok := ProxyMountedSecretHash([]*corev1.Secret{
		mountedSecret(namespace, "adapter-truststore", map[string][]byte{"wso2carbon.pem": []byte("cert-one")}),
	})
	require.True(t, ok)
	require.Equal(t, before, reread, "the same content must produce the same hash, so an unchanged Secret does not roll the pods")
}

// TestProxyMountedSecretHashIgnoresOtherSecrets covers Secrets the pod does not mount: a
// Gateway's listener certificate must not roll the gateway runtime.
func TestProxyMountedSecretHashIgnoresOtherSecrets(t *testing.T) {
	namespace := mountedSecretFixture(t)

	mounted := mountedSecret(namespace, "router-keystore", map[string][]byte{"keystore.jks": []byte("one")})
	before, ok := ProxyMountedSecretHash([]*corev1.Secret{
		mounted,
		mountedSecret(namespace, "listener-cert", map[string][]byte{"tls.crt": []byte("one")}),
	})
	require.True(t, ok)

	after, ok := ProxyMountedSecretHash([]*corev1.Secret{
		mounted,
		mountedSecret(namespace, "listener-cert", map[string][]byte{"tls.crt": []byte("two")}),
	})
	require.True(t, ok)
	require.Equal(t, before, after, "a Secret the pod does not mount must not change the hash")
}

// TestProxyMountedSecretHashOrderAndKeys covers the shape of the input rather than its content:
// the same Secrets and keys in a different order are the same hash, and every mounted Secret
// contributes to it.
func TestProxyMountedSecretHashOrderAndKeys(t *testing.T) {
	namespace := mountedSecretFixture(t)

	router := mountedSecret(namespace, "router-keystore", map[string][]byte{"keystore.jks": []byte("router")})
	truststore := mountedSecret(namespace, "adapter-truststore", map[string][]byte{"wso2carbon.pem": []byte("adapter")})

	forwards, ok := ProxyMountedSecretHash([]*corev1.Secret{router, truststore})
	require.True(t, ok)
	backwards, ok := ProxyMountedSecretHash([]*corev1.Secret{truststore, router})
	require.True(t, ok)
	require.Equal(t, forwards, backwards, "the hash must not depend on the order the Secrets are listed in")

	routerOnly, ok := ProxyMountedSecretHash([]*corev1.Secret{router})
	require.True(t, ok)
	require.NotEqual(t, forwards, routerOnly, "every mounted Secret must contribute to the hash")
}

// TestProxyMountedSecretHashIgnoresSameNameInOtherNamespace covers a Secret of the same name in
// another namespace: a Gateway can reference it, so it can reach the tree before the mounted one,
// and it must not stand in for the Secret the pod actually mounts.
func TestProxyMountedSecretHashIgnoresSameNameInOtherNamespace(t *testing.T) {
	namespace := mountedSecretFixture(t)

	mounted := mountedSecret(namespace, "adapter-truststore", map[string][]byte{"wso2carbon.pem": []byte("mounted-one")})
	foreign := mountedSecret("tenant-namespace", "adapter-truststore", map[string][]byte{"wso2carbon.pem": []byte("tenant")})

	// The foreign Secret is listed first, the way a listener reference can put it in the tree.
	before, ok := ProxyMountedSecretHash([]*corev1.Secret{foreign, mounted})
	require.True(t, ok)

	renewedMounted := mountedSecret(namespace, "adapter-truststore", map[string][]byte{"wso2carbon.pem": []byte("mounted-two")})
	after, ok := ProxyMountedSecretHash([]*corev1.Secret{foreign, renewedMounted})
	require.True(t, ok)
	require.NotEqual(t, before, after,
		"renewing the mounted Secret must change the hash even when a same-named Secret exists in another namespace")

	// And the foreign Secret's own content must not affect the hash at all.
	otherForeign := mountedSecret("tenant-namespace", "adapter-truststore", map[string][]byte{"wso2carbon.pem": []byte("tenant-two")})
	foreignChanged, ok := ProxyMountedSecretHash([]*corev1.Secret{otherForeign, mounted})
	require.True(t, ok)
	require.Equal(t, before, foreignChanged)
}

// TestProxyMountedSecretHashAbsent covers a reconcile that runs before cert-manager has created
// the certificates: no hash is stamped, and the later creation is what stamps one.
func TestProxyMountedSecretHashAbsent(t *testing.T) {
	namespace := mountedSecretFixture(t)

	hash, ok := ProxyMountedSecretHash([]*corev1.Secret{
		mountedSecret(namespace, "listener-cert", map[string][]byte{"tls.crt": []byte("one")}),
	})
	require.False(t, ok, "no mounted Secret present must stamp no hash")
	require.Empty(t, hash)

	hash, ok = ProxyMountedSecretHash(nil)
	require.False(t, ok)
	require.Empty(t, hash)
}
