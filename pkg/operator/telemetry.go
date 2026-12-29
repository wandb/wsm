package operator

import (
	"context"
	"fmt"
	"strings"

	"github.com/wandb/wsm/pkg/kubectl"
	"github.com/wandb/wsm/pkg/observability/telemetry"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/cli"
	v1 "helm.sh/helm/v4/pkg/release/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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

func configureKubeletDirect(ctx context.Context, cfg *telemetry.Config, ch chart.Charter, kubeContext string) error {
	return resolveKubeletDirect(cfg, ch, func() (bool, error) {
		if !strings.HasPrefix(kubeContext, "kind-") {
			return false, nil
		}
		return kubectl.HasDeploymentMarker(ctx, "default", "kubelet-serving")
	})
}

func resolveKubeletDirect(cfg *telemetry.Config, ch chart.Charter, bootstrapped func() (bool, error)) error {
	c, ok := ch.(*chartv2.Chart)
	if !ok {
		return fmt.Errorf("unexpected chart type %T", ch)
	}
	_, supported, err := unstructured.NestedBool(c.Values, "telemetry", "scrape", "kubeletDirect")
	if err != nil {
		return err
	}
	if cfg.KubeletDirect != nil {
		if *cfg.KubeletDirect && !supported {
			return fmt.Errorf("telemetry.scrape.kubeletDirect requires a newer chart; select one with --operator-chart-version or explicitly set --observability-kubelet-direct=false")
		}
		return nil
	}
	if cfg.Mode == telemetry.ModeOff {
		return nil
	}
	verified, err := bootstrapped()
	if err != nil {
		return fmt.Errorf("check Kind serving certificate marker: %w", err)
	}
	if verified && supported {
		cfg.KubeletDirect = &verified
	} else if verified {
		fmt.Println("  → This chart lacks telemetry.scrape.kubeletDirect; using the API server proxy")
	}
	return nil
}
