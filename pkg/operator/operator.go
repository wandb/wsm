package operator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/docker/go-connections/tlsconfig"
	appsv1 "github.com/wandb/operator/api/v1"
	v2 "github.com/wandb/operator/api/v2"
	"github.com/wandb/wsm/pkg/kind"
	"github.com/wandb/wsm/pkg/kubectl"
	"github.com/wandb/wsm/pkg/license"
	"github.com/wandb/wsm/pkg/observability/telemetry"
	"gopkg.in/yaml.v3"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/loader"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/registry"
	v1 "helm.sh/helm/v4/pkg/release/v1"
	k8sappsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/metadata"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// CreateNamespace creates a namespace if it doesn't exist
func CreateNamespace(ctx context.Context, namespace string) error {
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return err
	}

	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: namespace,
		},
	}

	_, err = cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})
	if err != nil {
		if strings.Contains(err.Error(), "already exists") {
			return nil
		}
		return fmt.Errorf("failed to create namespace: %w", err)
	}

	return nil
}

const (
	certManagerNamespace      = "cert-manager"
	certManagerDeploymentName = "cert-manager"
	certManagerReleaseName    = "cert-manager"
	certManagerChartRef       = "oci://quay.io/jetstack/charts/cert-manager"
	// CertManagerVersion is the cert-manager chart and image tag wsm installs.
	// Exported so `wsm registry mirror` can build a mirroring plan that matches
	// exactly what `wsm deploy-v2 operator` will request.
	CertManagerVersion = "v1.20.3"

	nginxGatewayNamespace = "nginx-gateway"
	instanceLabel         = "app.kubernetes.io/instance"
	// nginxGatewayDeploymentName is the control plane of wsm's release.
	nginxGatewayDeploymentName = "nginx-gateway-nginx-gateway-fabric"
	nginxGatewayReleaseName    = "nginx-gateway"
	nginxGatewayChartRef       = "oci://ghcr.io/nginx/charts/nginx-gateway-fabric"
	// NginxGatewayVersion is the nginx-gateway-fabric chart and image tag wsm
	// installs. Exported for the same reason as CertManagerVersion.
	NginxGatewayVersion = "2.9.0"
	// GatewayAPIVersion must match NginxGatewayVersion's release notes.
	GatewayAPIVersion = "v1.7.0"
	// nginxGatewayMinKubeVersion is NginxGatewayVersion's minimum Kubernetes.
	nginxGatewayMinKubeVersion = "1.32.0"

	gatewayApiCRDURL = "https://github.com/kubernetes-sigs/gateway-api/releases/download/" + GatewayAPIVersion + "/standard-install.yaml"

	gatewayAPIBundleVersionAnnotation = "gateway.networking.k8s.io/bundle-version"
	gatewayAPIChannelAnnotation       = "gateway.networking.k8s.io/channel"
	gatewayAPIGroup                   = "gateway.networking.k8s.io"
	addonManagerModeKey               = "addonmanager.kubernetes.io/mode"
)

// gatewayAPIStandardCRDs are the CRDs in GatewayAPIVersion's standard bundle; update them with it.
var gatewayAPIStandardCRDs = []string{
	"backendtlspolicies." + gatewayAPIGroup,
	"gatewayclasses." + gatewayAPIGroup,
	"gateways." + gatewayAPIGroup,
	"grpcroutes." + gatewayAPIGroup,
	"httproutes." + gatewayAPIGroup,
	"listenersets." + gatewayAPIGroup,
	"referencegrants." + gatewayAPIGroup,
	"tcproutes." + gatewayAPIGroup,
	"tlsroutes." + gatewayAPIGroup,
	"udproutes." + gatewayAPIGroup,
}

// ParseImagePullPolicy validates the operator image pull policy and returns it as a corev1.PullPolicy
func ParseImagePullPolicy(policy string) (corev1.PullPolicy, error) {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case strings.ToLower(string(corev1.PullAlways)):
		return corev1.PullAlways, nil
	case strings.ToLower(string(corev1.PullIfNotPresent)):
		return corev1.PullIfNotPresent, nil
	case strings.ToLower(string(corev1.PullNever)):
		return corev1.PullNever, nil
	default:
		return "", fmt.Errorf("invalid image pull policy %q: must be Always, IfNotPresent, or Never", policy)
	}
}

// setNested walks (and creates) a chain of map[string]any keys, then sets the
// leaf value at `path[len(path)-1]` to `value`. Mirrors apimachinery's nested
// helpers but works on `map[string]any` (Helm release values) instead of
// Unstructured objects.
func setNested(obj map[string]any, value any, path ...string) {
	m := obj
	for _, k := range path[:len(path)-1] {
		next, ok := m[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[k] = next
		}
		m = next
	}
	m[path[len(path)-1]] = value
}

// MirrorConfig points the install functions at a customer-controlled registry
// instead of the upstream defaults baked into wsm. When non-nil, every OCI
// chart reference and container image repository is rewritten to live under
// Host (using wsm's path conventions; see registry_mirror.go for the matching
// push targets). Populate the mirror with `wsm registry mirror --to <Host>`
// before installing.
type MirrorConfig struct {
	Host     string // hostname[:port] of the mirror, e.g. "local-registry:5000"
	Insecure bool   // plain HTTP / skip TLS verify; passed to Helm's OCI client
	CAFile   string // path to a PEM CA bundle to trust for an HTTPS mirror (self-signed / internal CA)
}

// InstallCertManager returns true only when this call created the Helm release.
// When skipIfPresent is true, installation is skipped if the cert-manager deployment already exists.
func InstallCertManager(ctx context.Context, enableGatewayAPI bool, skipIfPresent bool, mirror *MirrorConfig) (bool, error) {
	if skipIfPresent {
		deploymentExists, err := certManagerDeploymentExists(ctx)
		if err != nil {
			return false, err
		}
		if deploymentExists {
			return false, nil
		}
	}

	if err := CreateNamespace(ctx, certManagerNamespace); err != nil {
		return false, err
	}

	// Initialize Helm settings
	settings := cli.New()
	settings.SetNamespace(certManagerNamespace)
	settings.KubeContext = kubectl.GetContext()

	// Initialize action configuration
	actionConfig, err := initActionConfig(settings)
	if err != nil {
		return false, fmt.Errorf("failed to initialize action config: %w", err)
	}

	// Create registry client. Plain-HTTP / TLS-skip needed for self-hosted
	// mirrors that don't have a real cert (e.g. a local registry:2).
	plainHTTP := mirror != nil && mirror.Insecure
	registryClient, err := newRegistryClient(settings, "", "", mirrorCAFile(mirror), plainHTTP, plainHTTP)
	if err != nil {
		return false, fmt.Errorf("failed to create registry client: %w", err)
	}
	actionConfig.RegistryClient = registryClient

	// Check if release already exists
	releaseExists, err := checkReleaseExists(actionConfig, certManagerReleaseName)
	if err != nil {
		return false, fmt.Errorf("failed to check if release exists: %w", err)
	}
	if skipIfPresent && releaseExists {
		return false, fmt.Errorf("cert-manager release exists without its deployment, repair it or explicitly upgrade with --install-cert-manager=true")
	}

	chartRef := certManagerChartRef
	if mirror != nil {
		chartRef = "oci://" + mirror.Host + "/jetstack/charts/cert-manager"
	}

	releaseValues := map[string]interface{}{
		"crds": map[string]interface{}{
			"enabled": true,
		},
		"config": map[string]interface{}{
			"enableGatewayAPI": enableGatewayAPI,
		},
		"startupapicheck": map[string]interface{}{
			"enabled": false,
		},
	}

	if mirror != nil {
		// cert-manager v1.20 composes per-component image refs as
		// <imageRegistry>/<imageNamespace>/cert-manager-<component>:<tag>.
		// Setting both makes all 5 component images resolve to the mirror.
		releaseValues["imageRegistry"] = mirror.Host
		releaseValues["imageNamespace"] = "jetstack"
	}

	if releaseExists {
		// Create upgrade action
		upgradeClient := action.NewUpgrade(actionConfig)
		upgradeClient.Namespace = certManagerNamespace
		upgradeClient.Version = CertManagerVersion
		upgradeClient.WaitStrategy = "hookOnly"
		upgradeClient.ForceConflicts = true
		//upgradeClient.ResetValues = true

		// Get the chart
		cp, err := upgradeClient.LocateChart(chartRef, settings)
		if err != nil {
			return false, fmt.Errorf("failed to locate cert-manager chart: %w", err)
		}

		// Load the chart
		chartRequested, err := loader.Load(cp)
		if err != nil {
			return false, fmt.Errorf("failed to load cert-manager chart: %w", err)
		}

		// Run the upgrade
		_, err = upgradeClient.RunWithContext(ctx, certManagerReleaseName, chartRequested, releaseValues)
		if err != nil {
			return false, fmt.Errorf("failed to upgrade cert-manager: %w", err)
		}
	} else {
		// Create install action
		installClient := action.NewInstall(actionConfig)
		installClient.Namespace = certManagerNamespace
		installClient.ReleaseName = certManagerReleaseName
		installClient.Version = CertManagerVersion
		installClient.WaitStrategy = "hookOnly"

		// Get the chart
		cp, err := installClient.LocateChart(chartRef, settings)
		if err != nil {
			return false, fmt.Errorf("failed to locate cert-manager chart: %w", err)
		}

		// Load the chart
		chartRequested, err := loader.Load(cp)
		if err != nil {
			return false, fmt.Errorf("failed to load cert-manager chart: %w", err)
		}

		// Run the install
		_, err = installClient.RunWithContext(ctx, chartRequested, releaseValues)
		if err != nil {
			return false, fmt.Errorf("failed to install cert-manager: %w", err)
		}
	}

	return !releaseExists, nil
}

// WaitForCertManager waits for cert-manager to be ready
func WaitForCertManager(ctx context.Context, timeout time.Duration) error {
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return err
	}

	return wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		deploy, err := cs.AppsV1().Deployments(certManagerNamespace).Get(ctx, certManagerDeploymentName, metav1.GetOptions{})
		if err != nil {
			return false, nil
		}

		isAvailable := false
		for _, cond := range deploy.Status.Conditions {
			if cond.Type == "Available" && cond.Status == corev1.ConditionTrue {
				isAvailable = true
				break
			}
		}
		return isAvailable, nil
	})
}

func certManagerDeploymentExists(ctx context.Context) (bool, error) {
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return false, err
	}

	_, err = cs.AppsV1().Deployments(certManagerNamespace).Get(ctx, certManagerDeploymentName, metav1.GetOptions{})
	if err == nil {
		return true, nil
	}
	if errors.IsNotFound(err) {
		return false, nil
	}
	return false, fmt.Errorf("failed to check cert-manager deployment %q: %w", certManagerDeploymentName, err)
}

// DeleteCertManager deletes the cert-manager resources
// DeleteCertManager uninstalls the cert-manager Helm release. removed is false when
// there was no release to uninstall.
func DeleteCertManager(ctx context.Context) (removed bool, err error) {
	settings := cli.New()
	settings.SetNamespace(certManagerNamespace)
	settings.KubeContext = kubectl.GetContext()

	actionConfig, err := initActionConfig(settings)
	if err != nil {
		return false, fmt.Errorf("failed to initialize action config: %w", err)
	}

	uninstallClient := action.NewUninstall(actionConfig)
	uninstallClient.WaitStrategy = "hookOnly"
	uninstallClient.Timeout = 5 * time.Minute

	_, err = uninstallClient.Run(certManagerReleaseName)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return false, nil
		}
		return false, fmt.Errorf("failed to uninstall cert-manager: %w", err)
	}

	return true, nil
}

