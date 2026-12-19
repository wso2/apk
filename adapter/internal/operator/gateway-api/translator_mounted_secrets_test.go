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
	"github.com/telepresenceio/watchable"
	"github.com/wso2/apk/adapter/internal/operator/gateway-api/ir"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwapiv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func mountedSecretGatewayContext() *GatewayContext {
	return &GatewayContext{
		Gateway: &gwapiv1.Gateway{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "gateway"},
		},
	}
}

func onlyInfra(t *testing.T, infraIR map[string]*ir.Infra) *ir.Infra {
	t.Helper()

	require.Len(t, infraIR, 1)
	for _, infra := range infraIR {
		return infra
	}

	return nil
}

// TestInitIRsCarriesMountedSecretHash covers the reason the hash is in the IR at all. The
// infrastructure runner is reached only when the IR value changes: the subscription between
// the two runners drops a value equal to the one it already holds. So a renewed certificate
// has to make this value different, or the pods are never rolled.
func TestInitIRsCarriesMountedSecretHash(t *testing.T) {
	namespace := mountedSecretFixture(t)
	translator := &Translator{GatewayClassName: "apk-gateway"}
	gateways := []*GatewayContext{mountedSecretGatewayContext()}

	translate := func(certData string) map[string]*ir.Infra {
		resources := NewResources()
		resources.Secrets = append(resources.Secrets,
			mountedSecret(namespace, "adapter-truststore", map[string][]byte{"wso2carbon.pem": []byte(certData)}))
		_, infraIR := translator.InitIRs(gateways, resources)
		return infraIR
	}

	before := translate("cert-one")
	after := translate("cert-two")

	beforeInfra := onlyInfra(t, before)
	afterInfra := onlyInfra(t, after)

	beforeAnnotations := beforeInfra.Proxy.GetProxyMetadata().Annotations
	require.Contains(t, beforeAnnotations, MountedSecretHashAnnotation)
	require.NotEmpty(t, beforeAnnotations[MountedSecretHashAnnotation])

	// This is the exact comparison the subscription uses to decide whether to deliver an
	// update, so an equal value here means the infrastructure runner is never called.
	require.False(t, watchable.DeepEqual(*beforeInfra, *afterInfra),
		"a renewed certificate must change the IR value, or the infrastructure runner never sees it")
	require.NotEqual(t, beforeAnnotations[MountedSecretHashAnnotation],
		afterInfra.Proxy.GetProxyMetadata().Annotations[MountedSecretHashAnnotation])
}

// TestInitIRsMountedSecretHashKeepsGatewayAnnotations covers the annotations a Gateway already
// sets on its infrastructure: the hash is added alongside them, not in place of them.
func TestInitIRsMountedSecretHashKeepsGatewayAnnotations(t *testing.T) {
	namespace := mountedSecretFixture(t)
	translator := &Translator{GatewayClassName: "apk-gateway"}

	gatewayContext := mountedSecretGatewayContext()
	gatewayContext.Gateway.Spec.Infrastructure = &gwapiv1.GatewayInfrastructure{
		Annotations: map[gwapiv1.AnnotationKey]gwapiv1.AnnotationValue{"example.com/owner": "platform"},
	}

	resources := NewResources()
	resources.Secrets = append(resources.Secrets,
		mountedSecret(namespace, "router-keystore", map[string][]byte{"keystore.jks": []byte("router")}))

	_, infraIR := translator.InitIRs([]*GatewayContext{gatewayContext}, resources)

	annotations := onlyInfra(t, infraIR).Proxy.GetProxyMetadata().Annotations
	require.Equal(t, "platform", annotations["example.com/owner"])
	require.NotEmpty(t, annotations[MountedSecretHashAnnotation])
}

// TestInitIRsNoMountedSecrets covers a deployment that mounts no configured Secret: no
// annotation is added, and a Gateway's own annotations are left as they are.
func TestInitIRsNoMountedSecrets(t *testing.T) {
	conf := mountedSecretFixture(t)
	_ = conf
	translator := &Translator{GatewayClassName: "apk-gateway"}

	resources := NewResources()
	resources.Secrets = append(resources.Secrets, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "listener-cert"},
	})

	_, infraIR := translator.InitIRs([]*GatewayContext{mountedSecretGatewayContext()}, resources)

	annotations := onlyInfra(t, infraIR).Proxy.GetProxyMetadata().Annotations
	require.NotContains(t, annotations, MountedSecretHashAnnotation)
}
