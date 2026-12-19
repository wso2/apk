/*
 *  Copyright (c) 2024, WSO2 LLC. (http://www.wso2.org) All Rights Reserved.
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
 *
 *  This file contains code derived from Envoy Gateway,
 *  https://github.com/envoyproxy/gateway
 *  and is provided here subject to the following:
 *  Copyright Project Envoy Gateway Authors
 *
 */

package kubernetes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/wso2/apk/adapter/internal/operator/gateway-api/infrastructure/kubernetes/resource"
	"github.com/wso2/apk/adapter/internal/operator/utils"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// createOrUpdateServiceAccount creates a ServiceAccount in the kube api server based on the
// provided ResourceRender, if it doesn't exist and updates it if it does.
func (i *Infra) createOrUpdateServiceAccount(ctx context.Context, r ResourceRender) error {
	sa, err := r.ServiceAccount()
	if err != nil {
		return err
	}

	current := &corev1.ServiceAccount{}
	key := utils.NamespacedName(sa)

	return i.Client.CreateOrUpdate(ctx, key, current, sa, func() bool {
		// the service account never changed, does not need to update
		// fixes https://github.com/envoyproxy/gateway/issues/1604
		return false
	})
}

// // createOrUpdateConfigMap creates a ConfigMap in the Kube api server based on the provided
// // ResourceRender, if it doesn't exist and updates it if it does.
// func (i *Infra) createOrUpdateConfigMap(ctx context.Context, r ResourceRender) error {
// 	cm, err := r.ConfigMap()
// 	if err != nil {
// 		return err
// 	}

// 	if cm == nil {
// 		return nil
// 	}
// 	current := &corev1.ConfigMap{}
// 	key := types.NamespacedName{
// 		Namespace: cm.Namespace,
// 		Name:      cm.Name,
// 	}

// 	return i.Client.CreateOrUpdate(ctx, key, current, cm, func() bool {
// 		return !reflect.DeepEqual(cm.Data, current.Data)
// 	})
// }

// createOrUpdateDeployment creates a Deployment in the kube api server based on the provided
// ResourceRender, if it doesn't exist and updates it if it does.
func (i *Infra) createOrUpdateDeployment(ctx context.Context, r ResourceRender) error {
	deployment, err := r.Deployment()
	if err != nil {
		return err
	}

	// Record what the mounted Secrets currently hold on the pod template. A Secret
	// that a pod mounts is never updated in place for a subPath mount, so a renewed
	// certificate only reaches the containers when the pods are replaced. Stamping the
	// content here makes that replacement a difference in the pod template, which the
	// update below turns into a rollout.
	if err := i.stampMountedSecretHash(ctx, deployment); err != nil {
		return err
	}

	current := &appsv1.Deployment{}
	key := types.NamespacedName{
		Namespace: deployment.Namespace,
		Name:      deployment.Name,
	}

	hpa, err := r.HorizontalPodAutoscaler()
	if err != nil {
		return err
	}

	var opts cmp.Options
	if hpa != nil {
		opts = append(opts, cmpopts.IgnoreFields(appsv1.DeploymentSpec{}, "Replicas"))
	}

	return i.Client.CreateOrUpdate(ctx, key, current, deployment, func() bool {
		return !cmp.Equal(current.Spec, deployment.Spec, opts...)
	})
}

// MountedSecretHashAnnotation records, on the pod template, a hash of every Secret the
// pod mounts. A certificate renewed in place changes this hash and rolls the pods, which
// is the only way a subPath-mounted file reaches a running container.
const MountedSecretHashAnnotation = "gateway.apk.wso2.com/mounted-secret-hash"