// NginxGatewayResult is what InstallNginxGateway found or did.
type NginxGatewayResult struct {
	Reused   bool
	WsmOwned bool
	Outdated bool
	Version  string
}

// InstallNginxGateway installs or upgrades nginx-gateway-fabric. With skipIfPresent
// it reuses any existing install. It never touches a release wsm didn't create.
func InstallNginxGateway(ctx context.Context, skipIfPresent bool, mirror *MirrorConfig, gatewayCRDURL string, skipGatewayCRDs bool) (NginxGatewayResult, error) {
	return InstallNginxGatewayWithKindPorts(ctx, skipIfPresent, mirror, gatewayCRDURL, skipGatewayCRDs, strings.HasPrefix(kubectl.GetContext(), "kind-"))
}

// InstallNginxGatewayWithKindPorts uses the caller's port decision while retaining
// the selected kubeconfig context for Helm and Kubernetes requests.
func InstallNginxGatewayWithKindPorts(ctx context.Context, skipIfPresent bool, mirror *MirrorConfig, gatewayCRDURL string, skipGatewayCRDs bool, kindPorts bool) (NginxGatewayResult, error) {
	existing, err := findNginxGateway(ctx)
	if err != nil {
		return NginxGatewayResult{}, err
	}
	if existing != nil {
		version := nginxGatewayImageTag(existing)
		if skipIfPresent {
			return NginxGatewayResult{Reused: true, WsmOwned: isWsmNginxGateway(existing), Outdated: versionOlder(version, NginxGatewayVersion), Version: version}, nil
		}
		if !isWsmNginxGateway(existing) {
			return NginxGatewayResult{}, fmt.Errorf("nginx-gateway-fabric %s is installed as Helm release %q in namespace %q, which wsm did not install, so wsm won't touch it; see docs/operations/managing.md#upgrade-nginx-gateway-fabric",
				version, existing.Labels[instanceLabel], existing.Namespace)
		}
	}
	return NginxGatewayResult{WsmOwned: true}, installOrUpgradeNginxGateway(ctx, mirror, gatewayCRDURL, skipGatewayCRDs, kindPorts)
}

func installOrUpgradeNginxGateway(ctx context.Context, mirror *MirrorConfig, gatewayCRDURL string, skipGatewayCRDs, kindPorts bool) error {
	if err := checkNginxGatewayKubeVersion(); err != nil {
		return err
	}
	if err := ensureGatewayApiCRDs(ctx, gatewayCRDURL, skipGatewayCRDs); err != nil {
		return err
	}

	if err := CreateNamespace(ctx, nginxGatewayNamespace); err != nil {
		return err
	}

	// Initialize Helm settings
	settings := cli.New()
	settings.SetNamespace(nginxGatewayNamespace)
	settings.KubeContext = kubectl.GetContext()

	// Initialize action configuration
	actionConfig, err := initActionConfig(settings)
	if err != nil {
		return fmt.Errorf("failed to initialize action config: %w", err)
	}

	// Create registry client. Plain-HTTP / TLS-skip needed for self-hosted
	// mirrors that don't have a real cert (e.g. a local registry:2).
	plainHTTP := mirror != nil && mirror.Insecure
	registryClient, err := newRegistryClient(settings, "", "", mirrorCAFile(mirror), plainHTTP, plainHTTP)
	if err != nil {
		return fmt.Errorf("failed to create registry client: %w", err)
	}
	actionConfig.RegistryClient = registryClient

	// Check if release already exists
	releaseExists, err := checkReleaseExists(actionConfig, nginxGatewayReleaseName)
	if err != nil {
		return fmt.Errorf("failed to check if release exists: %w", err)
	}

	chartRef := nginxGatewayChartRef
	if mirror != nil {
		chartRef = "oci://" + mirror.Host + "/nginx/charts/nginx-gateway-fabric"
	}

	releaseValues := map[string]any{}

	if kindPorts {
		releaseValues["nginx"] = map[string]any{
			"service": map[string]any{
				"type": "NodePort",
				"nodePorts": []map[string]any{
					{"port": kind.HTTPNodePort, "listenerPort": kind.HTTPListenerPort},
					{"port": kind.HTTPSNodePort, "listenerPort": kind.HTTPSListenerPort},
				},
			},
		}
	}

	if mirror != nil {
		// nginx-gateway-fabric has no global imageRegistry — each component
		// repository is set independently. Merge with any existing nginx.*
		// values (the Kind NodePort block above).
		setNested(releaseValues, mirror.Host+"/nginx/nginx-gateway-fabric", "nginxGateway", "image", "repository")
		setNested(releaseValues, mirror.Host+"/nginx/nginx-gateway-fabric/nginx", "nginx", "image", "repository")
	}

	if releaseExists {
		// Create upgrade action
		upgradeClient := action.NewUpgrade(actionConfig)
		upgradeClient.Namespace = nginxGatewayNamespace
		upgradeClient.Version = NginxGatewayVersion
		upgradeClient.WaitStrategy = "hookOnly"
		upgradeClient.Timeout = 5 * time.Minute
		upgradeClient.ForceConflicts = true
		upgradeClient.SkipSchemaValidation = true

		// Get the chart
		cp, err := upgradeClient.LocateChart(chartRef, settings)
		if err != nil {
			return fmt.Errorf("failed to locate nginx-gateway chart: %w", err)
		}

		// Load the chart
		chartRequested, err := loader.Load(cp)
		if err != nil {
			return fmt.Errorf("failed to load nginx-gateway chart: %w", err)
		}

		// Helm doesn't upgrade crds/, so apply them first.
		if err := applyChartCRDs(ctx, chartRequested); err != nil {
			return fmt.Errorf("failed to upgrade nginx-gateway CRDs: %w", err)
		}

		// Run the upgrade
		_, err = upgradeClient.RunWithContext(ctx, nginxGatewayReleaseName, chartRequested, releaseValues)
		if err != nil {
			return fmt.Errorf("failed to upgrade nginx-gateway: %w", err)
		}
	} else {
		// Create install action
		installClient := action.NewInstall(actionConfig)
		installClient.Namespace = nginxGatewayNamespace
		installClient.ReleaseName = nginxGatewayReleaseName
		installClient.Version = NginxGatewayVersion
		installClient.WaitStrategy = "hookOnly"
		installClient.Timeout = 5 * time.Minute
		installClient.ForceConflicts = true
		installClient.SkipSchemaValidation = true

		// Get the chart
		cp, err := installClient.LocateChart(chartRef, settings)
		if err != nil {
			return fmt.Errorf("failed to locate nginx-gateway chart: %w", err)
		}

		// Load the chart
		chartRequested, err := loader.Load(cp)
		if err != nil {
			return fmt.Errorf("failed to load nginx-gateway chart: %w", err)
		}

		// Run the install
		_, err = installClient.RunWithContext(ctx, chartRequested, releaseValues)
		if err != nil {
			return fmt.Errorf("failed to install nginx-gateway: %w", err)
		}
	}

	return nil
}

// WaitForNginxGateway waits for nginx-gateway-fabric to be ready
func WaitForNginxGateway(ctx context.Context, timeout time.Duration) error {
	return wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		deploy, err := findNginxGateway(ctx)
		if err != nil || deploy == nil {
			return false, nil
		}

		isAvailable := false
		for _, cond := range deploy.Status.Conditions {
			if cond.Type == "Available" && cond.Status == corev1.ConditionTrue {
				isAvailable = true
				break
			}
		}
		return isAvailable, nil
	})
}

func nginxGatewayImageTag(deploy *k8sappsv1.Deployment) string {
	for _, c := range deploy.Spec.Template.Spec.Containers {
		if c.Name == "nginx-gateway" {
			return imageTag(c.Image)
		}
	}
	return ""
}

// imageTag returns an image's tag, ignoring any digest.
func imageTag(image string) string {
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		return image[i+1:]
	}
	return ""
}

// versionOlder reports have < want; false if either isn't semver.
func versionOlder(have, want string) bool {
	h, err := semver.NewVersion(have)
	if err != nil {
		return false
	}
	w, err := semver.NewVersion(want)
	if err != nil {
		return false
	}
	return h.LessThan(w)
}

// findNginxGateway finds the control plane in any namespace, preferring wsm's release.
func findNginxGateway(ctx context.Context) (*k8sappsv1.Deployment, error) {
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return nil, err
	}
	deploy, err := cs.AppsV1().Deployments(nginxGatewayNamespace).Get(ctx, nginxGatewayDeploymentName, metav1.GetOptions{})
	if err == nil && isWsmNginxGateway(deploy) {
		return deploy, nil
	}
	if err != nil && !errors.IsNotFound(err) {
		return nil, fmt.Errorf("failed to get nginx-gateway deployment: %w", err)
	}
	list, err := cs.AppsV1().Deployments(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=nginx-gateway-fabric"})
	if err != nil {
		return nil, fmt.Errorf("failed to list nginx-gateway-fabric deployments: %w", err)
	}
	if len(list.Items) == 0 {
		return nil, nil
	}
	for i := range list.Items {
		if isWsmNginxGateway(&list.Items[i]) {
			return &list.Items[i], nil
		}
	}
	return &list.Items[0], nil
}

func isWsmNginxGateway(deploy *k8sappsv1.Deployment) bool {
	return deploy.Namespace == nginxGatewayNamespace && deploy.Labels[instanceLabel] == nginxGatewayReleaseName
}

// KindGatewayPort verifies the installed nginx mapping before changing a listener.
// Helm decodes stored numeric values as JSON numbers.
func KindGatewayPort(ctx context.Context, namespace, name string, listener, node int) (bool, error) {
	owned, err := kubectl.HasDeploymentMarker(ctx, "default", "kind-cluster")
	if err != nil && !errors.IsForbidden(err) {
		return false, err
	}
	if !owned {
		fmt.Fprintln(os.Stderr, "Warning: kind-cluster ownership is missing or unreadable. WSM will not map ports. Check your cluster port mappings and configure Gateway listeners explicitly if needed.")
		return false, nil
	}
	settings := cli.New()
	settings.SetNamespace(nginxGatewayNamespace)
	settings.KubeContext = kubectl.GetContext()
	cfg, err := initActionConfig(settings)
	if err != nil {
		return false, err
	}
	rel, err := action.NewGet(cfg).Run(nginxGatewayReleaseName)
	if err != nil {
		fmt.Println("Warning: cannot verify the Kind nginx release, leaving the Gateway listener unchanged")
		return false, nil
	}
	release, ok := rel.(*v1.Release)
	if !ok || !hasKindMapping(release.Config, listener, node) {
		return false, nil
	}
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return false, err
	}
	services, err := cs.CoreV1().Services(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, fmt.Errorf("check Kind Gateway node port: %w", err)
	}
	for i := range services.Items {
		svc := &services.Items[i]
		reserved := int(svc.Spec.HealthCheckNodePort) == node || slices.ContainsFunc(svc.Spec.Ports, func(p corev1.ServicePort) bool { return int(p.NodePort) == node })
		if !reserved {
			continue
		}
		if svc.Namespace == namespace {
			owner := metav1.GetControllerOf(svc)
			if owner != nil && owner.Kind == "Gateway" && owner.Name == name+"-gateway" {
				_, dyn, err := kubectl.GetDynamicClientset()
				if err != nil {
					return false, err
				}
				gvr := schema.GroupVersionResource{Group: gatewayAPIGroup, Version: "v1", Resource: "gateways"}
				gateway, err := dyn.Resource(gvr).Namespace(namespace).Get(ctx, owner.Name, metav1.GetOptions{})
				if err != nil {
					return false, err
				}
				cr, err := GetCR(ctx, name, namespace)
				if err != nil {
					return false, err
				}
				if gateway.GetUID() == owner.UID && ownedGateway(gateway.GetOwnerReferences(), cr.Name, cr.UID) {
					continue
				}
			}
		}
		return false, fmt.Errorf("node port %d is already used by %s/%s on Kind, use an existing Gateway or disable automatic routing with --gateway-class=''", node, svc.Namespace, svc.Name)
	}
	return true, nil
}

