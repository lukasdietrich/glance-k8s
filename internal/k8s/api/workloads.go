package api

import (
	"context"

	corev1 "k8s.io/api/core/v1"
)

var podsResource = corev1.SchemeGroupVersion.WithResource("pods")

func (c *Client) Deployments(ctx context.Context) ([]Deployment, error) {
	return fetchContinue(ctx,
		func(ctx context.Context, opts listOptions) ([]Deployment, string, error) {
			deploymentList, err := c.kube.AppsV1().Deployments("").List(ctx, opts)
			if err != nil {
				return nil, "", err
			}

			return deploymentList.Items, deploymentList.Continue, err
		})
}

func (c *Client) StatefulSets(ctx context.Context) ([]StatefulSet, error) {
	return fetchContinue(ctx,
		func(ctx context.Context, opts listOptions) ([]StatefulSet, string, error) {
			statefulSetList, err := c.kube.AppsV1().StatefulSets("").List(ctx, opts)
			if err != nil {
				return nil, "", err
			}

			return statefulSetList.Items, statefulSetList.Continue, err
		})
}

// Pods lists the metadata of pods that can serve traffic. Matching needs
// labels and owners, not pod specs. Like endpoint selection, it skips
// finished pods (evicted, completed), which keep their last labels.
func (c *Client) Pods(ctx context.Context) ([]Pod, error) {
	return fetchContinue(ctx,
		func(ctx context.Context, opts listOptions) ([]Pod, string, error) {
			opts.FieldSelector = "status.phase!=Failed,status.phase!=Succeeded"

			podList, err := c.metadata.Resource(podsResource).Namespace("").List(ctx, opts)
			if err != nil {
				return nil, "", err
			}

			return podList.Items, podList.Continue, nil
		})
}

func (c *Client) DaemonSets(ctx context.Context) ([]DaemonSet, error) {
	return fetchContinue(ctx,
		func(ctx context.Context, opts listOptions) ([]DaemonSet, string, error) {
			daemonSetList, err := c.kube.AppsV1().DaemonSets("").List(ctx, opts)
			if err != nil {
				return nil, "", err
			}

			return daemonSetList.Items, daemonSetList.Continue, err
		})
}
