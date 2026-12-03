package client

import (
	"context"
	"fmt"
	"strings"

	configapi "github.com/sdcio/config-server/apis/config"
	configapiv1 "github.com/sdcio/config-server/apis/config/v1"
	configCR "github.com/sdcio/config-server/pkg/generated/clientset/versioned"
	"github.com/sdcio/kubectl-sdc/pkg/types"
	sdcpb "github.com/sdcio/sdc-protos/sdcpb"
	"google.golang.org/protobuf/encoding/protojson"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
)

const (
	// TargetLabel is the label config-server sets on Deviations (and other
	// target-scoped resources) to identify the owning Target.
	TargetLabel = configapi.TargetNameKey
)

var (
	// deviationGVR and targetGVR are derived from config-server's served API
	// version so a version bump only requires updating the configapiv1 import.
	deviationGVR = configapiv1.SchemeGroupVersion.WithResource(configapi.DeviationPlural)
	targetGVR    = configapiv1.SchemeGroupVersion.WithResource(configapi.TargetPlural)
)

type ConfigClient struct {
	// c is the clientset for interacting with the config server CRDs
	c *configCR.Clientset
	// mdClient is used for fetching metadata like names of resources without fetching the entire object
	mdClient metadata.Interface
}

func NewConfigClient(restConfig *rest.Config) (*ConfigClient, error) {
	// Create the clientset for the config server CRDs
	clientset, err := configCR.NewForConfig(restConfig)
	if err != nil {
		return nil, err
	}

	// Create a dynamic client for metadata operations
	mdclient, err := metadata.NewForConfig(restConfig)
	if err != nil {
		return nil, err
	}

	return &ConfigClient{
		c:        clientset,
		mdClient: mdclient,
	}, nil
}

// GetDeviationByName retrieves a specific deviation by name and converts it to the internal type
func (c *ConfigClient) GetDeviationByName(ctx context.Context, namespace string, deviationName string) (*types.IntentDeviations, error) {
	resp, err := c.c.ConfigV1().Deviations(namespace).Get(ctx, deviationName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}

	return ConvertDeviationIntent(resp)
}

// GetDeviationsByTarget retrieves all deviations for a given target and converts them to the internal type
func (c *ConfigClient) GetDeviationsByTarget(ctx context.Context, namespace string, targetName string) (types.Deviations, error) {
	labelselector := metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: map[string]string{TargetLabel: targetName}})

	resp, err := c.c.ConfigV1().Deviations(namespace).List(ctx, metav1.ListOptions{LabelSelector: labelselector})
	if err != nil {
		return nil, err
	}

	return ConvertDeviations(resp)
}

func (c *ConfigClient) ListDeviationNames(ctx context.Context, namespace string, labels map[string]string) ([]string, error) {
	listOptions := metav1.ListOptions{}
	if len(labels) > 0 {
		listOptions.LabelSelector = metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: labels})
	}

	// This call sends the "Accept: application/json;as=PartialObjectMetadataList" header automatically
	list, err := c.mdClient.Resource(deviationGVR).Namespace(namespace).List(ctx, listOptions)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(list.Items))
	for _, item := range list.Items {
		names = append(names, item.Name)
	}

	return names, nil
}

func (c *ConfigClient) GetBlameTree(ctx context.Context, namespace string, device string) (*sdcpb.BlameTreeElement, error) {
	restClient := c.c.ConfigV1().RESTClient()

	obj := &configapiv1.TargetConfigBlame{}

	apiReq := restClient.
		Get().
		Namespace(namespace).
		Resource(configapi.TargetPlural).
		Name(device).
		SubResource(configapi.SubResource_ConfigBlame)

	apiResult := apiReq.Do(ctx)

	if apiResult.Error() != nil {
		return nil, apiResult.Error()
	}

	err := apiResult.Into(obj)
	if err != nil {
		return nil, err
	}

	bte := &sdcpb.BlameTreeElement{}
	err = protojson.Unmarshal(obj.Value.Raw, bte)
	if err != nil {
		return nil, err
	}
	return bte, nil
}