// The Operator uses SetOwnerReference, not a controller reference, on Gateways.
func ownedGateway(owners []metav1.OwnerReference, name string, uid types.UID) bool {
	for _, owner := range owners {
		if uid != "" && owner.UID == uid && owner.Kind == "WeightsAndBiases" && owner.Name == name && owner.APIVersion == "apps.wandb.com/v2" {
			return true
		}
	}
	return false
}

func hasKindMapping(values map[string]any, listener, node int) bool {
	if t, _ := nestedValue(values, "nginx", "service", "type"); t != "NodePort" {
		return false
	}
	raw, _ := nestedValue(values, "nginx", "service", "nodePorts")
	ports, _ := raw.([]any)
	for _, item := range ports {
		port, ok := item.(map[string]any)
		if ok && fmt.Sprint(port["listenerPort"]) == fmt.Sprint(listener) && fmt.Sprint(port["port"]) == fmt.Sprint(node) {
			return true
		}
	}
	return false
}

// DeleteNginxGateway uninstalls the nginx-gateway-fabric Helm release. removed is false
// when there was no release to uninstall.
func DeleteNginxGateway(ctx context.Context) (removed bool, err error) {
	settings := cli.New()
	settings.SetNamespace(nginxGatewayNamespace)
	settings.KubeContext = kubectl.GetContext()

	actionConfig, err := initActionConfig(settings)
	if err != nil {
		return false, fmt.Errorf("failed to initialize action config: %w", err)
	}

	uninstallClient := action.NewUninstall(actionConfig)
	uninstallClient.WaitStrategy = "hookOnly"
	uninstallClient.Timeout = 5 * time.Minute

	_, err = uninstallClient.Run(nginxGatewayReleaseName)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return false, nil
		}
		return false, fmt.Errorf("failed to uninstall nginx-gateway: %w", err)
	}

	return true, nil
}

// gatewayApiCRDsExist checks if Gateway API CRDs exist in the cluster
func gatewayApiCRDsExist() (bool, error) {
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return false, err
	}

	// Query only the Gateway API group-version(s) directly instead of doing a
	// full server discovery. ServerGroupsAndResources enumerates *every* API
	// group and fails hard when any aggregated API is unavailable — e.g. a
	// stale metrics.k8s.io from a broken or absent metrics-server, a common
	// condition on real clusters. A targeted lookup is immune to unrelated
	// broken API groups.
	found := map[string]bool{}
	for _, gv := range []string{"gateway.networking.k8s.io/v1", "gateway.networking.k8s.io/v1alpha2"} {
		list, err := cs.Discovery().ServerResourcesForGroupVersion(gv)
		if err != nil {
			if errors.IsNotFound(err) {
				continue // this version isn't served; try the next
			}
			return false, err
		}
		for _, resource := range list.APIResources {
			found[resource.Name] = true
		}
	}

	return found["gateways"] && found["httproutes"] && found["grpcroutes"], nil
}

// ensureGatewayApiCRDs installs or upgrades the Gateway API CRDs to GatewayAPIVersion.
func ensureGatewayApiCRDs(ctx context.Context, gatewayCRDURL string, skipGatewayCRDs bool) error {
	exists, err := gatewayApiCRDsExist()
	if err != nil {
		return fmt.Errorf("failed to check if gateway api crds exist: %w", err)
	}
	cfg, err := kubectl.GetConfig()
	if err != nil {
		return err
	}
	crdClient, err := metadata.NewForConfig(cfg)
	if err != nil {
		return err
	}
	crds := crdClient.Resource(schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"})

	var installed string
	if exists {
		gateway, err := crds.Get(ctx, "gateways."+gatewayAPIGroup, metav1.GetOptions{})
		if err != nil && !errors.IsNotFound(err) {
			return fmt.Errorf("failed to read installed gateway api version: %w", err)
		}
		if gateway != nil {
			installed = gateway.GetAnnotations()[gatewayAPIBundleVersionAnnotation]
		}
		if installed == "" {
			fmt.Printf("\n  ! Gateway API CRDs have no %s annotation, so wsm can't confirm they are %s or later as nginx-gateway-fabric %s requires; leaving them unchanged.\n", gatewayAPIBundleVersionAnnotation, GatewayAPIVersion, NginxGatewayVersion)
		}
	}
	apply, err := gatewayCRDAction(exists, installed, skipGatewayCRDs)
	if err != nil || !apply {
		return err
	}

	// Check the installed CRDs before downloading, so an offline cluster still gets these errors.
	for _, name := range gatewayAPIStandardCRDs {
		if err := checkGatewayApiCRD(ctx, crds, name); err != nil {
			return err
		}
	}

	crdURL := gatewayCRDURL
	if crdURL == "" {
		crdURL = gatewayApiCRDURL
	}
	bundle, names, err := fetchGatewayApiBundle(crdURL)
	if err != nil {
		return err
	}
	for _, name := range names {
		if !slices.Contains(gatewayAPIStandardCRDs, name) {
			if err := checkGatewayApiCRD(ctx, crds, name); err != nil {
				return err
			}
		}
	}
	if err := kubectl.ApplyYAMLForce(ctx, bundle); err != nil {
		return fmt.Errorf("failed to apply Gateway API CRDs: %w", err)
	}
	return nil
}

// gatewayCRDAction decides whether to apply the Gateway API CRDs.
func gatewayCRDAction(exists bool, installed string, skipGatewayCRDs bool) (apply bool, err error) {
	if !exists {
		if skipGatewayCRDs {
			return false, fmt.Errorf("gateway API CRDs are missing or incomplete and --skip-gateway-api-crds was set; apply the %s CRDs first (kubectl apply --server-side -f <gateway-api standard-install.yaml>)", GatewayAPIVersion)
		}
		return true, nil
	}
	if installed == "" || !versionOlder(installed, GatewayAPIVersion) {
		return false, nil
	}
	if skipGatewayCRDs {
		return false, fmt.Errorf("gateway API CRDs are %s but nginx-gateway-fabric %s requires %s, and --skip-gateway-api-crds was set; apply the %s CRDs first (kubectl apply --server-side -f <gateway-api standard-install.yaml>)", installed, NginxGatewayVersion, GatewayAPIVersion, GatewayAPIVersion)
	}
	return true, nil
}

// checkGatewayApiCRD refuses an installed CRD from another channel or managed by another tool.
func checkGatewayApiCRD(ctx context.Context, crds metadata.ResourceInterface, name string) error {
	crd, err := crds.Get(ctx, name, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to read gateway API CRD %s: %w", name, err)
	}
	if channel := crd.GetAnnotations()[gatewayAPIChannelAnnotation]; channel != "" && channel != "standard" {
		return fmt.Errorf("gateway API CRD %s is from the %s channel but nginx-gateway-fabric %s requires %s; upgrade the CRDs from the same channel first, then rerun", name, channel, NginxGatewayVersion, GatewayAPIVersion)
	}
	if owner := gatewayApiCRDOwner(crd); owner != "" {
		return fmt.Errorf("gateway API CRD %s is managed by %s, so wsm won't overwrite it; install the %s CRDs through that tool, then rerun", name, owner, GatewayAPIVersion)
	}
	return nil
}

// fetchGatewayApiBundle downloads a Gateway API bundle and returns it with its CRD
// names. It must hold every standard CRD, each at GatewayAPIVersion or later.
func fetchGatewayApiBundle(crdURL string) ([]byte, []string, error) {
	resp, err := http.Get(crdURL)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to fetch Gateway API CRDs: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("failed to fetch Gateway API CRDs: status %s", resp.Status)
	}

	yamlContent, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read Gateway API CRDs: %w", err)
	}

	var names []string
	decoder := k8syaml.NewYAMLOrJSONDecoder(bytes.NewReader(yamlContent), 4096)
	for {
		obj := &unstructured.Unstructured{}
		if err := decoder.Decode(obj); err == io.EOF {
			break
		} else if err != nil {
			return nil, nil, fmt.Errorf("failed to decode Gateway API CRDs from %s: %w", crdURL, err)
		}
		if obj.GetKind() != "CustomResourceDefinition" {
			continue
		}
		annotations := obj.GetAnnotations()
		version, channel := annotations[gatewayAPIBundleVersionAnnotation], annotations[gatewayAPIChannelAnnotation]
		if version == "" || versionOlder(version, GatewayAPIVersion) || channel != "standard" {
			return nil, nil, fmt.Errorf("%s serves Gateway API CRDs %q from channel %q, but nginx-gateway-fabric %s requires %s from the standard channel", crdURL, version, channel, NginxGatewayVersion, GatewayAPIVersion)
		}
		names = append(names, obj.GetName())
	}
	for _, name := range gatewayAPIStandardCRDs {
		if !slices.Contains(names, name) {
			return nil, nil, fmt.Errorf("%s is missing the %s CRD, so it isn't the full %s standard bundle", crdURL, name, GatewayAPIVersion)
		}
	}
	return yamlContent, names, nil
}

// GatewayClassAccepted reports whether the named GatewayClass exists and a
// controller has accepted it.
func GatewayClassAccepted(ctx context.Context, name string) (bool, error) {
	_, dyn, err := kubectl.GetDynamicClientset()
	if err != nil {
		return false, err
	}
	gvr := schema.GroupVersionResource{Group: gatewayAPIGroup, Version: "v1", Resource: "gatewayclasses"}
	class, err := dyn.Resource(gvr).Get(ctx, name, metav1.GetOptions{})
	if errors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	conditions, _, _ := unstructured.NestedSlice(class.Object, "status", "conditions")
	for _, c := range conditions {
		if cond, ok := c.(map[string]any); ok && cond["type"] == "Accepted" && cond["status"] == "True" {
			return true, nil
		}
	}
	return false, nil
}

func checkNginxGatewayKubeVersion() error {
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return err
	}
	info, err := cs.Discovery().ServerVersion()
	if err != nil {
		return fmt.Errorf("failed to read Kubernetes version: %w", err)
	}
	v, err := semver.NewVersion(info.GitVersion)
	if err != nil {
		return nil
	}
	// Drop pre-release/build suffixes such as -eks-1234 so they don't count as older.
	if versionOlder(fmt.Sprintf("%d.%d.%d", v.Major(), v.Minor(), v.Patch()), nginxGatewayMinKubeVersion) {
		return fmt.Errorf("nginx-gateway-fabric %s requires Kubernetes %s or later, but the cluster runs %s", NginxGatewayVersion, nginxGatewayMinKubeVersion, info.GitVersion)
	}
	return nil
}

// gatewayApiCRDOwner names an addon or non-wsm/kubectl manager of the CRD, or "".
func gatewayApiCRDOwner(crd metav1.Object) string {
	// The addon manager applies via kubectl, so only its label gives it away.
	if _, ok := crd.GetLabels()[addonManagerModeKey]; ok {
		return "the cluster addon manager (" + addonManagerModeKey + ")"
	}
	for _, field := range crd.GetManagedFields() {
		if field.Subresource != "" || field.Manager == "wsm" || field.Manager == "before-first-apply" || strings.HasPrefix(field.Manager, "kubectl") {
			continue
		}
		return fmt.Sprintf("field manager %q", field.Manager)
	}
	return ""
}

