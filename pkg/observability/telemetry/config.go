package telemetry

import (
	"context"
	"fmt"
	"strings"
	"time"

	v2 "github.com/wandb/operator/api/v2"
	"github.com/wandb/wsm/pkg/kubectl"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
)

const (
	ModeOff     = "off"
	ModeFull    = "full"
	ModeForward = "forward"

	victoriaMetricsOperatorName = "wandb-operator-victoria-metrics-operator"
	grafanaOperatorName         = "wandb-operator-grafana-operator"
)

func ValidMode(mode string) bool {
	switch mode {
	case ModeOff, ModeFull, ModeForward:
		return true
	default:
		return false
	}
}

// Config bundles the operator-chart telemetry values wsm sets. Every field
// except Mode is optional; an empty/zero field is omitted so the chart default
// for that key is preserved.
type Config struct {
	Mode              string
	ForwardEndpoint   string
	OtelSecretName    string
	OtelProtocol      string
	OtelServiceName   string
	OtelResourceAttrs string
	ForwardProtocol   string
	ForwardHeaders    map[string]string
	// The operator chart defaults telemetry.scrape.kubeStateMetrics to false; wsm
	// flips it on when it's managing KSM under full mode, else the installed KSM
	// emits kube_* metrics that nothing scrapes.
	ScrapeKubeStateMetrics bool
	// nil leaves the installed setting or chart default intact.
	KubeletDirect *bool
}

// BuildValues renders a Config into the operator chart's telemetry.* values
// block. ParseValues is its inverse.
func BuildValues(t Config) map[string]interface{} {
	values := map[string]interface{}{"mode": t.Mode}

	otel := map[string]interface{}{}
	if t.OtelSecretName != "" {
		otel["secretName"] = t.OtelSecretName
	}
	if t.OtelProtocol != "" {
		otel["protocol"] = t.OtelProtocol
	}
	if t.OtelServiceName != "" {
		otel["serviceName"] = t.OtelServiceName
	}
	if t.OtelResourceAttrs != "" {
		otel["resourceAttributes"] = t.OtelResourceAttrs
	}
	if len(otel) > 0 {
		values["otel"] = otel
	}

	scrape := map[string]interface{}{}
	if t.ScrapeKubeStateMetrics {
		scrape["kubeStateMetrics"] = true
	}
	if t.KubeletDirect != nil {
		scrape["kubeletDirect"] = *t.KubeletDirect
	}
	if len(scrape) > 0 {
		values["scrape"] = scrape
	}

	if crds := crdToggles(t.Mode); crds != nil {
		values["crds"] = crds
	}

	// full and forward keep the chart default (enabled).
	if t.Mode == ModeOff {
		values["logAgent"] = logAgentOff()
	}

	if t.Mode == ModeForward {
		otlp := map[string]interface{}{"endpoint": t.ForwardEndpoint}
		if t.ForwardProtocol != "" {
			otlp["protocol"] = t.ForwardProtocol
		}
		if len(t.ForwardHeaders) > 0 {
			// Helm validates values as map[string]interface{}; map[string]string trips its type detector.
			headers := make(map[string]interface{}, len(t.ForwardHeaders))
			for k, v := range t.ForwardHeaders {
				headers[k] = v
			}
			otlp["headers"] = headers
		}
		values["forwarding"] = map[string]interface{}{"otlp": otlp}
	}
	return values
}

// crdToggles is the telemetry.crds block for a mode; nil for off.
func crdToggles(mode string) map[string]interface{} {
	switch mode {
	case ModeFull:
		return map[string]interface{}{"victoriaMetrics": true, "grafana": true}
	case ModeForward:
		return map[string]interface{}{"victoriaMetrics": true}
	}
	return nil
}

func logAgentOff() map[string]interface{} {
	return map[string]interface{}{"enabled": false}
}

// ImageRenderValues renders every telemetry image as its upstream ref, for mirroring.
func ImageRenderValues() map[string]any {
	values := BuildValues(Config{Mode: ModeFull})
	values["alerting"] = map[string]any{"enabled": true}
	return map[string]any{
		"telemetry":                 values,
		"global":                    map[string]any{"image": map[string]any{"registry": "docker.io"}},
		"victoria-metrics-operator": map[string]any{"enabled": true, "crds": kubectlHook("registry.k8s.io", "")},
		"grafana-operator":          map[string]any{"enabled": true},
	}
}