// stampMountedSecretHash sets MountedSecretHashAnnotation on the pod template from the
// content of the Secrets the pod mounts. A Secret that does not exist yet is skipped
// rather than failed on: the certificates are created by cert-manager and the operator may
// reconcile before they exist, and a later reconcile stamps the hash once they do.
func (i *Infra) stampMountedSecretHash(ctx context.Context, deployment *appsv1.Deployment) error {
	names := mountedSecretNames(deployment.Spec.Template.Spec.Volumes)
	if len(names) == 0 {
		return nil
	}

	digest := sha256.New()
	stamped := false
	for _, name := range names {
		secret := &corev1.Secret{}
		key := types.NamespacedName{Namespace: deployment.Namespace, Name: name}
		if err := i.Client.Get(ctx, key, secret); err != nil {
			if kerrors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("failed to read mounted secret %s: %w", key, err)
		}

		// Name and keys are written in sorted order so the hash depends on the content
		// and not on map iteration order.
		stamped = true
		fmt.Fprintf(digest, "secret %s\n", name)
		keys := make([]string, 0, len(secret.Data))
		for k := range secret.Data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(digest, "%s=%x\n", k, sha256.Sum256(secret.Data[k]))
		}
	}
	if !stamped {
		return nil
	}

	if deployment.Spec.Template.Annotations == nil {
		deployment.Spec.Template.Annotations = map[string]string{}
	}
	deployment.Spec.Template.Annotations[MountedSecretHashAnnotation] = hex.EncodeToString(digest.Sum(nil))

	return nil
}

// mountedSecretNames returns the names of the Secrets mounted by the given volumes, sorted
// and de-duplicated.
func mountedSecretNames(volumes []corev1.Volume) []string {
	seen := map[string]struct{}{}
	for _, v := range volumes {
		if v.Secret != nil && v.Secret.SecretName != "" {
			seen[v.Secret.SecretName] = struct{}{}
		}
		if v.Projected != nil {
			for _, src := range v.Projected.Sources {
				if src.Secret != nil && src.Secret.Name != "" {
					seen[src.Secret.Name] = struct{}{}
				}
			}
		}
	}

	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)

	return names
}

// createOrUpdateHPA creates HorizontalPodAutoscaler object in the kube api server based on
// the provided ResourceRender, if it doesn't exist and updates it if it does,
// and delete hpa if not set.
func (i *Infra) createOrUpdateHPA(ctx context.Context, r ResourceRender) error {
	hpa, err := r.HorizontalPodAutoscaler()
	if err != nil {
		return err
	}

	// when HorizontalPodAutoscaler is not set,
	// then delete the object in the kube api server if any.
	if hpa == nil {
		return i.deleteHPA(ctx, r)
	}
	current := &autoscalingv2.HorizontalPodAutoscaler{}
	key := types.NamespacedName{
		Namespace: hpa.Namespace,
		Name:      hpa.Name,
	}
	return i.Client.CreateOrUpdate(ctx, key, current, hpa, func() bool {
		return !cmp.Equal(hpa.Spec, current.Spec)
	})
}

// createOrUpdateRateLimitService creates a Service in the kube api server based on the provided ResourceRender,
// if it doesn't exist or updates it if it does.
func (i *Infra) createOrUpdateService(ctx context.Context, r ResourceRender) error {
	svc, err := r.Service()
	if err != nil {
		return err
	}

	current := &corev1.Service{}
	key := types.NamespacedName{
		Namespace: svc.Namespace,
		Name:      svc.Name,
	}

	return i.Client.CreateOrUpdate(ctx, key, current, svc, func() bool {
		return !resource.CompareSvc(svc, current)
	})
}

// deleteServiceAccount deletes the ServiceAccount in the kube api server, if it exists.
func (i *Infra) deleteServiceAccount(ctx context.Context, r ResourceRender) error {
	sa := &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: i.Namespace,
			Name:      r.Name(),
		},
	}

	return i.Client.Delete(ctx, sa)
}

// deleteDeployment deletes the Envoy Deployment in the kube api server, if it exists.
func (i *Infra) deleteDeployment(ctx context.Context, r ResourceRender) error {
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: i.Namespace,
			Name:      r.Name(),
		},
	}

	return i.Client.Delete(ctx, deployment)
}

// deleteConfigMap deletes the ConfigMap in the kube api server, if it exists.
func (i *Infra) deleteConfigMap(ctx context.Context, r ResourceRender) error {
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: i.Namespace,
			Name:      r.Name(),
		},
	}

	return i.Client.Delete(ctx, cm)
}

// deleteService deletes the Service in the kube api server, if it exists.
func (i *Infra) deleteService(ctx context.Context, r ResourceRender) error {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: i.Namespace,
			Name:      r.Name(),
		},
	}

	return i.Client.Delete(ctx, svc)
}

// deleteHpa deletes the Horizontal Pod Autoscaler associated to its renderer, if it exists.
func (i *Infra) deleteHPA(ctx context.Context, r ResourceRender) error {
	hpa := &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: i.Namespace,
			Name:      r.Name(),
		},
	}

	return i.Client.Delete(ctx, hpa)
}