// applyChartCRDs force-applies a chart's crds/.
func applyChartCRDs(ctx context.Context, ch chart.Charter) error {
	c, ok := ch.(*chartv2.Chart)
	if !ok {
		return fmt.Errorf("unsupported chart type %T", ch)
	}
	for _, crd := range c.CRDObjects() {
		if err := kubectl.ApplyYAMLForce(ctx, crd.File.Data); err != nil {
			return fmt.Errorf("%s: %w", crd.Name, err)
		}
	}
	return nil
}

// mergeValues shallow-merges add into releaseValues[key], creating it if absent.
func mergeValues(releaseValues map[string]interface{}, key string, add map[string]interface{}) {
	existing, ok := releaseValues[key].(map[string]interface{})
	if !ok {
		existing = map[string]interface{}{}
		releaseValues[key] = existing
	}
	for k, v := range add {
		existing[k] = v
	}
}

// mergeDeep merges add into dst, recursing into maps both sides hold.
func mergeDeep(dst, add map[string]any) {
	for k, v := range add {
		addMap, ok := v.(map[string]any)
		dstMap, dstOK := dst[k].(map[string]any)
		if ok && dstOK {
			mergeDeep(dstMap, addMap)
			continue
		}
		dst[k] = v
	}
}

// applyOpenShiftValues mirrors the operator's profiles/openshift.yaml so the
// operator and bundled managed-service pods deploy cleanly on OpenShift.
func applyOpenShiftValues(releaseValues map[string]interface{}) {
	nullSC := map[string]interface{}{
		"runAsUser":           nil,
		"runAsGroup":          nil,
		"fsGroup":             nil,
		"fsGroupChangePolicy": nil,
	}
	releaseValues["openshift"] = map[string]interface{}{"enabled": true}
	mergeValues(releaseValues, "wandb-operator", map[string]interface{}{
		"podSecurityContext": nullSC,
	})
	setNested(releaseValues, map[string]any{"value": "true"}, "wandb-operator", "containers", "operator", "env", "OPENSHIFT")
	mergeValues(releaseValues, "redis-operator", map[string]interface{}{"podSecurityContext": nullSC})
	mergeValues(releaseValues, "altinity-clickhouse-operator", map[string]interface{}{"podSecurityContext": nullSC})
	mergeValues(releaseValues, "seaweedfs-operator", map[string]interface{}{"podSecurityContext": map[string]interface{}{
		"runAsUser":  nil,
		"runAsGroup": nil,
		"fsGroup":    nil,
	}})
	mergeValues(releaseValues, "moco", map[string]interface{}{"extraArgs": []interface{}{"--disable-default-security-context"}})
	mergeValues(releaseValues, "grafana-operator", map[string]interface{}{"isOpenShift": true})
	mergeValues(releaseValues, "telemetry", map[string]any{"logAgent": map[string]interface{}{"enabled": false}})
}

// OpenShiftConfig reports how OpenShift mode is configured on the operator release.
type OpenShiftConfig struct {
	Enabled           bool     // openshift.enabled on the operator release
	OperatorEnvSet    bool     // OPENSHIFT=true env on the operator container
	AdjustedOperators []string // managed-service operators whose fixed IDs were nulled
}

// GetOperatorOpenShiftConfig reads the installed operator release and reports its
// OpenShift settings. Returns nil when the operator is not installed in namespace.
func GetOperatorOpenShiftConfig(namespace string) (*OpenShiftConfig, error) {
	const releaseName = "wandb-operator"

	settings := cli.New()
	settings.SetNamespace(namespace)
	settings.KubeContext = kubectl.GetContext()

	actionConfig, err := initActionConfig(settings)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize action config: %w", err)
	}

	exists, err := checkReleaseExists(actionConfig, releaseName)
	if err != nil {
		return nil, fmt.Errorf("failed to check operator release: %w", err)
	}
	if !exists {
		return nil, nil
	}

	rel, err := action.NewGet(actionConfig).Run(releaseName)
	if err != nil {
		return nil, fmt.Errorf("failed to read operator release %q: %w", releaseName, err)
	}
	release, ok := rel.(*v1.Release)
	if !ok {
		return nil, fmt.Errorf("unexpected release type for %q", releaseName)
	}

	return openShiftConfigFromValues(release.Config), nil
}

// openShiftConfigFromValues mirrors applyOpenShiftValues in reverse: it inspects the
// operator release values for the OpenShift settings that flag writes.
func openShiftConfigFromValues(values map[string]interface{}) *OpenShiftConfig {
	cfg := &OpenShiftConfig{}
	if v, ok := nestedValue(values, "openshift", "enabled"); ok {
		cfg.Enabled, _ = v.(bool)
	}
	if v, ok := nestedValue(values, "wandb-operator", "containers", "operator", "env", "OPENSHIFT", "value"); ok {
		s, _ := v.(string)
		cfg.OperatorEnvSet = s == "true"
	}
	scFields := []string{"runAsUser", "runAsGroup", "fsGroup", "fsGroupChangePolicy"}
	adjustments := []struct {
		name   string
		fields []string
	}{
		{"wandb-operator", scFields},
		{"redis-operator", scFields},
		{"altinity-clickhouse-operator", scFields},
		{"seaweedfs-operator", []string{"runAsUser", "runAsGroup", "fsGroup"}},
	}
	for _, adj := range adjustments {
		if podSecurityContextNulled(values, adj.name, adj.fields) {
			cfg.AdjustedOperators = append(cfg.AdjustedOperators, adj.name)
		}
	}
	if v, ok := nestedValue(values, "moco", "extraArgs"); ok {
		if args, ok := v.([]interface{}); ok {
			for _, a := range args {
				if s, _ := a.(string); s == "--disable-default-security-context" {
					cfg.AdjustedOperators = append(cfg.AdjustedOperators, "moco")
				}
			}
		}
	}
	return cfg
}

// podSecurityContextNulled reports whether every named field under the operator's
// podSecurityContext exists and is nil — the signature applyOpenShiftValues writes.
func podSecurityContextNulled(values map[string]interface{}, operator string, fields []string) bool {
	for _, f := range fields {
		if v, ok := nestedValue(values, operator, "podSecurityContext", f); !ok || v != nil {
			return false
		}
	}
	return true
}

