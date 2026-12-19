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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/wso2/apk/adapter/config"
	corev1 "k8s.io/api/core/v1"
)

// MountedSecretHashAnnotation records, on the gateway runtime pod template, a hash of the
// content of every Secret the pod mounts for its own TLS material. A certificate renewed in
// place changes this hash, which changes the pod template, which is the only way the renewed
// file reaches a running container: a subPath-mounted Secret is never updated in place.
const MountedSecretHashAnnotation = "gateway.apk.wso2.com/mounted-secret-hash"

// ProxyMountedSecretNames returns the names of the Secrets the gateway runtime pod mounts for
// its own TLS material. They are named by the operator configuration rather than referenced by
// a Gateway, so no Gateway resource tree collects them on its own.
func ProxyMountedSecretNames() []string {
	vols := config.ReadConfigs().Deployment.Gateway.Volumes
	names := []string{
		vols.RouterKeystoreSecretVolume,
		vols.AdapterTruststoreSecretVolume,
		vols.EnforcerKeystoreSecretVolume,
		vols.RatelimiterTruststoreSecretVolume,
		vols.EnforcerJwtSecretVolume,
		vols.EnforcerTrustedCerts,
		vols.EnforcerApikeyCert,
		vols.IDPCertificateSecretVolume,
	}

	mounted := make([]string, 0, len(names))
	for _, name := range names {
		if name != "" {
			mounted = append(mounted, name)
		}
	}
	sort.Strings(mounted)

	return mounted
}

// ProxyMountedSecretHash returns a hash of the content of the Secrets among the given ones that
// the gateway runtime pod mounts. The hash depends on the content only, not on the order the
// Secrets or their keys are listed in, so it changes when a certificate is renewed and not when
// the same content is read again.
//
// ok is false when none of the mounted Secrets is present yet. The certificates are issued by
// cert-manager after the operator starts, and a reconcile that runs before they exist stamps no
// hash; a later reconcile stamps it once they do.
func ProxyMountedSecretHash(secrets []*corev1.Secret) (string, bool) {
	// The pod mounts these from the namespace the gateway runtime is deployed into. A Secret of
	// the same name in another namespace belongs to something else, and letting it stand in for
	// the mounted one would leave the hash unchanged when the mounted one is renewed.
	namespace := config.ReadConfigs().Deployment.Gateway.Namespace

	byName := make(map[string]*corev1.Secret, len(secrets))
	for _, secret := range secrets {
		if secret == nil || secret.Namespace != namespace {
			continue
		}
		if _, found := byName[secret.Name]; !found {
			byName[secret.Name] = secret
		}
	}

	digest := sha256.New()
	stamped := false
	for _, name := range ProxyMountedSecretNames() {
		secret, found := byName[name]
		if !found {
			continue
		}

		stamped = true
		fmt.Fprintf(digest, "secret %s\n", name)
		keys := make([]string, 0, len(secret.Data))
		for key := range secret.Data {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(digest, "%s=%x\n", key, sha256.Sum256(secret.Data[key]))
		}
	}

	if !stamped {
		return "", false
	}

	return hex.EncodeToString(digest.Sum(nil)), true
}
