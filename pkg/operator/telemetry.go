package operator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/wandb/wsm/pkg/kubectl"
	"github.com/wandb/wsm/pkg/observability/telemetry"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/cli"
	v1 "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage/driver"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
)

// GetOperatorTelemetryConfig reads back the telemetry config wsm installed into
// the operator's Helm release.
func GetOperatorTelemetryConfig(ctx context.Context, namespace string) (telemetry.Config, error) {
	const releaseName = "wandb-operator"

	settings := cli.New()
	settings.SetNamespace(namespace)
	settings.KubeContext = kubectl.GetContext()

	actionConfig, err := initActionConfig(settings)
	if err != nil {
		return telemetry.Config{}, fmt.Errorf("failed to initialize action config: %w", err)
	}

	rel, err := action.NewGet(actionConfig).Run(releaseName)
	if err != nil {
		return telemetry.Config{}, fmt.Errorf("operator not installed in namespace %q: %w", namespace, err)
	}
	release, ok := rel.(*v1.Release)
	if !ok {
		return telemetry.Config{}, fmt.Errorf("unexpected release type for %q", releaseName)
	}

	values, _ := release.Config["telemetry"].(map[string]interface{})
	return telemetry.ParseValues(values), nil
}

// InstalledOperatorRelease returns nil for a new install. An unreadable release
// must stop the upgrade before shared services are changed.
func InstalledOperatorRelease(namespace string) (*v1.Release, error) {
	settings := cli.New()
	settings.SetNamespace(namespace)
	settings.KubeContext = kubectl.GetContext()
	cfg, err := initActionConfig(settings)
	if err != nil {
		return nil, err
	}
	r, err := action.NewGet(cfg).Run("wandb-operator")
	if errors.Is(err, driver.ErrReleaseNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read installed operator release: %w", err)
	}
	rel, ok := r.(*v1.Release)
	if !ok {
		return nil, fmt.Errorf("unexpected operator release type %T", r)
	}
	if rel.Info == nil || rel.Info.Status != "deployed" {
		return nil, errors.New("latest operator release is not deployed, resolve its Helm status before upgrading")
	}
	return rel, nil
}

// Helm prunes resources omitted by the next release. Check both the preparation
// and final render before allowing either phase to change the cluster.
func checkInstanceOwnership(rel *v1.Release, previous []string) ([]string, error) {
	// Helm runs hooks separately. Their deletion policies make them unsafe
	// owners for namespaces or W&B instances, even if later phases retain them.
	for _, hook := range rel.Hooks {
		if hook.Kind != "Namespace" && hook.Kind != "WeightsAndBiases" {
			continue
		}
		names, err := operatorNamespaces(hook.Manifest)
		if err != nil {
			return nil, fmt.Errorf("operator hook %q: %w", hook.Name, err)
		}
		if len(names) != 0 {
			return nil, fmt.Errorf("operator hook %q manages namespace %q", hook.Name, names[0])
		}
	}
	namespaces, err := operatorNamespaces(rel.Manifest)
	if err != nil {
		return nil, err
	}
	for _, name := range previous {
		// Helm checks resource-policy on the live namespace at deletion time.
		// A keep annotation in the stored release cannot guarantee retention.
		if !slices.Contains(namespaces, name) {
			return nil, fmt.Errorf("namespace %q would leave the operator release, migrate its ownership first even if the manifest specifies helm.sh/resource-policy: keep", name)
		}
	}
	return namespaces, nil
}

func operatorNamespaces(manifest string) ([]string, error) {
	if strings.TrimSpace(manifest) == "" {
		return nil, errors.New("cannot verify ownership in an empty operator release manifest")
	}
	var namespaces []string
	decoder := k8syaml.NewYAMLOrJSONDecoder(strings.NewReader(manifest), 4096)
	for {
		var obj unstructured.Unstructured
		err := decoder.Decode(&obj.Object)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.New("cannot verify ownership in the operator release manifest")
		}
		switch {
		case obj.GetKind() == "Namespace" && obj.GetAPIVersion() == "v1":
			namespaces = append(namespaces, obj.GetName())
		case obj.GetKind() == "WeightsAndBiases" && obj.GroupVersionKind().Group == "apps.wandb.com":
			return nil, fmt.Errorf("operator chart owns %s/%s, migrate the instance before upgrading", obj.GetNamespace(), obj.GetName())
		}
	}
	return namespaces, nil
}