// nestedValue walks a chain of string keys through nested value maps.
func nestedValue(values map[string]interface{}, keys ...string) (interface{}, bool) {
	var cur interface{} = values
	for _, k := range keys {
		m, ok := cur.(map[string]interface{})
		if !ok {
			return nil, false
		}
		if cur, ok = m[k]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// NormalizeVersion strips a leading "v" (e.g. v2.0.0-beta.4 -> 2.0.0-beta.4) so
// a semver-tagged input matches the unprefixed OCI chart and server-manifest tags.
func NormalizeVersion(version string) string {
	if len(version) > 1 && version[0] == 'v' && version[1] >= '0' && version[1] <= '9' {
		return version[1:]
	}
	return version
}

// Keep user overrides, but never copy the previous controller version or
// generated telemetry dependency toggles onto a new chart.
func preserveOperatorValues(values, previous map[string]any, changed func(string) bool) {
	if previous == nil {
		return
	}
	keep := func(path ...string) {
		if old, ok := nestedValue(previous, path...); ok {
			setNested(values, old, path...)
		}
	}
	if !changed("operator-image-pull-policy") {
		keep("wandb-operator", "image", "pullPolicy")
	}
	if !changed("image-pull-secret") {
		keep("global", "imagePullSecrets")
		keep("grafana-operator", "imagePullSecrets")
		keep("wandb-operator", "imagePullSecrets")
	}
	if !changed("registry-ca-file") {
		keep("wandb-operator", "caCerts")
	}
	if !changed("mirror-registry") {
		keep("wandb-operator", "image", "repository")
		keep("global", "image", "registry")
		keep("grafana-operator", "global", "imageRegistry")
		keep("moco", "image", "repository")
		keep("moco", "agent", "image", "repository")
		keep("moco", "fluentbit", "image", "repository")
		keep("moco", "mysqldExporter", "image", "repository")
		keep("redis-operator", "redisOperator", "imageName")
		keep("seaweedfs-operator", "image", "registry")
		keep("seaweedfs-operator", "image", "repository")
		keep("altinity-clickhouse-operator", "operator", "image", "registry")
		keep("altinity-clickhouse-operator", "metrics", "image", "registry")
		keep("altinity-clickhouse-operator", "crdHook", "image", "repository")
		keep("victoria-metrics-operator", "crds", "upgrade", "kubectl", "image", "registry")
		keep("victoria-metrics-operator", "crds", "upgrade", "kubectl", "image", "repository")
	}
	oldEnv, _ := nestedValue(previous, "wandb-operator", "containers", "operator", "env")
	env, _ := oldEnv.(map[string]any)
	for name, v := range env {
		switch name {
		case "OPERATOR_IMAGE":
			continue
		case "OPENSHIFT":
			if changed("openshift") {
				continue
			}
		case "WATCHTOWER_ENABLE_SECRET_WRITES":
			if changed("watchtower-enable-secret-writes") {
				continue
			}
		case "WATCHTOWER_ENABLE_DB_ADMIN":
			if changed("watchtower-enable-db-admin") {
				continue
			}
		}
		setNested(values, v, "wandb-operator", "containers", "operator", "env", name)
	}
	old, _ := previous["telemetry"].(map[string]any)
	t, ok := values["telemetry"].(map[string]any)
	if !ok || old == nil {
		return
	}
	for _, field := range []string{"retentionPeriod", "otlpGateway", "alerting"} {
		if v, set := old[field]; set {
			t[field] = v
		}
	}
	scrape, _ := old["scrape"].(map[string]any)
	for key, v := range scrape {
		if key != "kubeStateMetrics" {
			setNested(t, v, "scrape", key)
		}
	}
	if t["mode"] == telemetry.ModeForward && telemetry.ParseValues(old).ForwardEndpoint == telemetry.ParseValues(t).ForwardEndpoint {
		if tls, ok := nestedValue(old, "forwarding", "otlp", "tls"); ok {
			setNested(t, tls, "forwarding", "otlp", "tls")
		}
	}
	logAgent, _ := old["logAgent"].(map[string]any)
	for key, v := range logAgent {
		if key == "enabled" && (old["mode"] == telemetry.ModeOff || changed("openshift") || t["mode"] == telemetry.ModeOff) {
			continue
		}
		if _, set := nestedValue(t, "logAgent", key); !set {
			setNested(t, v, "logAgent", key)
		}
	}
}

// Keep forwarding active while adding the Grafana definitions for full mode.
// Use the target chart's image, credentials and grants for both upgrades.
func forwardPrepValues(target, installed map[string]any) map[string]any {
	prep := maps.Clone(target)
	t := maps.Clone(target["telemetry"].(map[string]any))
	t["mode"] = telemetry.ModeForward
	t["forwarding"] = installed["forwarding"]
	if scrape, ok := t["scrape"].(map[string]any); ok {
		scrape = maps.Clone(scrape)
		delete(scrape, "kubeStateMetrics")
		t["scrape"] = scrape
	}
	prep["telemetry"] = t
	grafana := maps.Clone(target["grafana-operator"].(map[string]any))
	grafana["enabled"] = false
	prep["grafana-operator"] = grafana
	return prep
}

func validateOperatorChart(ctx context.Context, archive []byte, namespace, kubeVersion string, values map[string]any, upgrade bool, namespaces []string) ([]string, error) {
	ch, err := loader.LoadArchive(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	version, err := common.ParseKubeVersion(kubeVersion)
	if err != nil {
		return nil, err
	}
	// Client dry runs replace the Helm client's storage and Kubernetes client.
	// Keep the deployment client separate.
	settings := cli.New()
	settings.SetNamespace(namespace)
	settings.KubeContext = kubectl.GetContext()
	cfg, err := initActionConfig(settings)
	if err != nil {
		return nil, err
	}
	render := action.NewInstall(cfg)
	render.DryRunStrategy = action.DryRunClient
	render.Namespace = namespace
	render.ReleaseName = "wandb-operator"
	render.KubeVersion = version
	render.IsUpgrade = upgrade
	result, err := render.RunWithContext(ctx, ch, values)
	if err != nil {
		return nil, err
	}
	rel, ok := result.(*v1.Release)
	if !ok {
		return nil, fmt.Errorf("unexpected rendered operator release type %T", result)
	}
	return checkInstanceOwnership(rel, namespaces)
}

// DeployOperator retains the public chart-only API for callers supplying all
// settings. PrepareOperator pins cleanup to the installed telemetry namespace.
// The CLI handles shared services and their ownership markers separately.
func DeployOperator(
	ctx context.Context,
	namespace string,
	chartVersion string,
	mirror *MirrorConfig,
	telemetryConfig telemetry.Config,
	wandbNamespace string,
	openshift bool,
	watchtowerEnableSecretWrites bool,
	watchtowerEnableDBAdmin bool,
	installTimeout time.Duration,
	imagePullPolicy corev1.PullPolicy,
	imagePullSecrets []string,
) error {
	release, err := InstalledOperatorRelease(namespace)
	if err != nil {
		return err
	}
	options := OperatorOptions{
		Namespace:                    namespace,
		ChartVersion:                 chartVersion,
		Mirror:                       mirror,
		Telemetry:                    telemetryConfig,
		TelemetryNamespace:           wandbNamespace,
		OpenShift:                    openshift,
		WatchtowerEnableSecretWrites: watchtowerEnableSecretWrites,
		WatchtowerEnableDBAdmin:      watchtowerEnableDBAdmin,
		InstallTimeout:               installTimeout,
		ImagePullPolicy:              imagePullPolicy,
		ImagePullSecrets:             imagePullSecrets,
	}
	prepared, err := PrepareOperator(ctx, options, release, func(string) bool { return true })
	if err != nil {
		return err
	}
	return prepared.Install(ctx)
}

// OperatorOptions contains the chart settings for a single deployment.
type OperatorOptions struct {
	Namespace                    string
	ChartVersion                 string
	Mirror                       *MirrorConfig
	Telemetry                    telemetry.Config
	TelemetryNamespace           string
	OpenShift                    bool
	WatchtowerEnableSecretWrites bool
	WatchtowerEnableDBAdmin      bool
	InstallTimeout               time.Duration
	ImagePullPolicy              corev1.PullPolicy
	ImagePullSecrets             []string
}

// PreparedOperator keeps the validated chart and values for both Helm phases.
type PreparedOperator struct {
	actionConfig       *action.Configuration
	namespace          string
	chartVersion       string
	timeout            time.Duration
	archive            []byte
	values             map[string]any
	prepValues         map[string]any
	upgrade            bool
	previousMode       string
	mode               string
	telemetryNamespace string
}

// PrepareOperator validates both Helm phases without modifying the cluster.
func PrepareOperator(ctx context.Context, opts OperatorOptions, release *v1.Release, changed func(string) bool) (*PreparedOperator, error) {
	var previous map[string]any
	var namespaces []string
	if release != nil {
		previous = release.Config
		var err error
		// Helm prunes the old manifest. Past hooks are execution history and
		// only hooks in the proposed chart will run on this upgrade.
		namespaces, err = operatorNamespaces(release.Manifest)
		if err != nil {
			return nil, err
		}
	}
	if !changed("mirror-registry") && opts.Mirror == nil {
		host, _ := nestedValue(previous, "seaweedfs-operator", "image", "registry")
		repo, _ := nestedValue(previous, "wandb-operator", "image", "repository")
		if registry, ok := host.(string); ok && registry != "" && repo == registry+"/wandb/operator" {
			return nil, fmt.Errorf("repeat --mirror-registry for this mirrored installation before upgrading")
		}
	}

	installed, _ := previous["telemetry"].(map[string]any)
	existingTelemetryMode := telemetry.ParseValues(installed).Mode
	if existingTelemetryMode != telemetry.ModeOff {
		ns, present := installed["namespace"].(string)
		if !present {
			ns = "wandb"
		} else if ns == "" {
			ns = opts.Namespace
		}
		if len(validation.IsDNS1123Label(ns)) != 0 {
			return nil, fmt.Errorf("invalid installed telemetry namespace")
		}
		if ns != opts.TelemetryNamespace {
			fmt.Printf("Keeping shared telemetry in %s. Metric and log collection may not cover %s.\n", ns, opts.TelemetryNamespace)
		}
		opts.TelemetryNamespace = ns
	}
	if digest, _ := nestedValue(previous, "wandb-operator", "image", "digest"); digest != nil && digest != "" {
		return nil, fmt.Errorf("operator image is pinned by digest, resolve the pin before changing chart versions")
	}

	opts.ChartVersion = NormalizeVersion(opts.ChartVersion)
	config, archive, err := loadOperatorChart(opts)
	if err != nil {
		return nil, err
	}
	// Allow the same startup window as WaitForOperator for cold image caches.
	if opts.InstallTimeout == 0 {
		opts.InstallTimeout = 5 * time.Minute
	}
	p := &PreparedOperator{
		actionConfig:       config,
		namespace:          opts.Namespace,
		chartVersion:       opts.ChartVersion,
		timeout:            opts.InstallTimeout,
		archive:            archive,
		values:             opts.chartValues(previous, changed),
		upgrade:            release != nil,
		previousMode:       existingTelemetryMode,
		mode:               opts.Telemetry.Mode,
		telemetryNamespace: opts.TelemetryNamespace,
	}
	p.prepValues, err = p.preparationValues(ctx, installed)
	if err != nil {
		return nil, err
	}
	if err := p.validate(ctx, namespaces); err != nil {
		return nil, fmt.Errorf("validate operator chart %s: %w", p.chartVersion, err)
	}
	return p, nil
}

func loadOperatorChart(opts OperatorOptions) (*action.Configuration, []byte, error) {
	const chartName = "operator"
	mirror := opts.Mirror
	repositoryURL := "oci://us-docker.pkg.dev/wandb-production/public/wandb/charts"
	if mirror != nil {
		repositoryURL = "oci://" + mirror.Host + "/wandb/charts"
	}
	chartRef := repositoryURL + "/" + chartName
	// Initialize Helm settings
	settings := cli.New()
	settings.SetNamespace(opts.Namespace)
	settings.KubeContext = kubectl.GetContext()

	// Initialize action configuration
	actionConfig, err := initActionConfig(settings)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to initialize action config: %w", err)
	}

	// Create registry client. Plain-HTTP / TLS-skip needed for self-hosted
	// mirrors that don't have a real cert (e.g. a local registry:2).
	plainHTTP := mirror != nil && mirror.Insecure
	registryClient, err := newRegistryClient(settings, "", "", mirrorCAFile(mirror), plainHTTP, plainHTTP)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create registry client: %w", err)
	}
	actionConfig.RegistryClient = registryClient

	locator := action.NewInstall(actionConfig)
	locator.Version = opts.ChartVersion
	path, err := locator.LocateChart(chartRef, settings)
	if err != nil {
		return nil, nil, fmt.Errorf("locate operator chart: %w", err)
	}
	archive, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	chartData, err := loader.LoadArchive(bytes.NewReader(archive))
	if err != nil {
		return nil, nil, err
	}
	target, ok := chartData.(*chartv2.Chart)
	if !ok || target.Metadata == nil || target.Metadata.Name != chartName || NormalizeVersion(target.Metadata.Version) != opts.ChartVersion {
		return nil, nil, fmt.Errorf("downloaded chart does not match operator %s", opts.ChartVersion)
	}
	return actionConfig, archive, nil
}

func (opts OperatorOptions) chartValues(previous map[string]any, changed func(string) bool) map[string]any {
	mirror := opts.Mirror
	operatorImage := map[string]interface{}{}
	// IfNotPresent is the chart default; leave it out of the release values.
	if opts.ImagePullPolicy != corev1.PullIfNotPresent {
		operatorImage["pullPolicy"] = string(opts.ImagePullPolicy)
	}
	if mirror != nil {
		operatorImage["repository"] = mirror.Host + "/wandb/operator"
	}

	telemetryValues := telemetry.BuildValues(opts.Telemetry)
	releaseValues := map[string]interface{}{
		"wandb-operator": map[string]interface{}{
			"image": operatorImage,
		},
		"telemetry": telemetryValues,
	}

	// Point the bundled managed-service operator subcharts at the mirror. Each
	// third-party subchart exposes images differently (no single global knob), so
	// we set each chart's own registry/repository key — all resolving to
	// <mirror>/<host-stripped path>, matching where `wsm registry mirror` pushes
	// them (translate() in registry_mirror.go). Helm deep-merges these over the
	// chart's values.yaml, so image tags and unrelated keys are preserved.
	// Kafka (Bufstream) has no subchart operator here and no Helm image knob; the
	// operator emits its data-plane images with upstream refs, so they reach the
	// mirror via each node's container-runtime registry mirror — not a Helm value
	// and not spec.global.imageRegistry (which --mirror-registry does not set).
	if mirror != nil {
		// moco injects three sidecar images into every MySQLCluster via the
		// controller's --agent-image / --fluent-bit-image / mysqld_exporter args
		// (driven by these chart values), so all four must be retargeted — not
		// just the controller image. Verified by `helm template`.
		releaseValues["moco"] = map[string]interface{}{
			"image":          map[string]interface{}{"repository": mirror.Host + "/cybozu-go/moco"},
			"agent":          map[string]interface{}{"image": map[string]interface{}{"repository": mirror.Host + "/cybozu-go/moco-agent"}},
			"fluentbit":      map[string]interface{}{"image": map[string]interface{}{"repository": mirror.Host + "/cybozu-go/moco/fluent-bit"}},
			"mysqldExporter": map[string]interface{}{"image": map[string]interface{}{"repository": mirror.Host + "/cybozu-go/moco/mysqld_exporter"}},
		}
		releaseValues["redis-operator"] = map[string]interface{}{
			"redisOperator": map[string]interface{}{"imageName": mirror.Host + "/opstree/redis-operator"},
		}
		releaseValues["seaweedfs-operator"] = map[string]interface{}{
			"image": map[string]interface{}{
				"registry":   mirror.Host,
				"repository": "chrislusf/seaweedfs-operator",
			},
		}
		releaseValues["altinity-clickhouse-operator"] = map[string]interface{}{
			"operator": map[string]interface{}{
				"image": map[string]interface{}{"registry": mirror.Host},
			},
			"metrics": map[string]interface{}{
				"image": map[string]interface{}{"registry": mirror.Host},
			},
			"crdHook": map[string]interface{}{
				"image": map[string]interface{}{"repository": mirror.Host + "/alpine/k8s"},
			},
		}
	}

	// The operator chart's telemetry-validation requires the caller to opt the
	// victoria-metrics-operator and grafana-operator dependencies in when
	// telemetry is enabled — their chart defaults are false (helm dependency
	// conditions are boolean-only). "full" runs the in-cluster Victoria stack
	// plus local Grafana; "forward" runs the Victoria stack and forwards OTLP
	// data to telemetry.forwarding.otlp.endpoint.
	telemetryOn := opts.Telemetry.Mode == telemetry.ModeFull || opts.Telemetry.Mode == telemetry.ModeForward
	if telemetryOn {
		telemetryValues["namespace"] = opts.TelemetryNamespace
	}
	// Enable the telemetry subchart dependencies (chart defaults are false). The
	// forwarding.otlp.* values for "forward" are already set by buildTelemetryValues.
	switch opts.Telemetry.Mode {
	case telemetry.ModeFull:
		releaseValues["victoria-metrics-operator"] = map[string]interface{}{"enabled": true}
		releaseValues["grafana-operator"] = map[string]interface{}{"enabled": true}
	case telemetry.ModeForward:
		releaseValues["victoria-metrics-operator"] = map[string]interface{}{"enabled": true}
	}
	if telemetryOn || len(opts.ImagePullSecrets) > 0 {
		registry := ""
		if telemetryOn && mirror != nil {
			registry = mirror.Host
		}
		mergeDeep(releaseValues, telemetry.ImageValues(opts.Telemetry.Mode, registry, renderKubeVersion, opts.ImagePullSecrets))
	}

	if opts.OpenShift {
		applyOpenShiftValues(releaseValues)
	}

	// Opt-in Watchtower grants, forwarded to the operator container which passes
	// them to Watchtower. Off by default; see docs/reference/commands.md for the risks.
	if opts.WatchtowerEnableSecretWrites {
		setNested(releaseValues, map[string]any{"value": "true"}, "wandb-operator", "containers", "operator", "env", "WATCHTOWER_ENABLE_SECRET_WRITES")
	}
	if opts.WatchtowerEnableDBAdmin {
		setNested(releaseValues, map[string]any{"value": "true"}, "wandb-operator", "containers", "operator", "env", "WATCHTOWER_ENABLE_DB_ADMIN")
	}
	preserveOperatorValues(releaseValues, previous, changed)
	return releaseValues
}

// Active definitions must be healthy before an upgrade can safely prune resources.
func (p *PreparedOperator) preparationValues(ctx context.Context, installed map[string]any) (map[string]any, error) {
	if p.previousMode != telemetry.ModeOff {
		ready, err := telemetry.CRDsEstablished(ctx, p.previousMode)
		if err != nil {
			return nil, err
		}
		if !ready {
			return nil, fmt.Errorf("restore the active %s telemetry CRDs before upgrading", p.previousMode)
		}
	}
	// Full includes all forward definitions.
	if !p.telemetryEnabled() || p.previousMode == telemetry.ModeFull || p.previousMode == p.mode {
		return nil, nil
	}
	if p.upgrade {
		ready, err := telemetry.CRDsEstablished(ctx, p.mode)
		if err != nil || ready {
			return nil, err
		}
		if p.previousMode == telemetry.ModeForward {
			return forwardPrepValues(p.values, installed), nil
		}
	}
	return telemetry.PrepValues(p.values, p.mode), nil
}

func (p *PreparedOperator) telemetryEnabled() bool {
	return p.mode == telemetry.ModeFull || p.mode == telemetry.ModeForward
}

func (p *PreparedOperator) validate(ctx context.Context, namespaces []string) error {
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return err
	}
	server, err := cs.Discovery().ServerVersion()
	if err != nil {
		return fmt.Errorf("read Kubernetes version: %w", err)
	}
	if p.prepValues != nil {
		namespaces, err = validateOperatorChart(ctx, p.archive, p.namespace, server.GitVersion, p.prepValues, p.upgrade, namespaces)
		if err != nil {
			return err
		}
	}
	// Preparation creates the release even on a fresh install.
	upgrade := p.upgrade || p.prepValues != nil
	_, err = validateOperatorChart(ctx, p.archive, p.namespace, server.GitVersion, p.values, upgrade, namespaces)
	return err
}