// ImageValues points a full or forward install's telemetry images at registry and adds the pull secrets.
func ImageValues(mode, registry, kubectlTag string, pullSecrets []string) map[string]any {
	values := map[string]any{}
	global := map[string]any{}
	grafanaOperator := map[string]any{}
	if registry != "" {
		global["image"] = map[string]any{"registry": registry}
		values["victoria-metrics-operator"] = map[string]any{"crds": kubectlHook(registry, kubectlTag)}
		grafanaOperator["global"] = map[string]any{"imageRegistry": registry}
	}
	if len(pullSecrets) > 0 {
		secrets := make([]any, 0, len(pullSecrets))
		for _, name := range pullSecrets {
			secrets = append(secrets, map[string]any{"name": name})
		}
		global["imagePullSecrets"] = secrets
		grafanaOperator["imagePullSecrets"] = secrets
	}
	if len(global) > 0 {
		values["global"] = global
	}
	if mode == ModeFull && len(grafanaOperator) > 0 {
		values["grafana-operator"] = grafanaOperator
	}
	return values
}

// kubectlHook sets the victoria-metrics CRD-upgrade hook's kubectl image.
func kubectlHook(registry, tag string) map[string]any {
	image := map[string]any{"registry": registry, "repository": "kubectl"}
	if tag != "" {
		image["tag"] = tag
	}
	return map[string]any{"upgrade": map[string]any{"kubectl": map[string]any{"image": image}}}
}

// PrepValues is the base values with telemetry off and its operators disabled
// but the CRDs enabled — the CRD-preparation upgrade that runs before the stack
// is turned on.
func PrepValues(base map[string]interface{}, mode string) map[string]interface{} {
	prep := make(map[string]interface{}, len(base))
	for k, v := range base {
		prep[k] = v
	}
	telemetry := map[string]interface{}{"mode": ModeOff, "logAgent": logAgentOff()}
	if crds := crdToggles(mode); crds != nil {
		telemetry["crds"] = crds
	}
	if bt, ok := base["telemetry"].(map[string]interface{}); ok {
		if ns, ok := bt["namespace"]; ok {
			telemetry["namespace"] = ns
		}
	}
	prep["telemetry"] = telemetry
	prep["victoria-metrics-operator"] = map[string]interface{}{"enabled": false}
	prep["grafana-operator"] = map[string]interface{}{"enabled": false}
	return prep
}

var crdGVR = schema.GroupVersionResource{
	Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions",
}

var victoriaMetricsCRDNames = []string{
	"vmagents.operator.victoriametrics.com",
	"vmalerts.operator.victoriametrics.com",
	"vmrules.operator.victoriametrics.com",
	"vmnodescrapes.operator.victoriametrics.com",
	"vmservicescrapes.operator.victoriametrics.com",
	"vmpodscrapes.operator.victoriametrics.com",
	"vmsingles.operator.victoriametrics.com",
	"vlsingles.operator.victoriametrics.com",
	"vtsingles.operator.victoriametrics.com",
}

var grafanaCRDNames = []string{
	"grafanas.grafana.integreatly.org",
	"grafanadatasources.grafana.integreatly.org",
	"grafanadashboards.grafana.integreatly.org",
}

var victoriaResourceGVRs = []schema.GroupVersionResource{
	{Group: "operator.victoriametrics.com", Version: "v1beta1", Resource: "vmagents"},
	{Group: "operator.victoriametrics.com", Version: "v1beta1", Resource: "vmalerts"},
	{Group: "operator.victoriametrics.com", Version: "v1beta1", Resource: "vmrules"},
	{Group: "operator.victoriametrics.com", Version: "v1beta1", Resource: "vmnodescrapes"},
	{Group: "operator.victoriametrics.com", Version: "v1beta1", Resource: "vmservicescrapes"},
	{Group: "operator.victoriametrics.com", Version: "v1beta1", Resource: "vmpodscrapes"},
	{Group: "operator.victoriametrics.com", Version: "v1beta1", Resource: "vmsingles"},
	{Group: "operator.victoriametrics.com", Version: "v1", Resource: "vlsingles"},
	{Group: "operator.victoriametrics.com", Version: "v1", Resource: "vtsingles"},
}

var grafanaResourceGVRs = []schema.GroupVersionResource{
	{Group: "grafana.integreatly.org", Version: "v1beta1", Resource: "grafanas"},
	{Group: "grafana.integreatly.org", Version: "v1beta1", Resource: "grafanadatasources"},
	{Group: "grafana.integreatly.org", Version: "v1beta1", Resource: "grafanadashboards"},
}