func (c *ConfigClient) ListTargetNames(ctx context.Context, namespace string) ([]string, error) {
	resp, err := c.mdClient.Resource(targetGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}

	result := make([]string, 0, len(resp.Items))

	for _, i := range resp.Items {
		result = append(result, i.Name)
	}

	return result, nil
}

// NewTargetClearDeviation builds a TargetClearDeviation request body from
// internal deviation state, ready to be posted to the cleardeviation subresource.
func NewTargetClearDeviation(namespace, targetName string, devs types.Deviations) *configapiv1.TargetClearDeviation {
	content := make([]configapiv1.TargetClearDeviationConfig, 0, len(devs))
	for _, d := range devs {
		content = append(content, configapiv1.TargetClearDeviationConfig{
			Name:  d.IntentName(),
			Paths: d.DeviationPaths(),
		})
	}

	r := &configapiv1.TargetClearDeviation{
		TypeMeta: metav1.TypeMeta{
			Kind:       configapiv1.TargetClearDeviationKind,
			APIVersion: configapiv1.SchemeGroupVersion.Identifier(),
		},
		Spec: &configapiv1.TargetClearDeviationSpec{
			Config: content,
		},
	}
	r.SetName(targetName)
	r.SetNamespace(namespace)
	return r
}

// ClearTargetDeviations posts a pre-built TargetClearDeviation to the
// cleardeviation subresource and returns any non-fatal warnings the
// server attached to the response. Per-entry failures reported in the
// 200-OK body are turned into an error so callers don't mistake a
// partial failure for success.
func (c *ConfigClient) ClearTargetDeviations(ctx context.Context, resource *configapiv1.TargetClearDeviation) ([]string, error) {
	restClient := c.c.ConfigV1().RESTClient()

	result := restClient.
		Post().
		Namespace(resource.Namespace).
		Resource(configapi.TargetPlural).
		Name(resource.Name).
		SubResource(resource.SubResourceName()).
		Body(resource).
		Do(ctx)

	if err := result.Error(); err != nil {
		return nil, err
	}

	rsp := &configapiv1.TargetClearDeviation{}
	if err := result.Into(rsp); err != nil {
		return nil, fmt.Errorf("clear deviations: decode response: %w", err)
	}
	if rsp.Status == nil {
		return nil, nil
	}

	warnings := append([]string(nil), rsp.Status.Warnings...)
	var failed []string
	for _, r := range rsp.Status.Results {
		for _, w := range r.Warnings {
			warnings = append(warnings, fmt.Sprintf("%s: %s", r.Name, w))
		}
		if !r.Success {
			for _, e := range r.Errors {
				failed = append(failed, fmt.Sprintf("%s: %s", r.Name, e))
			}
		}
	}
	if len(failed) > 0 {
		msg := rsp.Status.Message
		if msg == "" {
			msg = "clear deviations partially failed"
		}
		return warnings, fmt.Errorf("%s:\n%s", msg, strings.Join(failed, "\n"))
	}
	return warnings, nil
}

func (c *ConfigClient) GetRunningConfig(ctx context.Context, namespace string, name string, format Format) (*configapiv1.TargetRunningConfig, error) {
	restClient := c.c.ConfigV1().RESTClient()

	obj := &configapiv1.TargetRunningConfig{}

	apiReq := restClient.
		Get().
		Namespace(namespace).
		Resource(configapi.TargetPlural).
		Name(name).
		SubResource(configapi.SubResource_RunningConfig).
		Param("format", string(format)) // TODO: this should become more enum like in the future, but for now we just assume the server will handle it correctly

	apiResult := apiReq.Do(ctx)

	if apiResult.Error() != nil {
		return nil, apiResult.Error()
	}

	err := apiResult.Into(obj)
	if err != nil {
		return nil, err
	}

	return obj, nil
}