// Install applies the validated chart, preparing telemetry definitions first when needed.
func (p *PreparedOperator) Install(ctx context.Context) error {
	if p.telemetryEnabled() {
		if err := CreateNamespace(ctx, p.telemetryNamespace); err != nil {
			return fmt.Errorf("ensure telemetry namespace: %w", err)
		}
	}
	if p.upgrade && telemetry.CleanupRequired(p.previousMode, p.mode) {
		fmt.Printf("\n  → Removing observability resources for mode change %q → %q...", p.previousMode, p.mode)
		if err := telemetry.CleanupResources(ctx, p.telemetryNamespace, p.previousMode, p.mode, 5*time.Minute); err != nil {
			fmt.Println(" ✗")
			return err
		}
		fmt.Println(" ✓")
	}
	if !p.telemetryEnabled() {
		if p.upgrade {
			fmt.Print("\n  → Turning off telemetry...")
		} else {
			fmt.Print("\n  → Installing operator with telemetry off...")
		}
		return p.apply(ctx, p.values, p.upgrade)
	}

	// Create definitions before resources that depend on the telemetry webhooks.
	if p.prepValues != nil {
		fmt.Print("\n  → Installing telemetry CRDs...")
		if err := p.apply(ctx, p.prepValues, p.upgrade); err != nil {
			return fmt.Errorf("telemetry CRD preparation: %w", err)
		}
		fmt.Print("  → Waiting for all telemetry CRDs to become Established...")
		if err := telemetry.WaitForCRDs(ctx, p.mode, 5*time.Minute); err != nil {
			fmt.Println(" ✗")
			return err
		}
		fmt.Println(" ✓")
	} else {
		fmt.Println("\n  ✓ All required telemetry CRDs are already Established")
	}
	return p.enableTelemetry(ctx)
}

func (p *PreparedOperator) enableTelemetry(ctx context.Context) error {
	ready, err := telemetry.ControllersReady(ctx, p.namespace, p.mode)
	if err != nil {
		return err
	}
	fmt.Printf("  → Enabling telemetry mode %q...", p.mode)
	upgradeErr := p.apply(ctx, p.values, true)
	if ready || (upgradeErr != nil && !telemetry.IsWebhookStartupError(upgradeErr)) {
		return upgradeErr
	}

	fmt.Print("  → Waiting for observability controllers to become ready...")
	if err := telemetry.WaitForControllers(ctx, p.namespace, p.mode, 5*time.Minute); err != nil {
		fmt.Println(" ✗")
		if upgradeErr != nil {
			return fmt.Errorf("%v; %w", upgradeErr, err)
		}
		return err
	}
	fmt.Println(" ✓")
	if upgradeErr == nil {
		return nil
	}
	fmt.Printf("  → Retrying telemetry mode %q...", p.mode)
	return p.apply(ctx, p.values, true)
}

func (p *PreparedOperator) apply(ctx context.Context, values map[string]any, upgrade bool) error {
	const releaseName = "wandb-operator"
	// Helm mutates chart objects. Reload the same validated bytes for each attempt.
	chart, err := loader.LoadArchive(bytes.NewReader(p.archive))
	if err != nil {
		return err
	}
	if upgrade {
		client := action.NewUpgrade(p.actionConfig)
		client.Namespace = p.namespace
		client.Version = p.chartVersion
		client.WaitStrategy = "hookOnly"
		client.ForceConflicts = true
		client.Timeout = p.timeout
		if _, err := client.RunWithContext(ctx, releaseName, chart, values); err != nil {
			fmt.Println(" ✗")
			return fmt.Errorf("failed to upgrade operator chart: %w", err)
		}
	} else {
		client := action.NewInstall(p.actionConfig)
		client.Namespace = p.namespace
		client.ReleaseName = releaseName
		client.Version = p.chartVersion
		client.WaitStrategy = "hookOnly"
		client.Timeout = p.timeout
		if _, err := client.RunWithContext(ctx, chart, values); err != nil {
			fmt.Println(" ✗")
			return fmt.Errorf("failed to install operator chart: %w", err)
		}
	}
	fmt.Println(" ✓")
	return nil
}

// WaitForOperator waits for operator to be ready by checking webhook CA bundle injection and deployment
func WaitForOperator(ctx context.Context, namespace string, timeout time.Duration) error {
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return err
	}

	// Wait for webhook CA bundle to be injected
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		webhook, err := cs.AdmissionregistrationV1().MutatingWebhookConfigurations().Get(ctx, "wandb-operator-mutating-webhook-configuration", metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		if len(webhook.Webhooks) > 0 && len(webhook.Webhooks[0].ClientConfig.CABundle) > 0 {
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("operator webhook CA bundle not ready: %w", err)
	}

	// Also wait for the deployment to be available
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		deploy, err := cs.AppsV1().Deployments(namespace).Get(ctx, "wandb-operator", metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		for _, cond := range deploy.Status.Conditions {
			if cond.Type == "Available" && cond.Status == corev1.ConditionTrue {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		return fmt.Errorf("operator deployment not ready: %w", err)
	}

	// Wait for webhook pods to be ready
	err = wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		pods, err := cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{
			LabelSelector: "app.kubernetes.io/name=wandb-operator",
		})
		if err != nil {
			return false, nil
		}
		if len(pods.Items) == 0 {
			return false, nil
		}
		for _, pod := range pods.Items {
			podReady := false
			for _, cond := range pod.Status.Conditions {
				if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
					podReady = true
					break
				}
			}
			if !podReady {
				return false, nil
			}
		}
		return true, nil
	})
	if err != nil {
		return fmt.Errorf("operator pods not ready: %w", err)
	}

	// Give webhook service a few more seconds to be fully ready
	time.Sleep(10 * time.Second)

	return nil
}

// DeleteOperator uninstalls the W&B operator Helm release. removed is false when there
// was no release to uninstall.
func DeleteOperator(ctx context.Context, namespace string) (removed bool, err error) {
	const releaseName = "wandb-operator"

	settings := cli.New()
	settings.SetNamespace(namespace)
	settings.KubeContext = kubectl.GetContext()

	actionConfig, err := initActionConfig(settings)
	if err != nil {
		return false, fmt.Errorf("failed to initialize action config: %w", err)
	}

	uninstallClient := action.NewUninstall(actionConfig)
	uninstallClient.WaitStrategy = "hookOnly"
	uninstallClient.Timeout = 5 * time.Minute

	_, err = uninstallClient.Run(releaseName)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			return false, nil
		}
		return false, fmt.Errorf("failed to uninstall operator: %w", err)
	}

	return true, nil
}

// checkReleaseExists checks if a Helm release exists
func checkReleaseExists(actionConfig *action.Configuration, releaseName string) (bool, error) {
	listClient := action.NewList(actionConfig)
	listClient.SetStateMask()

	releases, err := listClient.Run()
	if err != nil {
		return false, err
	}
	for _, r := range releases {
		release, ok := r.(*v1.Release)
		if !ok {
			continue
		}
		if release.Name == releaseName {
			return true, nil
		}
	}
	return false, nil
}

// TODO refactor these into the helm pkg

var helmDriver string = os.Getenv("HELM_DRIVER")

func initActionConfig(settings *cli.EnvSettings) (*action.Configuration, error) {
	return initActionConfigList(settings, false)
}

func initActionConfigList(settings *cli.EnvSettings, allNamespaces bool) (*action.Configuration, error) {

	actionConfig := new(action.Configuration)

	namespace := func() string {
		// For list action, you can pass an empty string instead of settings.Namespace() to list
		// all namespaces
		if allNamespaces {
			return ""
		}
		return settings.Namespace()
	}()

	if err := actionConfig.Init(
		settings.RESTClientGetter(),
		namespace,
		helmDriver); err != nil {
		return nil, err
	}

	return actionConfig, nil
}

// mirrorCAFile returns the CA bundle path for an HTTPS mirror with a self-signed
// or internal-CA certificate, or "" if none is configured.
func mirrorCAFile(mirror *MirrorConfig) string {
	if mirror == nil {
		return ""
	}
	return mirror.CAFile
}