// crdNames are all CRDs instantiated by the telemetry chart for a mode. Keep
// this list aligned with the chart resources so the final Helm upgrade cannot
// race an API that the CRD-preparation upgrade has not Established yet.
func crdNames(mode string) []string {
	switch mode {
	case ModeForward:
		return append([]string(nil), victoriaMetricsCRDNames...)
	case ModeFull:
		names := append([]string(nil), victoriaMetricsCRDNames...)
		return append(names, grafanaCRDNames...)
	}
	return nil
}

func crdEstablished(obj map[string]interface{}) bool {
	conditions, _, _ := unstructured.NestedSlice(obj, "status", "conditions")
	for _, c := range conditions {
		cond, ok := c.(map[string]interface{})
		if ok && cond["type"] == "Established" && cond["status"] == "True" {
			return true
		}
	}
	return false
}

// CRDsEstablished reports whether every telemetry CRD for the mode is Established.
func CRDsEstablished(ctx context.Context, mode string) (bool, error) {
	names := crdNames(mode)
	if len(names) == 0 {
		return true, nil
	}
	_, dyn, err := kubectl.GetDynamicClientset()
	if err != nil {
		return false, err
	}
	for _, name := range names {
		crd, err := dyn.Resource(crdGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil || !crdEstablished(crd.Object) {
			return false, nil
		}
	}
	return true, nil
}

// WaitForCRDs blocks until every telemetry CRD for the mode is Established.
func WaitForCRDs(ctx context.Context, mode string, timeout time.Duration) error {
	names := crdNames(mode)
	if len(names) == 0 {
		return nil
	}
	_, dyn, err := kubectl.GetDynamicClientset()
	if err != nil {
		return err
	}
	return wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		for _, name := range names {
			crd, err := dyn.Resource(crdGVR).Get(ctx, name, metav1.GetOptions{})
			if err != nil || !crdEstablished(crd.Object) {
				return false, nil
			}
		}
		return true, nil
	})
}

// CleanupRequired reports whether a mode transition disables a controller.
func CleanupRequired(fromMode, toMode string) bool {
	return len(resourcesToRemove(fromMode, toMode)) > 0
}

// CleanupResources deletes telemetry CRs before their controllers are disabled.
func CleanupResources(ctx context.Context, namespace, fromMode, toMode string, timeout time.Duration) error {
	resources := resourcesToRemove(fromMode, toMode)
	if len(resources) == 0 {
		return nil
	}

	_, dyn, err := kubectl.GetDynamicClientset()
	if err != nil {
		return err
	}
	selector := "app.kubernetes.io/component=telemetry"
	for _, gvr := range resources {
		err := dyn.Resource(gvr).Namespace(namespace).DeleteCollection(
			ctx,
			metav1.DeleteOptions{},
			metav1.ListOptions{LabelSelector: selector},
		)
		if err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("delete %s telemetry resources: %w", gvr.Resource, err)
		}
	}

	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		for _, gvr := range resources {
			list, err := dyn.Resource(gvr).Namespace(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
			if errors.IsNotFound(err) {
				continue
			}
			if err != nil {
				return false, err
			}
			if len(list.Items) > 0 {
				return false, nil
			}
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("wait for telemetry resources to be removed: %w", err)
	}
	return nil
}

func resourcesToRemove(fromMode, toMode string) []schema.GroupVersionResource {
	var resources []schema.GroupVersionResource
	if fromMode == ModeFull && toMode != ModeFull {
		resources = append(resources, grafanaResourceGVRs...)
	}
	if fromMode != ModeOff && toMode == ModeOff {
		resources = append(resources, victoriaResourceGVRs...)
	}
	return resources
}