// InjectRegistryCAIntoOperator makes the wandb-operator pod trust an HTTPS
// mirror's CA. The operator fetches the server manifest from inside the cluster
// with its own TLS-verifying client (not containerd), so a self-signed / internal
// CA must be present in the pod's trust store. We mount the CA as a secret and
// point Go's SSL_CERT_FILE at it — no operator image or chart change needed.
func InjectRegistryCAIntoOperator(ctx context.Context, namespace, caFile string) error {
	caData, err := os.ReadFile(caFile)
	if err != nil {
		return fmt.Errorf("read registry CA file %q: %w", caFile, err)
	}

	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return err
	}

	const secretName = "wsm-registry-ca"
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: namespace},
		Data:       map[string][]byte{"ca.crt": caData},
	}
	if _, err := cs.CoreV1().Secrets(namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		if !errors.IsAlreadyExists(err) {
			return fmt.Errorf("create registry CA secret: %w", err)
		}
		if _, err := cs.CoreV1().Secrets(namespace).Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
			return fmt.Errorf("update registry CA secret: %w", err)
		}
	}

	const deployName = "wandb-operator"
	dep, err := cs.AppsV1().Deployments(namespace).Get(ctx, deployName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get operator deployment: %w", err)
	}
	if len(dep.Spec.Template.Spec.Containers) == 0 {
		return fmt.Errorf("operator deployment %s/%s has no containers", namespace, deployName)
	}
	containerName := dep.Spec.Template.Spec.Containers[0].Name

	// Strategic-merge patch: lists merge by name, so this adds the volume, mount,
	// and env without disturbing what the chart already set, and is idempotent.
	patch := fmt.Sprintf(`{"spec":{"template":{"spec":{`+
		`"volumes":[{"name":%q,"secret":{"secretName":%q}}],`+
		`"containers":[{"name":%q,`+
		`"volumeMounts":[{"name":%q,"mountPath":"/etc/wsm-ca","readOnly":true}],`+
		`"env":[{"name":"SSL_CERT_FILE","value":"/etc/wsm-ca/ca.crt"}]}]}}}}`,
		secretName, secretName, containerName, secretName)

	return kubectl.PatchDeployment(ctx, deployName, namespace, types.StrategicMergePatchType, []byte(patch))
}

func newRegistryClient(settings *cli.EnvSettings, certFile, keyFile, caFile string, insecureSkipTLSVerify, plainHTTP bool) (*registry.Client, error) {

	opts := []registry.ClientOption{
		registry.ClientOptDebug(settings.Debug),
		registry.ClientOptEnableCache(true),
		registry.ClientOptWriter(os.Stderr),
		registry.ClientOptCredentialsFile(settings.RegistryConfig),
	}

	if plainHTTP {
		opts = append(opts, registry.ClientOptPlainHTTP())
	}

	if certFile != "" && keyFile != "" || caFile != "" || insecureSkipTLSVerify {
		tlsConf, err := tlsconfig.Client(tlsconfig.Options{
			InsecureSkipVerify: insecureSkipTLSVerify,
			CAFile:             caFile,
			KeyFile:            keyFile,
			CertFile:           certFile,
		})
		if err != nil {
			return nil, fmt.Errorf("failed to load client TLS certs: %w", err)
		}

		opts = append(opts, registry.ClientOptHTTPClient(&http.Client{
			Transport: &http.Transport{
				TLSClientConfig: tlsConf,
				Proxy:           http.ProxyFromEnvironment,
			},
		}))
	}

	// Create a new registry client
	registryClient, err := registry.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize registry client: %w", err)
	}

	return registryClient, nil
}

func ApplyCR(ctx context.Context, wandbCR *v2.WeightsAndBiases, overrides []CROverride) error {
	obj, err := PrepareCR(wandbCR, overrides)
	if err != nil {
		return err
	}
	return ApplyPreparedCR(ctx, obj)
}

// PrepareCR builds the exact request body, including ordered overrides, without contacting Kubernetes.
func PrepareCR(wandbCR *v2.WeightsAndBiases, overrides []CROverride) (*unstructured.Unstructured, error) {
	gvk := wandbCR.GroupVersionKind()
	data, err := runtime.DefaultUnstructuredConverter.ToUnstructured(wandbCR)
	if err != nil {
		return nil, fmt.Errorf("failed to convert to unstructured: %w", err)
	}
	obj := &unstructured.Unstructured{Object: data}

	obj.SetGroupVersionKind(gvk)
	obj.SetManagedFields(nil)
	obj.SetResourceVersion("")

	stripFieldsNotInCRDSchema(obj)

	// --cr-set overrides are applied last — after the template, --cr-file, typed
	// flags, and the strip — so a set field always wins and is never removed. The
	// CRD validates the result server-side on apply.
	if err := applyCROverrides(obj, overrides); err != nil {
		return nil, err
	}
	return obj, nil
}

// ApplyPreparedCR submits the object already validated by the caller.
func ApplyPreparedCR(ctx context.Context, obj *unstructured.Unstructured) error {
	warnUnservedGatewayClass(ctx, obj)

	if err := kubectl.ApplyUnstructured(ctx, obj); err != nil {
		return fmt.Errorf("failed to apply CR: %w", err)
	}

	return nil
}

// warnUnservedGatewayClass warns when the CR's Gateway uses a class no controller accepts.
func warnUnservedGatewayClass(ctx context.Context, obj *unstructured.Unstructured) {
	if mode, _, _ := unstructured.NestedString(obj.Object, "spec", "networking", "mode"); mode != string(v2.NetworkingModeGatewayAPI) {
		return
	}
	class, _, _ := unstructured.NestedString(obj.Object, "spec", "networking", "gatewayAPI", "gateway", "gatewayClassName")
	if class == "" {
		return
	}
	if accepted, err := GatewayClassAccepted(ctx, class); err != nil {
		fmt.Printf("\n  ! Couldn't check GatewayClass %q: %v\n", class, err)
	} else if !accepted {
		fmt.Printf("\n  ! GatewayClass %q doesn't exist or no controller has accepted it, so nothing will serve the W&B Gateway; install a controller for it or pass --gateway-class\n", class)
	}
}

func applyCROverrides(obj *unstructured.Unstructured, overrides []CROverride) error {
	for _, o := range overrides {
		switch strings.Join(o.Path, ".") {
		case "apiVersion", "kind", "metadata", "metadata.name", "metadata.namespace", "metadata.uid", "metadata.resourceVersion", "metadata.generateName":
			return fmt.Errorf("--cr-set cannot change resource identity, use --wandb-name and --wandb-namespace")
		}
		if o.Path[0] == "status" {
			return fmt.Errorf("--cr-set cannot set operator-owned status")
		}
		val := o.Value
		// A number parsed for a string field (e.g. version=1.0) is set from the
		// raw text instead, so it lands as "1.0" and not a number.
		if _, isStr := o.Value.(string); !isStr {
			if cur, found, _ := unstructured.NestedFieldNoCopy(obj.Object, o.Path...); found {
				if _, ok := cur.(string); ok {
					val = o.Raw
				}
			}
		}
		if err := unstructured.SetNestedField(obj.Object, val, o.Path...); err != nil {
			return fmt.Errorf("failed to apply --cr-set %s: %w", strings.Join(o.Path, "."), err)
		}
	}
	return nil
}

// UpdateLicense sets spec.wandb.license on the CR
func UpdateLicense(ctx context.Context, name, namespace, licenseIn string) error {
	licenseIn = strings.TrimSpace(licenseIn)
	if licenseIn != "" {
		if err := license.Validate(licenseIn); err != nil {
			return err
		}
	}
	cr, err := GetCR(ctx, name, namespace)
	if err != nil {
		return err
	}
	cr.Spec.Wandb.License = licenseIn
	return ApplyCR(ctx, cr, nil)
}

// CROverride is a parsed `--cr-set path=value` entry applied to the CR just
// before it is sent to the apiserver. Path is the dotted field path split into
// segments; Value is a JSON-compatible scalar/list/map inferred from the RHS.
type CROverride struct {
	Path  []string
	Value interface{}
	// Raw is the literal RHS text, used to set string fields whose value parsed
	// as a number (e.g. 1.0).
	Raw string
}

// ParseCROverrides parses `path=value` entries. The value is interpreted as
// YAML, so `3` becomes a number, `true` a bool, `720h` a string, and `[a,b]` a
// list. Parsing happens up front so a malformed entry fails before any cluster
// change. Paths address map/struct fields by dotted name (list indices are not
// supported — use --cr-file for those).
func ParseCROverrides(sets []string) ([]CROverride, error) {
	overrides := make([]CROverride, 0, len(sets))
	for _, s := range sets {
		path, rawValue, ok := strings.Cut(s, "=")
		if !ok || path == "" {
			return nil, fmt.Errorf("--cr-set %q must be in path=value form", s)
		}
		var value interface{}
		if err := yaml.Unmarshal([]byte(rawValue), &value); err != nil {
			return nil, fmt.Errorf("--cr-set %q: invalid value: %w", s, err)
		}
		value, err := toJSONCompatible(value)
		if err != nil {
			return nil, fmt.Errorf("--cr-set %q: %w", s, err)
		}
		override := CROverride{Path: strings.Split(path, "."), Value: value, Raw: rawValue}
		if path == "spec.wandb.version" {
			normalized := NormalizeVersion(OverrideStringValue(override))
			override.Raw = normalized
			if _, isString := override.Value.(string); isString {
				override.Value = normalized
			}
		}
		overrides = append(overrides, override)
	}
	return overrides, nil
}

// OverrideStringValue returns the override as a string: the parsed value if it's
// already a string, else the raw literal (e.g. 1.0, parsed as a float).
func OverrideStringValue(o CROverride) string {
	if s, ok := o.Value.(string); ok {
		return s
	}
	return o.Raw
}

// toJSONCompatible converts a yaml.Unmarshal result into the types
// unstructured.SetNestedField accepts (int64/float64/bool/string/nil, and
// slices/maps thereof), recursing through lists and maps.
func toJSONCompatible(v interface{}) (interface{}, error) {
	switch val := v.(type) {
	case map[string]interface{}:
		for k, e := range val {
			n, err := toJSONCompatible(e)
			if err != nil {
				return nil, err
			}
			val[k] = n
		}
		return val, nil
	case map[interface{}]interface{}:
		m := make(map[string]interface{}, len(val))
		for k, e := range val {
			ks, ok := k.(string)
			if !ok {
				return nil, fmt.Errorf("map keys must be strings, got %T", k)
			}
			n, err := toJSONCompatible(e)
			if err != nil {
				return nil, err
			}
			m[ks] = n
		}
		return m, nil
	case []interface{}:
		for i, e := range val {
			n, err := toJSONCompatible(e)
			if err != nil {
				return nil, err
			}
			val[i] = n
		}
		return val, nil
	case int:
		return int64(val), nil
	case int64, float64, bool, string, nil:
		return val, nil
	default:
		return nil, fmt.Errorf("unsupported value type %T", v)
	}
}

// stripFieldsNotInCRDSchema removes fields the Go API types include but the
// currently-deployed CRD schema doesn't declare. Keep this list narrow — every
// entry is technically a chart/types version-skew workaround. When the operator
// chart catches up (or wsm pins an older API), the corresponding line can go.
func stripFieldsNotInCRDSchema(obj *unstructured.Unstructured) {
	// .status is always operator-owned; never SSA from the client side.
	unstructured.RemoveNestedField(obj.Object, "status")

	// OidcSpec is a by-value struct, so `omitempty` can't drop its zero value
	// (its leaves serialize as empty {} blocks). Strip unless a leaf is set.
	if !oidcConfigured(obj) {
		unstructured.RemoveNestedField(obj.Object, "spec", "wandb", "oidc")
	}

	// GlobalSpec and WandbProbeDefaults are by-value structs, so `omitempty`
	// can't drop their zero value — they serialize as an empty `{}` block. Strip
	// when empty so an unconfigured wsm install doesn't send meaningless fields
	// (mirrors the OIDC strip above). A populated block (C1 flags / --cr-file) is
	// kept.
	if isEmptyNestedMap(obj, "spec", "global") {
		unstructured.RemoveNestedField(obj.Object, "spec", "global")
	}
	if isEmptyNestedMap(obj, "spec", "wandb", "probes") {
		unstructured.RemoveNestedField(obj.Object, "spec", "wandb", "probes")
	}
	if isEmptyNestedMap(obj, "spec", "wandb", "securityProfile") {
		unstructured.RemoveNestedField(obj.Object, "spec", "wandb", "securityProfile")
	}
	if isEmptyNestedMap(obj, "spec", "supportBundle") {
		unstructured.RemoveNestedField(obj.Object, "spec", "supportBundle")
	}

	// ManagedServiceAccountSpec is a by-value struct on managed Kafka/ClickHouse,
	// so an unconfigured one serializes as serviceAccount: {}. Strip when empty.
	if isEmptyNestedMap(obj, "spec", "kafka", "managedKafka", "serviceAccount") {
		unstructured.RemoveNestedField(obj.Object, "spec", "kafka", "managedKafka", "serviceAccount")
	}
	if clickhouse, found, _ := unstructured.NestedMap(obj.Object, "spec", "clickhouse"); found {
		for name := range clickhouse {
			if isEmptyNestedMap(obj, "spec", "clickhouse", name, "managedClickhouse", "serviceAccount") {
				unstructured.RemoveNestedField(obj.Object, "spec", "clickhouse", name, "managedClickhouse", "serviceAccount")
			}
		}
	}
}

// isEmptyNestedMap reports whether the field at the given path is absent or an
// empty map.
func isEmptyNestedMap(obj *unstructured.Unstructured, fields ...string) bool {
	m, found, err := unstructured.NestedMap(obj.Object, fields...)
	return err != nil || !found || len(m) == 0
}

// oidcConfigured reports whether spec.wandb.oidc has any leaf set, in either the
// legacy {name,key} or the ValueOrSecret {value,valueFrom} shape.
func oidcConfigured(obj *unstructured.Unstructured) bool {
	oidc, found, err := unstructured.NestedMap(obj.Object, "spec", "wandb", "oidc")
	if err != nil || !found {
		return false
	}
	// sessionLength is a plain string leaf, not a selector; a non-empty value
	// alone counts as configured so it isn't stripped with the empty block.
	if sl, _, _ := unstructured.NestedString(oidc, "sessionLength"); sl != "" {
		return true
	}
	for _, leaf := range oidc {
		selector, ok := leaf.(map[string]interface{})
		if !ok {
			continue
		}
		for _, k := range []string{"name", "key", "value"} {
			if s, _, _ := unstructured.NestedString(selector, k); s != "" {
				return true
			}
		}
		if vf, found, _ := unstructured.NestedMap(selector, "valueFrom"); found && len(vf) > 0 {
			return true
		}
	}
	return false
}

// weightsAndBiasesV2GVR is the dynamic-client resource for the v2 CR, kept in
// one place so the apply/list/delete/reconcile helpers can't drift.
var weightsAndBiasesV2GVR = schema.GroupVersionResource{
	Group:    "apps.wandb.com",
	Version:  "v2",
	Resource: "weightsandbiases",
}

// reconcileRequestedAtAnnotation is bumped to force the operator to re-reconcile
// a CR. The controller watches the CR without a generation-changed predicate, so
// an annotation-only change is enough to enqueue a reconcile. Callers use
// ReconcileCR rather than writing this key themselves.
const reconcileRequestedAtAnnotation = "apps.wandb.com/reconcile-requested-at"

// CRRef identifies a WeightsAndBiases CR by namespace and name, so cluster-wide
// callers can tell which namespace each CR is in.
type CRRef struct {
	Namespace string
	Name      string
}

// DeleteCR deletes a WeightsAndBiases CR from the cluster
func DeleteCR(ctx context.Context, name, namespace string) error {
	_, dyn, err := kubectl.GetDynamicClientset()
	if err != nil {
		return err
	}

	err = dyn.Resource(weightsAndBiasesV2GVR).Namespace(namespace).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("failed to delete CR: %w", err)
	}

	return nil
}

// ListCRs lists the names of WeightsAndBiases CRs in a namespace. Pass "" to
// list across all namespaces; use ListAllCRs when you also need the namespace.
func ListCRs(ctx context.Context, namespace string) ([]string, error) {
	refs, err := listCRRefs(ctx, namespace)
	if err != nil {
		return nil, err
	}

	var names []string
	for _, ref := range refs {
		names = append(names, ref.Name)
	}
	return names, nil
}

// ListAllCRs lists every WeightsAndBiases CR across all namespaces as
// namespace+name pairs.
func ListAllCRs(ctx context.Context) ([]CRRef, error) {
	return listCRRefs(ctx, metav1.NamespaceAll)
}

func listCRRefs(ctx context.Context, namespace string) ([]CRRef, error) {
	_, dyn, err := kubectl.GetDynamicClientset()
	if err != nil {
		return nil, err
	}
	// A NotFound here means the v2 CRD isn't installed (wrong cluster / no
	// operator), which is distinct from "installed but zero CRs" (an empty list,
	// no error). Return it so callers can tell the two apart; tolerant callers
	// opt into ignoring it.
	list, err := dyn.Resource(weightsAndBiasesV2GVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to list WeightsAndBiases CRs: %w", err)
	}

	var refs []CRRef
	for _, item := range list.Items {
		refs = append(refs, CRRef{Namespace: item.GetNamespace(), Name: item.GetName()})
	}
	return refs, nil
}

// ReconcileCR forces the operator to re-reconcile a CR by bumping the
// reconcile-requested-at annotation to the current time.
func ReconcileCR(ctx context.Context, name, namespace string) error {
	_, dyn, err := kubectl.GetDynamicClientset()
	if err != nil {
		return err
	}

	patch, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"annotations": map[string]string{
				reconcileRequestedAtAnnotation: time.Now().UTC().Format(time.RFC3339Nano),
			},
		},
	})
	if err != nil {
		return fmt.Errorf("failed to build reconcile patch: %w", err)
	}

	_, err = dyn.Resource(weightsAndBiasesV2GVR).Namespace(namespace).Patch(
		ctx, name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "wsm"},
	)
	if err != nil {
		if errors.IsNotFound(err) {
			return fmt.Errorf("WeightsAndBiases %s/%s not found", namespace, name)
		}
		return fmt.Errorf("failed to request reconcile for WeightsAndBiases %s/%s: %w", namespace, name, err)
	}

	return nil
}

// MergePatchCR applies a JSON merge patch to a CR. Unlike ApplyCR it only
// touches the fields in the patch, so it can't conflict with other managers.
func MergePatchCR(ctx context.Context, name, namespace string, patch []byte) error {
	_, dyn, err := kubectl.GetDynamicClientset()
	if err != nil {
		return err
	}
	_, err = dyn.Resource(weightsAndBiasesV2GVR).Namespace(namespace).Patch(
		ctx, name, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: "wsm"},
	)
	if err != nil {
		if errors.IsNotFound(err) {
			return fmt.Errorf("WeightsAndBiases %s/%s not found", namespace, name)
		}
		return fmt.Errorf("failed to patch WeightsAndBiases %s/%s: %w", namespace, name, err)
	}
	return nil
}

func GetCR(ctx context.Context, name, namespace string) (*v2.WeightsAndBiases, error) {
	_, dyn, err := kubectl.GetDynamicClientset()
	if err != nil {
		return nil, err
	}

	obj, err := dyn.Resource(weightsAndBiasesV2GVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, fmt.Errorf("WeightsAndBiases %s/%s not found", namespace, name)
		}
		return nil, fmt.Errorf("failed to get WeightsAndBiases %s/%s: %w", namespace, name, err)
	}

	cr := &v2.WeightsAndBiases{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, cr); err != nil {
		return nil, fmt.Errorf("failed to decode WeightsAndBiases: %w", err)
	}
	return cr, nil
}

func ConvertV1CRToV2(ctx context.Context, name, namespace string) (*unstructured.Unstructured, *unstructured.Unstructured, error) {
	restConfig, dynamicClient, err := kubectl.GetDynamicClientset()
	if err != nil {
		return nil, nil, err
	}

	weightsAndBiasesV1Resource := schema.GroupVersionResource{
		Group:    "apps.wandb.com",
		Version:  "v1",
		Resource: "weightsandbiases",
	}

	liveV1Unstructured, err := dynamicClient.Resource(weightsAndBiasesV1Resource).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, nil, fmt.Errorf("v1 WeightsAndBiases %s/%s not found", namespace, name)
		}
		return nil, nil, fmt.Errorf("failed to get v1 WeightsAndBiases %s/%s: %w", namespace, name, err)
	}

	liveV1JSON, err := json.Marshal(liveV1Unstructured.Object)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to marshal v1 CR: %w", err)
	}
	sourceV1CR := &appsv1.WeightsAndBiases{}
	if err := json.Unmarshal(liveV1JSON, sourceV1CR); err != nil {
		return nil, nil, fmt.Errorf("failed to decode v1 CR: %w", err)
	}

	conversionScheme := runtime.NewScheme()
	if err := corev1.AddToScheme(conversionScheme); err != nil {
		return nil, nil, fmt.Errorf("failed to build conversion scheme: %w", err)
	}
	conversionReader, err := ctrlclient.New(restConfig, ctrlclient.Options{Scheme: conversionScheme})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to build conversion reader: %w", err)
	}
	appsv1.SetConversionReader(conversionReader)

	convertedV2CR := &v2.WeightsAndBiases{}
	if err := sourceV1CR.ConvertTo(convertedV2CR); err != nil {
		return nil, nil, fmt.Errorf("conversion failed: %w", err)
	}
	convertedV2CR.TypeMeta = metav1.TypeMeta{APIVersion: "apps.wandb.com/v2", Kind: "WeightsAndBiases"}

	convertedV2Object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(convertedV2CR)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to convert v2 CR to unstructured: %w", err)
	}
	cleanedV2CR := &unstructured.Unstructured{Object: convertedV2Object}
	stripServerManagedMetadata(cleanedV2CR)

	cleanedV1CR := liveV1Unstructured.DeepCopy()
	stripServerManagedMetadata(cleanedV1CR)

	return cleanedV1CR, cleanedV2CR, nil
}

// stripServerManagedMetadata removes status and the apiserver-managed metadata
// fields from obj so a v1/v2 comparison reflects only spec and user metadata.
func stripServerManagedMetadata(obj *unstructured.Unstructured) {
	unstructured.RemoveNestedField(obj.Object, "status")
	for _, field := range []string{"resourceVersion", "uid", "generation", "selfLink", "managedFields", "creationTimestamp"} {
		unstructured.RemoveNestedField(obj.Object, "metadata", field)
	}
}

// WaitForCR waits for WeightsAndBiases CR to be ready
func WaitForCR(ctx context.Context, name, namespace string, timeout time.Duration) error {
	_, dyn, err := kubectl.GetDynamicClientset()
	if err != nil {
		return err
	}

	return wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		cr, err := dyn.Resource(weightsAndBiasesV2GVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, nil
		}

		ready, found, err := unstructured.NestedString(cr.Object, "status", "ready")
		if err == nil && found && ready == "true" {
			return true, nil
		}
		return false, nil
	})
}

// WaitForCRReady waits for a WeightsAndBiases CR to reach ready state
func WaitForCRReady(ctx context.Context, namespace, crName string, timeout time.Duration) error {
	return WaitForCR(ctx, crName, namespace, timeout)
}