// ControllersReady reports whether the controllers required by mode are ready.
func ControllersReady(ctx context.Context, namespace, mode string) (bool, error) {
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return false, err
	}

	deploymentNames := []string{victoriaMetricsOperatorName}
	if mode == ModeFull {
		deploymentNames = append(deploymentNames, grafanaOperatorName)
	}
	for _, name := range deploymentNames {
		deployment, err := cs.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		if errors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("get observability controller deployment %s/%s: %w", namespace, name, err)
		}
		if deployment.DeletionTimestamp != nil || deployment.Status.AvailableReplicas < 1 {
			return false, nil
		}
	}

	endpointSlices, err := cs.DiscoveryV1().EndpointSlices(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: discoveryv1.LabelServiceName + "=" + victoriaMetricsOperatorName,
	})
	if err != nil {
		return false, fmt.Errorf("get VictoriaMetrics operator webhook endpoints: %w", err)
	}
	for _, endpointSlice := range endpointSlices.Items {
		for _, endpoint := range endpointSlice.Endpoints {
			if len(endpoint.Addresses) > 0 && (endpoint.Conditions.Ready == nil || *endpoint.Conditions.Ready) {
				return true, nil
			}
		}
	}
	return false, nil
}

// WaitForControllers blocks until the controllers required by mode are ready.
func WaitForControllers(ctx context.Context, namespace, mode string, timeout time.Duration) error {
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		return ControllersReady(ctx, namespace, mode)
	})
	if err != nil {
		return fmt.Errorf("observability controllers not ready: %w", err)
	}
	return nil
}

// IsWebhookStartupError reports a VictoriaMetrics webhook startup race.
func IsWebhookStartupError(err error) bool {
	return strings.Contains(err.Error(), "failed calling webhook") &&
		strings.Contains(err.Error(), victoriaMetricsOperatorName)
}

// ParseValues is the inverse of BuildValues, reading a telemetry.* values block
// back into a Config.
func ParseValues(values map[string]interface{}) Config {
	t := Config{Mode: ModeOff}
	if values == nil {
		return t
	}
	if mode, ok := values["mode"].(string); ok {
		t.Mode = mode
	}
	if otel, ok := values["otel"].(map[string]interface{}); ok {
		t.OtelSecretName, _ = otel["secretName"].(string)
		t.OtelProtocol, _ = otel["protocol"].(string)
		t.OtelServiceName, _ = otel["serviceName"].(string)
		t.OtelResourceAttrs, _ = otel["resourceAttributes"].(string)
	}
	if scrape, ok := values["scrape"].(map[string]interface{}); ok {
		t.ScrapeKubeStateMetrics, _ = scrape["kubeStateMetrics"].(bool)
		if direct, ok := scrape["kubeletDirect"].(bool); ok {
			t.KubeletDirect = &direct
		}
	}
	if fwd, ok := values["forwarding"].(map[string]interface{}); ok {
		if otlp, ok := fwd["otlp"].(map[string]interface{}); ok {
			t.ForwardEndpoint, _ = otlp["endpoint"].(string)
			t.ForwardProtocol, _ = otlp["protocol"].(string)
			if headers, ok := otlp["headers"].(map[string]interface{}); ok {
				t.ForwardHeaders = make(map[string]string, len(headers))
				for k, v := range headers {
					if s, ok := v.(string); ok {
						t.ForwardHeaders[k] = s
					}
				}
			}
		}
	}
	return t
}

// DefaultOmittedEnabled enables telemetry (the CRD default) on managed blocks
// that raw declares without telemetry.enabled; the typed round-trip would send false.
func DefaultOmittedEnabled(cr *v2.WeightsAndBiases, raw map[string]interface{}) {
	omitted := func(fields ...string) bool {
		_, set, _ := unstructured.NestedFieldNoCopy(raw, append(fields, "telemetry", "enabled")...)
		return !set
	}
	for name, s := range cr.Spec.MySQL {
		if s.ManagedMysql != nil && omitted("spec", "mysql", name, "managedMysql") {
			s.ManagedMysql.Telemetry.Enabled = true
		}
	}
	for name, s := range cr.Spec.Redis {
		if s.ManagedRedis != nil && omitted("spec", "redis", name, "managedRedis") {
			s.ManagedRedis.Telemetry.Enabled = true
		}
	}
	for name, s := range cr.Spec.ObjectStore {
		if s.ManagedObjectStore != nil && omitted("spec", "objectStore", name, "managedObjectStore") {
			s.ManagedObjectStore.Telemetry.Enabled = true
		}
	}
	for name, s := range cr.Spec.ClickHouse {
		if s.ManagedClickHouse != nil && omitted("spec", "clickhouse", name, "managedClickhouse") {
			s.ManagedClickHouse.Telemetry.Enabled = true
		}
	}
	if cr.Spec.Kafka.ManagedKafka != nil && omitted("spec", "kafka", "managedKafka") {
		cr.Spec.Kafka.ManagedKafka.Telemetry.Enabled = true
	}
}
