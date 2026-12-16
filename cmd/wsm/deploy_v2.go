package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/wandb/wsm/pkg/kind"
	"github.com/wandb/wsm/pkg/kubectl"
	"github.com/wandb/wsm/pkg/observability/telemetry"
	"github.com/wandb/wsm/pkg/operator"
	"github.com/wandb/wsm/pkg/serverversion"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"knative.dev/pkg/ptr"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	certmanagermetav1 "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	appsv1 "github.com/wandb/operator/api/v1"
	"github.com/wandb/operator/api/v2"
	sigsyaml "sigs.k8s.io/yaml"
)

func init() {
	rootCmd.AddCommand(DeployV2Cmd())
	rootCmd.AddCommand(ClusterCmd())
}

// W&B server version policy — the two values wsm bumps per release. Both live
// here so nobody has to dig through the command wiring to find or change them.
//
//   - defaultWandbVersion: stamped into spec.wandb.version when --wandb-version
//     is unset. Bump this each W&B/operator release.
//   - minWandbVersion: the oldest server wsm will deploy. A resolved version
//     below this (via --wandb-version, --cr-file, or --cr-set spec.wandb.version)
//     is rejected up front. Raise it when dropping support for old servers.
//
// A non-mirror deploy also cross-checks the resolved version against the published
// wandb/local tags, so defaultWandbVersion must always be a real published release.
//
// TODO once an official release publishes a manifest, we should switch to looking
// up the most recent non-dev release and not have a default.
const (
	defaultWandbVersion         = "0.86.0"
	minWandbVersion             = "0.80.0"
	defaultOperatorChartVersion = "2.0.0-beta.10"
)

// defaultWandbSize is stamped into spec.size when --size is unset.
const defaultWandbSize = v2.SizeDev

const (
	certManagerInstallModeAuto  = "auto"
	certManagerInstallModeTrue  = "true"
	certManagerInstallModeFalse = "false"

	nginxGatewayInstallModeAuto  = "auto"
	nginxGatewayInstallModeTrue  = "true"
	nginxGatewayInstallModeFalse = "false"
)

// DeployV2Cmd returns the deploy-v2 command with subcommands
func DeployV2Cmd() *cobra.Command {
	var kubeContext string
	cmd := &cobra.Command{
		Use:   "deploy-v2",
		Short: "Deploy v2 operator and resources",
		Long:  `Deploy the v2 operator, server manifest, and custom resources`,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if kubeContext == "" {
				return errors.New("context is required")
			}

			kubectl.SetContext(kubeContext)
			return nil
		},
	}
	cmd.PersistentFlags().StringVar(&kubeContext, "context", "", "name of the kubeconfig context to use (Required)")
	cmd.PersistentFlags().String("wandb-name", "wandb", "Name of the W&B instance")
	cmd.PersistentFlags().String("wandb-namespace", "wandb", "Namespace for CR")
	// Only the flags every subcommand needs are persistent; the CR-shaping flags are
	// added by addWandbCRFlags to the two commands that build the CR.
	setFlagGroup(cmd.PersistentFlags(), flagGroupTarget, "context", "wandb-name", "wandb-namespace")
	// TODO readd this when the CR reports ready properly
	//cmd.Flags().Bool("wait", false, "Wait for the W&B instance to be ready (status.ready == true)")

	cmd.AddCommand(operatorDeployCmd())
	cmd.AddCommand(wandbCmd())

	return cmd
}

// addWandbCRFlags declares the flags that shape the WeightsAndBiases CR on cmd. Only
// `wandb deploy` and `operator` (for --include-cr) build the CR, so only they get these
// flags; wandbCRFlagsFrom reads them back.
func addWandbCRFlags(cmd *cobra.Command) {
	fs := cmd.Flags()
	fs.String("cr-file", "", "Path to WeightsAndBiases CR YAML (uses built-in default if not provided)")
	fs.Bool("create-ca", true, "Create a self-signed CA certificate for the W&B instance")
	fs.Bool("create-aws-ingress-class", false, "Create an AWS Ingress Class for the W&B instance (requires an Ingress class from flags or the instance configuration)")
	fs.Bool("create-aws-storage-class", false, "Create a Storage class for the W&B instance")
	fs.String("ingress-class", "", "Enable Ingress support with the specified ingress class")
	fs.String("ingress-name", "", "Override the generated Ingress resource name (defaults to the CR name)")
	fs.String("gateway-class", "nginx", "Enable Gateway API support with the specified gateway class")
	fs.String("issuer-name", "", "cert-manager Issuer name for TLS on an https:// hostname; only used with --create-ca=false")
	fs.Bool("add-ingress-annotations", false, "Add AWS load-balancer annotations to the managed Gateway (Gateway API mode only; ignored in Ingress mode)")
	fs.String("license", "", "W&B license string (optional, injected into spec.wandb.license)")
	fs.String("license-file", "", "Path to W&B license file (optional, injected into spec.wandb.license)")
	// --observability-mode is shared: on `wandb deploy` it toggles CR telemetry.enabled,
	// on `operator` it also drives the chart. The chart-only otel/forwarding knobs live on
	// `operator` alone (see operatorDeployCmd) since that is the only command that applies them.
	fs.String("observability-mode", "off", "Enable observability for applications (off, full, forward); unset keeps per-database exporters on, off disables them")
	fs.String("retention-policy", "detach", "Retention policy for W&B instance (detach, purge) - defaults to detach")
	fs.String("size", string(defaultWandbSize), "W&B instance size (dev, micro, small, medium, large, xlarge, xxlarge)")
	fs.String("object-store-storage-size", "", "Override the managed object store (SeaweedFS) storage size, e.g. 20Gi. Must be a positive Kubernetes quantity. Leave empty to use the size preset's default.")
	fs.String("wandb-hostname", "http://localhost:8080", "Hostname to use for the W&B instance")
	fs.String("wandb-version", "", fmt.Sprintf("Server manifest version (defaults to %s when unset; must be >= %s; a leading v is accepted)", defaultWandbVersion, minWandbVersion))
	fs.String("manifest-repository", "", "Server manifest source: an OCI repository (bare paths default to oci://, e.g. oci://harbor.corp/wandb/server-manifest) or a file:// path mounted onto the operator pod. Defaults to oci://<mirror>/wandb/server-manifest when --mirror-registry is set, else the operator default.")
	fs.String("mirror-registry", "", "Install charts, operator/infra images, and the W&B app images from this air-gapped mirror registry, e.g. harbor.corp:5443. Managed data-plane images (ClickHouse/MySQL/Redis/SeaweedFS/Kafka) keep upstream refs and reach the mirror via each node's container-runtime registry mirror. Populate it first with 'wsm registry mirror --to <same-host>'.")
	fs.Bool("insecure-registry", false, "Use plain HTTP / skip TLS verification when talking to --mirror-registry")
	fs.String("registry-ca-file", "", "PEM CA bundle to trust for an HTTPS --mirror-registry with a self-signed / internal-CA cert")
	fs.String("oidc-client-id", "", "OIDC client ID as <secret-name>:<key> (spec.wandb.oidc.clientId; optional)")
	fs.String("oidc-client-secret", "", "OIDC client secret as <secret-name>:<key> (spec.wandb.oidc.clientSecret; optional)")
	fs.String("oidc-issuer-url", "", "OIDC issuer URL as <secret-name>:<key> (spec.wandb.oidc.issuerUrl; optional)")
	fs.String("oidc-auth-method", "", "OIDC auth method as <secret-name>:<key> (spec.wandb.oidc.authMethod; optional)")
	fs.String("oidc-session-length", "", "OIDC session length, e.g. 720h (spec.wandb.oidc.sessionLength; optional)")
	fs.String("image-registry", "", "Retarget container images to this registry for air-gapped installs (spec.global.imageRegistry; optional). Usually you only need --mirror-registry, which does not set spec.global.imageRegistry.")
	_ = fs.MarkDeprecated("image-registry", "use --mirror-registry, or --cr-set spec.global.imageRegistry=<host> for a different data-plane registry")
	fs.StringArray("custom-ca-cert-file", nil, "Path to a PEM CA certificate to trust in W&B workloads; repeatable (spec.global.customCACerts; optional)")
	fs.StringArray("image-pull-secret", nil, "Name of a dockerconfigjson Secret for private-registry image pulls; repeatable (spec.global.imagePullSecrets; optional)")
	fs.String("custom-ca-configmap", "", "Name of a ConfigMap holding CA certificates to trust in W&B workloads (spec.global.caCertsConfigMap; optional)")
	fs.Int32("objectstore-copies", 0, "Extra managed storage copies (Operator requires 0 to replicas minus one when replicas are specified, zero uses defaults)")
	fs.Bool("bucket-proxy", false, "Route object-store access through the W&B app instead of direct client access (spec.wandb.bucketProxy; forced on for managed default storage)")
	fs.Bool("admin-console", true, "Enable the admin console (spec.adminConsoleEnabled; disable with --admin-console=false)")
	fs.Bool("security-allow-user-team-creation", false, "Allow users to create teams (spec.wandb.security.allowUserTeamCreation; optional)")
	fs.Bool("security-disable-code-saving", false, "Disable code saving (spec.wandb.security.disableCodeSaving; optional)")
	fs.Bool("security-allow-anonymous-public-projects", false, "Allow anonymous access to public projects (spec.wandb.security.allowAnonymousPublicProjects; optional)")
	fs.Bool("security-disable-sso-provisioning", false, "Disable SSO user provisioning (spec.wandb.security.disableSSOProvisioning; optional)")
	fs.Bool("security-insecure-allow-apikey-admin-access", false, "Allow admin access via API key (insecure) (spec.wandb.security.insecureAllowAPIKeyAdminAccess; optional)")
	fs.Bool("security-hide-upgrade-banner", false, "Hide the upgrade banner (spec.wandb.security.hideUpgradeBanner; optional)")
	fs.Bool("artifact-gc", false, "Enable artifact garbage collection (spec.wandb.retention.artifactGarbageCollection; optional)")
	fs.String("data-retention-period", "", "Data retention period, e.g. 720h; units: h (hours), m (minutes), s (seconds) (spec.wandb.retention.dataRetentionPeriod; optional)")
	fs.String("email-sink", "", "Email notification sink URL as <secret-name>:<key>; mutually exclusive with --smtp-* (spec.wandb.notifications.email.sink; optional)")
	fs.String("smtp-host", "", "SMTP host (spec.wandb.notifications.email.smtp.host; optional)")
	fs.String("smtp-port", "", "SMTP port (spec.wandb.notifications.email.smtp.port; optional)")
	fs.String("smtp-username", "", "SMTP username (spec.wandb.notifications.email.smtp.username; optional)")
	fs.String("smtp-password", "", "SMTP password as <secret-name>:<key> (spec.wandb.notifications.email.smtp.password; optional)")
	fs.String("slack-client-id", "", "Slack client ID (spec.wandb.notifications.slack.clientId; optional)")
	fs.String("slack-client-secret", "", "Slack client secret as <secret-name>:<key> (spec.wandb.notifications.slack.clientSecret; optional)")
	// Forward-proxy egress (spec.global.proxy).
	fs.String("proxy-http-url", "", "Literal HTTP_PROXY URL, no credentials (spec.global.proxy.httpProxy.value; optional)")
	fs.String("proxy-https-url", "", "Literal HTTPS_PROXY URL, no credentials (spec.global.proxy.httpsProxy.value; optional)")
	fs.String("proxy-http-secret", "", "Secret ref <name>:<key> for a credentialed HTTP_PROXY URL (spec.global.proxy.httpProxy.valueFrom; optional)")
	fs.String("proxy-https-secret", "", "Secret ref <name>:<key> for a credentialed HTTPS_PROXY URL (spec.global.proxy.httpsProxy.valueFrom; optional)")
	fs.StringArray("no-proxy", nil, "Extra NO_PROXY entry appended to the operator's in-cluster exclusions; repeatable (spec.global.proxy.noProxy; optional)")
	fs.StringArray("cr-set", nil, "Set an arbitrary CR field as <path>=<value>, e.g. spec.wandb.version=0.85.1; repeatable, YAML-typed, overrides the built-in template, --cr-file, and the typed flags above")

	setFlagGroup(fs, flagGroupInstance, "wandb-version", "wandb-hostname", "size", "license", "license-file", "retention-policy", "admin-console")
	setFlagGroup(fs, flagGroupNetworking, "gateway-class", "ingress-class", "ingress-name", "add-ingress-annotations", "create-aws-ingress-class", "create-ca", "issuer-name", "custom-ca-cert-file", "custom-ca-configmap")
	setFlagGroup(fs, flagGroupAirgap, "mirror-registry", "insecure-registry", "registry-ca-file", "manifest-repository", "image-pull-secret")
	setFlagGroup(fs, flagGroupStorage, "object-store-storage-size", "objectstore-copies", "bucket-proxy", "create-aws-storage-class")
	setFlagGroup(fs, flagGroupOIDC, "oidc-client-id", "oidc-client-secret", "oidc-issuer-url", "oidc-auth-method", "oidc-session-length")
	setFlagGroup(fs, flagGroupSecurity, "security-allow-user-team-creation", "security-disable-code-saving", "security-allow-anonymous-public-projects", "security-disable-sso-provisioning", "security-insecure-allow-apikey-admin-access", "security-hide-upgrade-banner", "artifact-gc", "data-retention-period")
	setFlagGroup(fs, flagGroupNotifications, "email-sink", "smtp-host", "smtp-port", "smtp-username", "smtp-password", "slack-client-id", "slack-client-secret")
	setFlagGroup(fs, flagGroupProxy, "proxy-http-url", "proxy-https-url", "proxy-http-secret", "proxy-https-secret", "no-proxy")
	setFlagGroup(fs, flagGroupObservability, "observability-mode")
	setFlagGroup(fs, flagGroupAdvanced, "cr-file", "cr-set")

	// Operator-only runs must not enforce dependencies between unused instance flags.
	if cmd.Name() != "operator" {
		markInstanceFlagGroups(cmd)
	}
}

func markInstanceFlagGroups(cmd *cobra.Command) {
	// Only exclusivity is declared here. SMTP and Slack values can be completed by
	// --cr-file, so "required together" rules would reject valid installs; the
	// merge in operator.MergeNotifications checks completeness instead.
	cmd.MarkFlagsMutuallyExclusive("license", "license-file")
	for _, smtp := range []string{"smtp-host", "smtp-port", "smtp-username", "smtp-password"} {
		cmd.MarkFlagsMutuallyExclusive("email-sink", smtp)
	}
	cmd.MarkFlagsMutuallyExclusive("proxy-http-url", "proxy-http-secret")
	cmd.MarkFlagsMutuallyExclusive("proxy-https-url", "proxy-https-secret")
}

func wandbCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "wandb",
		Short: "Manage W&B instances",
		Long:  `Manage W&B instances`,
	}

	cmd.AddCommand(wandbCreateCmd())
	cmd.AddCommand(wandbDestroyCmd())
	cmd.AddCommand(wandbGetCACertCmd())
	cmd.AddCommand(wandbListVersionsCmd())

	return cmd
}

func wandbListVersionsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list-versions",
		Short: "List deployable W&B server versions",
		Long:  `List published W&B server versions (wandb/local Docker Hub tags) at or above the minimum supported version.`,
		// Overrides the deploy-v2 --context requirement: this reads Docker Hub, not a cluster.
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error { return nil },
		RunE: func(cmd *cobra.Command, args []string) error {
			versions, err := serverversion.Available(cmd.Context(), minWandbVersion)
			if err != nil {
				return err
			}
			for _, v := range versions {
				fmt.Println(v)
			}
			return nil
		},
	}
}

func wandbDestroyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "destroy",
		Short: "Destroy an instance of W&B",
		Long:  `Destroy an instance of W&B`,
		RunE: func(cmd *cobra.Command, args []string) error {
			wandbNamespace, _ := cmd.Flags().GetString("wandb-namespace")
			wandbName, _ := cmd.Flags().GetString("wandb-name")

			ctx := context.Background()

			err := destroyWandbCR(ctx, wandbName, wandbNamespace)
			if err != nil {
				return err
			}

			return nil
		},
	}

	return cmd
}

func wandbGetCACertCmd() *cobra.Command {
	var outputDir string

	cmd := &cobra.Command{
		Use:   "get-ca-cert",
		Short: "Write the W&B CA certificate to a local file",
		Long:  `Retrieve the W&B deployment CA certificate and write it to a local file named after the W&B CR`,
		RunE: func(cmd *cobra.Command, args []string) error {
			wandbNamespace, _ := cmd.Flags().GetString("wandb-namespace")
			wandbName, _ := cmd.Flags().GetString("wandb-name")

			outputPath, err := exportWandbCACert(kubectl.GetSecretDataMap, os.WriteFile, wandbName, wandbNamespace, outputDir)
			if err != nil {
				return err
			}

			fmt.Printf("Wrote W&B CA certificate to %s\n", outputPath)
			return nil
		},
	}

	cmd.Flags().StringVar(&outputDir, "output-dir", ".", "Directory to write the CA certificate file")

	return cmd
}

func exportWandbCACert(
	getSecretDataMap func(name string, namespace string) (map[string][]byte, error),
	writeFile func(name string, data []byte, perm os.FileMode) error,
	wandbName string,
	namespace string,
	outputDir string,
) (string, error) {
	secretName := wandbName + "-root-cert"

	secretData, err := getSecretDataMap(secretName, namespace)
	if err != nil {
		return "", fmt.Errorf("failed to retrieve CA secret %q in namespace %q: %w", secretName, namespace, err)
	}

	certData, err := caCertFromSecretData(secretData)
	if err != nil {
		return "", fmt.Errorf("CA certificate does not exist for W&B CR %q: %w", wandbName, err)
	}

	outputPath := filepath.Join(outputDir, wandbName+".crt")
	if err := writeFile(outputPath, certData, 0644); err != nil {
		return "", fmt.Errorf("failed to write CA certificate to %q: %w", outputPath, err)
	}

	return outputPath, nil
}

func caCertFromSecretData(secretData map[string][]byte) ([]byte, error) {
	if certData, ok := secretData["ca.crt"]; ok && len(certData) > 0 {
		return certData, nil
	}

	if certData, ok := secretData["tls.crt"]; ok && len(certData) > 0 {
		return certData, nil
	}

	return nil, errors.New("secret is missing non-empty \"ca.crt\" or \"tls.crt\" data")
}

func wandbCreateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "deploy",
		Short: "Deploy a W&B instance",
		Long:  `Deploy a W&B instance with specified versions and configuration`,
		RunE: func(cmd *cobra.Command, args []string) error {
			f := wandbCRFlagsFrom(cmd)
			obj, err := prepareInstance(cmd, f, true)
			if err != nil {
				return err
			}
			if err := configureKindListener(cmd.Context(), obj.Unstructured, strings.HasPrefix(kubectl.GetContext(), "kind-")); err != nil {
				return err
			}
			return deployWandbCR(cmd.Context(), obj)
		},
	}

	addWandbCRFlags(cmd)
	return cmd
}

type deployOptions struct {
	chart                       operator.OperatorOptions
	setupCluster                bool
	installCertManagerMode      string
	installNginxGatewayMode     string
	installKubeStateMetricsMode string
	enableGatewayAPI            bool
	clusterName                 string
	workers                     int
	kindNodeImage               string
	gatewayCRDURL               string
	skipGatewayCRDs             bool
	allowUnsupportedArch        bool
}

func operatorDeployCmd() *cobra.Command {
	var flags deployOptions
	var operatorImagePullPolicy string
	var includeCR bool

	cmd := &cobra.Command{
		Use:   "operator",
		Short: "Deploy the v2 operator",
		Long: `Deploy the v2 operator with specified versions and configuration.

The W&B instance flags (W&B instance through Egress proxy, plus the raw CR
overrides) only take effect with --include-cr; without it, deploy the instance
afterwards with 'wsm deploy-v2 wandb deploy'. The air-gapped and observability
flags also configure the operator install itself.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := flags
			f := wandbCRFlagsFrom(cmd)
			opts.installNginxGatewayMode = strings.ToLower(strings.TrimSpace(opts.installNginxGatewayMode))
			opts.installCertManagerMode = strings.ToLower(strings.TrimSpace(opts.installCertManagerMode))
			opts.installKubeStateMetricsMode = strings.ToLower(strings.TrimSpace(opts.installKubeStateMetricsMode))
			if err := validateKubeStateMetricsInstallMode(opts.installKubeStateMetricsMode); err != nil {
				return err
			}
			switch opts.installNginxGatewayMode {
			case nginxGatewayInstallModeAuto, nginxGatewayInstallModeTrue, nginxGatewayInstallModeFalse:
			default:
				return fmt.Errorf("invalid --install-nginx-gateway %q (expected: auto, true, false)", opts.installNginxGatewayMode)
			}
			if opts.setupCluster && f.telemetryMode == telemetry.ModeForward {
				endpoint, _ := cmd.Flags().GetString("observability-forward-endpoint")
				if endpoint == "" {
					return errors.New("--observability-mode=forward requires --observability-forward-endpoint")
				}
			}
			operatorPullPolicy, err := operator.ParseImagePullPolicy(operatorImagePullPolicy)
			if err != nil {
				return fmt.Errorf("invalid --operator-image-pull-policy %q (%w)", operatorImagePullPolicy, err)
			}
			if opts.chart.InstallTimeout < 0 {
				return fmt.Errorf("--operator-install-timeout must not be negative: %s", opts.chart.InstallTimeout)
			}
			obj, err := prepareInstance(cmd, f, includeCR)
			if err != nil {
				return err
			}
			if obj != nil {
				f.wandbNamespace = obj.GetNamespace()
			}

			opts.chart.ImagePullPolicy = operatorPullPolicy
			opts.chart.ImagePullSecrets = f.imagePullSecrets
			opts.chart.TelemetryNamespace = f.wandbNamespace
			if f.mirrorRegistry != "" {
				opts.chart.Mirror = &operator.MirrorConfig{
					Host:     strings.TrimRight(f.mirrorRegistry, "/"),
					Insecure: f.insecureRegistry,
					CAFile:   f.registryCAFile,
				}
			}
			deployStart := time.Now()
			if err := performDeploy(cmd, opts, obj); err != nil {
				fmt.Printf("\n✗ Operator install failed: %v\n", err)
				return err
			}
			totalTime := time.Since(deployStart).Round(time.Second)
			fmt.Printf("\n✓ Deployment complete! (%s total)\n\n", totalTime)

			if includeCR {
				fmt.Println("Access your W&B instance:")
				if opts.setupCluster {
					fmt.Printf("  • Kubectl context: %s\n", kubectl.GetContext())
				}
				fmt.Printf("  • Namespace: %s\n", f.wandbNamespace)
				fmt.Printf("  • Status: kubectl get wandb -n %s\n", f.wandbNamespace)
				fmt.Println()
			} else {
				kubeContext, _ := cmd.Flags().GetString("context")
				fmt.Printf("Next: install the W&B instance with 'wsm deploy-v2 wandb deploy --context %s' (add --mirror-registry for an air-gapped install).\n", kubeContext)
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&flags.setupCluster, "setup-k8s-cluster", false, "Setup a Kind cluster before deploying")
	cmd.Flags().StringVar(&flags.clusterName, "cluster-name", "", "Name of the Kind cluster (defaults to the cluster selected by --context)")
	cmd.Flags().IntVar(&flags.workers, "workers", 0, "Number of worker nodes (only used with --setup-k8s-cluster)")
	cmd.Flags().StringVar(&flags.kindNodeImage, "kind-node-image", "", "Kind node image to use, e.g. myreg.example.com/kindest/node:v1.35.1@sha256:... (defaults to the upstream pinned image; only used with --setup-k8s-cluster)")

	cmd.Flags().StringVar(&flags.chart.ChartVersion, "operator-chart-version", defaultOperatorChartVersion, "Operator Chart version, e.g. 2.0.0-beta.10 (a leading v is accepted)")
	cmd.Flags().StringVar(&flags.chart.Namespace, "operator-namespace", "wandb-operators", "Namespace for operator")
	cmd.Flags().DurationVar(&flags.chart.InstallTimeout, "operator-install-timeout", 0, "Helm timeout in seconds, minutes, or hours (for example 30s, 5m, or 1h; 0 uses Helm's default)")
	cmd.Flags().StringVar(&operatorImagePullPolicy, "operator-image-pull-policy", string(corev1.PullIfNotPresent), "Operator image pull policy (Always, IfNotPresent, or Never; case-insensitive)")
	cmd.Flags().StringVar(&flags.installCertManagerMode, "install-cert-manager", certManagerInstallModeAuto, "Cert-manager install mode: auto (detect and reuse existing), true (force install flow), false (skip installation)")
	cmd.Flags().StringVar(&flags.installNginxGatewayMode, "install-nginx-gateway", nginxGatewayInstallModeAuto, "Nginx-gateway-fabric install mode: auto (detect and reuse existing), true (force install flow), false (skip installation)")
	cmd.Flags().StringVar(&flags.installKubeStateMetricsMode, "install-kube-state-metrics", operator.KubeStateMetricsInstallModeFalse, "kube-state-metrics install mode, applied only when --observability-mode=full: false (default; wsm won't install or remove KSM), auto (detect and reuse existing, else install), true (force install)")

	cmd.Flags().BoolVar(&flags.enableGatewayAPI, "enable-gateway-api", true, "Enable Gateway API support for cert-manager")
	cmd.Flags().BoolVar(&includeCR, "include-cr", false, "Also deploy the WeightsAndBiases CR in this run instead of leaving it to 'wsm deploy-v2 wandb deploy'")
	cmd.Flags().StringVar(&flags.gatewayCRDURL, "gateway-api-crd-url", "", "Fetch the Gateway API CRDs from this URL instead of the GitHub default (use a mirrored copy for air-gapped installs)")
	cmd.Flags().BoolVar(&flags.skipGatewayCRDs, "skip-gateway-api-crds", false, "Assume the Gateway API CRDs are already installed; fail instead of fetching them from the internet")
	cmd.Flags().BoolVar(&flags.allowUnsupportedArch, "allow-unsupported-arch", false, "Deploy even if the cluster has non-amd64 nodes. The wandb-operator image is published amd64-only and will crash under emulation on arm64 (e.g. Kind on Apple Silicon); set this only if you know your operator image is multi-arch.")
	cmd.Flags().BoolVar(&flags.chart.OpenShift, "openshift", false, "Enable OpenShift compatibility for the operator and bundled managed-service pods")
	cmd.Flags().BoolVar(&flags.chart.WatchtowerEnableSecretWrites, "watchtower-enable-secret-writes", false, "Let Watchtower write Secrets in the install namespace (broad grant; see docs)")
	cmd.Flags().BoolVar(&flags.chart.WatchtowerEnableDBAdmin, "watchtower-enable-db-admin", false, "Enable Watchtower's email-domain DB migration (irreversible bulk rewrite; see docs)")

	// Chart-only telemetry knobs. These configure the operator's telemetry Helm release, so they
	// belong to `operator` alone — `wandb deploy` only applies the CR and can't honor them.
	cmd.Flags().String("observability-forward-endpoint", "", "OTLP endpoint to forward telemetry to (required when --observability-mode=forward)")
	cmd.Flags().String("observability-otel-secret", "", "Name of the OTEL connection secret (telemetry.otel.secretName; defaults to the chart's wandb-otel-connection; applied when --observability-mode=full|forward)")
	cmd.Flags().String("observability-otel-protocol", "", "OTEL exporter protocol, e.g. http/protobuf or grpc (telemetry.otel.protocol; chart default if unset)")
	cmd.Flags().String("observability-otel-service-name", "", "OTEL service.name resource attribute (telemetry.otel.serviceName; chart default if unset)")
	cmd.Flags().String("observability-otel-resource-attributes", "", "Additional OTEL resource attributes, comma-separated key=value (telemetry.otel.resourceAttributes; chart default if unset)")
	cmd.Flags().String("observability-forward-protocol", "", "OTLP forwarding protocol, e.g. http/protobuf or grpc (telemetry.forwarding.otlp.protocol; only applied when --observability-mode=forward)")
	cmd.Flags().StringToString("observability-forward-headers", nil, "OTLP forwarding headers as key=value pairs, e.g. Authorization=Bearer... (telemetry.forwarding.otlp.headers; only applied when --observability-mode=forward)")

	addWandbCRFlags(cmd)
	fs := cmd.Flags()
	setFlagGroup(fs, flagGroupOperator, "operator-chart-version", "operator-namespace", "operator-install-timeout", "operator-image-pull-policy", "include-cr", "allow-unsupported-arch", "openshift")
	setFlagGroup(fs, flagGroupSharedInfra, "install-cert-manager", "install-nginx-gateway", "install-kube-state-metrics", "enable-gateway-api", "gateway-api-crd-url", "skip-gateway-api-crds")
	setFlagGroup(fs, flagGroupKind, "setup-k8s-cluster", "cluster-name", "workers", "kind-node-image")
	setFlagGroup(fs, flagGroupObservability, "observability-forward-endpoint", "observability-otel-secret", "observability-otel-protocol", "observability-otel-service-name", "observability-otel-resource-attributes", "observability-forward-protocol", "observability-forward-headers")
	setFlagGroup(fs, flagGroupWatchtower, "watchtower-enable-secret-writes", "watchtower-enable-db-admin")

	cmd.AddCommand(operatorOpenShiftStatusCmd())
	cmd.AddCommand(operatorKubeStateMetricsStatusCmd())
	cmd.AddCommand(operatorDestroyCmd())
	return cmd
}

// operatorDestroyCmd uninstalls the operator; the --include-* flags opt into removing
// the shared cert-manager, nginx-gateway, and kube-state-metrics releases too.
func operatorDestroyCmd() *cobra.Command {
	var includeCertManager bool
	var includeNginxGateway bool
	var includeKubeStateMetrics bool

	cmd := &cobra.Command{
		Use:   "destroy",
		Short: "Uninstall the v2 operator (optionally cert-manager, nginx-gateway, and kube-state-metrics too)",
		Long:  `Uninstall the wandb-operator Helm release. cert-manager, nginx-gateway, and kube-state-metrics are shared infrastructure and are left in place unless --include-cert-manager / --include-nginx-gateway / --include-kube-state-metrics are set. Use 'wsm cluster cleanup' to remove everything wsm deployed, including W&B CRs.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			operatorNamespace, _ := cmd.Flags().GetString("operator-namespace")
			ctx := context.Background()

			fmt.Printf("→ Deleting W&B operator in namespace '%s'...\n", operatorNamespace)
			removed, err := operator.DeleteOperator(ctx, operatorNamespace)
			if err != nil {
				return err
			}
			if err := kubectl.DeleteDeploymentMarker(ctx, operatorNamespace, "operator"); err != nil {
				fmt.Printf("  ✗ Failed to remove operator marker in %s: %v\n", operatorNamespace, err)
			}
			if removed {
				fmt.Println("✓ Operator uninstalled")
			} else {
				fmt.Printf("! No W&B operator found in namespace '%s'; nothing to uninstall\n", operatorNamespace)
			}

			// All markers live in the operator namespace's ConfigMap.
			if includeCertManager {
				fmt.Println("→ Deleting cert-manager...")
				cmRemoved, err := operator.DeleteCertManager(ctx)
				if err != nil {
					return err
				}
				if err := kubectl.DeleteDeploymentMarker(ctx, operatorNamespace, "cert-manager"); err != nil {
					return fmt.Errorf("failed to remove cert-manager marker in %s: %w", operatorNamespace, err)
				}
				if cmRemoved {
					fmt.Println("✓ cert-manager uninstalled")
				} else {
					fmt.Println("! No cert-manager release found; nothing to uninstall")
				}
			}

			if includeNginxGateway {
				fmt.Println("→ Deleting nginx-gateway...")
				ngRemoved, err := operator.DeleteNginxGateway(ctx)
				if err != nil {
					return err
				}
				if err := kubectl.DeleteDeploymentMarker(ctx, operatorNamespace, "nginx-gateway"); err != nil {
					return fmt.Errorf("failed to remove nginx-gateway marker in %s: %w", operatorNamespace, err)
				}
				if ngRemoved {
					fmt.Println("✓ nginx-gateway uninstalled")
				} else {
					fmt.Println("! No nginx-gateway release found; nothing to uninstall")
				}
			}

			// Only remove KSM if wsm installed it (marker present) — never a customer's
			// pre-existing instance, which is never marked.
			if includeKubeStateMetrics {
				hasMarker, err := kubectl.HasDeploymentMarker(ctx, operatorNamespace, "kube-state-metrics")
				if err != nil {
					return err
				}
				if !hasMarker {
					fmt.Println("! kube-state-metrics is not wsm-managed in this operator namespace; leaving it in place")
				} else {
					fmt.Println("→ Deleting kube-state-metrics...")
					ksmRemoved, err := operator.DeleteKubeStateMetrics(ctx)
					if err != nil {
						return err
					}
					if err := kubectl.DeleteDeploymentMarker(ctx, operatorNamespace, "kube-state-metrics"); err != nil {
						return fmt.Errorf("failed to remove kube-state-metrics marker in %s: %w", operatorNamespace, err)
					}
					if ksmRemoved {
						fmt.Println("✓ kube-state-metrics uninstalled")
					} else {
						fmt.Println("! No kube-state-metrics release found; nothing to uninstall")
					}
				}
			}

			return nil
		},
	}

	cmd.Flags().String("operator-namespace", "wandb-operators", "Namespace where the operator is installed")
	cmd.Flags().BoolVar(&includeCertManager, "include-cert-manager", false, "Also uninstall the cert-manager Helm release")
	cmd.Flags().BoolVar(&includeNginxGateway, "include-nginx-gateway", false, "Also uninstall the nginx-gateway-fabric Helm release")
	cmd.Flags().BoolVar(&includeKubeStateMetrics, "include-kube-state-metrics", false, "Also uninstall the kube-state-metrics Helm release (only if wsm installed it)")
	return cmd
}

func operatorOpenShiftStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "openshift-status",
		Short: "Report whether OpenShift mode is enabled on the installed operator",
		RunE: func(cmd *cobra.Command, args []string) error {
			operatorNamespace, _ := cmd.Flags().GetString("operator-namespace")

			cfg, err := operator.GetOperatorOpenShiftConfig(operatorNamespace)
			if err != nil {
				return err
			}
			if cfg == nil {
				fmt.Printf("Operator is not installed in namespace %q.\n", operatorNamespace)
				return nil
			}

			fmt.Printf("OpenShift mode: %v\n", cfg.Enabled)
			fmt.Printf("  Operator OPENSHIFT env set: %v\n", cfg.OperatorEnvSet)
			if len(cfg.AdjustedOperators) > 0 {
				fmt.Printf("  Adjusted operators: %s\n", strings.Join(cfg.AdjustedOperators, ", "))
			}
			return nil
		},
	}

	cmd.Flags().String("operator-namespace", "wandb-operators", "Namespace where the operator is installed")
	return cmd
}

// operatorKubeStateMetricsStatusCmd reports every KSM in the cluster and whether wsm
// installed it, so an operator can confirm the telemetry stack has its kube_* source.
func operatorKubeStateMetricsStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "kube-state-metrics-status",
		Short: "Report kube-state-metrics installs in the cluster and whether wsm manages them",
		RunE: func(cmd *cobra.Command, args []string) error {
			operatorNamespace, _ := cmd.Flags().GetString("operator-namespace")
			ctx := context.Background()

			status, err := operator.GetKubeStateMetricsStatus(ctx)
			if err != nil {
				return err
			}

			// A specific --operator-namespace scopes the ownership check to that
			// namespace; unset, scan every namespace so a KSM installed by an operator
			// anywhere (or none) is still attributed correctly.
			var ownerNamespaces []string
			if operatorNamespace != "" {
				has, err := kubectl.HasDeploymentMarker(ctx, operatorNamespace, "kube-state-metrics")
				if err != nil {
					return err
				}
				if has {
					ownerNamespaces = []string{operatorNamespace}
				}
			} else if ownerNamespaces, err = kubectl.FindNamespacesWithMarker(ctx, "kube-state-metrics"); err != nil {
				return err
			}

			fmt.Printf("Installed: %v\n", status.Installed)
			if !status.Installed {
				fmt.Println("  No kube-state-metrics found in any namespace.")
				return nil
			}
			if len(status.Instances) > 1 {
				fmt.Printf("  ⚠ %d instances found — duplicate kube_* metrics likely double-count series.\n", len(status.Instances))
			}
			for _, in := range status.Instances {
				fmt.Printf("  • %s/%s\n", in.Namespace, in.Name)
				fmt.Printf("      image:    %s\n", in.Image)
				fmt.Printf("      ready:    %v (%s)\n", in.Ready, in.Replicas)
			}
			if len(ownerNamespaces) > 0 {
				fmt.Printf("Managed by wsm: yes (marker in namespace %s)\n", strings.Join(ownerNamespaces, ", "))
			} else {
				fmt.Println("Managed by wsm: no (pre-existing / not installed by wsm)")
			}
			return nil
		},
	}

	cmd.Flags().String("operator-namespace", "", "Operator namespace to check for the wsm ownership marker; empty scans all namespaces")
	return cmd
}

// checkOperatorArch fails fast when the target cluster has nodes the
// wandb-operator image can't run on. The operator image is published amd64-only
// today; scheduling it onto an arm64 node (e.g. a Kind cluster on an Apple
// Silicon Mac) runs the crd-installer under qemu emulation, where it SIGSEGVs
// and wedges the install with no obvious cause. We inspect the live nodes
// (rather than the host arch) so the common "arm64 laptop → remote amd64
// cluster" workflow is not blocked. A probe failure is non-fatal: if we can't
// read the nodes we let the install proceed rather than guess.
func checkOperatorArch(ctx context.Context, operatorImageTag string, allowUnsupported bool) error {
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return nil
	}
	nodes, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil || len(nodes.Items) == 0 {
		return nil
	}

	var unsupported []string
	for _, n := range nodes.Items {
		arch := n.Labels["kubernetes.io/arch"]
		if arch == "" {
			arch = n.Status.NodeInfo.Architecture
		}
		if arch != "" && arch != "amd64" {
			unsupported = append(unsupported, fmt.Sprintf("%s (%s)", n.Name, arch))
		}
	}
	if len(unsupported) == 0 {
		return nil
	}

	msg := fmt.Sprintf(
		"the wandb-operator image (%s) is published amd64-only, but the cluster has non-amd64 node(s): %s.\n"+
			"  On arm64 (e.g. Kind on an Apple Silicon Mac) the operator runs under qemu emulation and crashes (SIGSEGV in crd-installer).\n"+
			"  Use an amd64 host/cluster, or run against a remote amd64 cluster.",
		operatorImageTag, strings.Join(unsupported, ", "))

	if allowUnsupported {
		fmt.Printf("⚠ %s\n  Continuing anyway because --allow-unsupported-arch was set.\n", msg)
		return nil
	}
	return fmt.Errorf("%s\n  Pass --allow-unsupported-arch to override (only if you know your operator image is multi-arch)", msg)
}

func performDeploy(cmd *cobra.Command, opts deployOptions, obj *preparedInstance) error {
	ctx := cmd.Context()
	chart := &opts.chart
	mirror := chart.Mirror
	if len(validation.IsDNS1123Label(chart.TelemetryNamespace)) != 0 || len(validation.IsDNS1123Label(chart.Namespace)) != 0 {
		return errors.New("invalid Operator or telemetry namespace")
	}

	kindPorts := strings.HasPrefix(kubectl.GetContext(), "kind-")
	if opts.setupCluster {
		if err := opts.setupKind(ctx, cmd.Flags().Changed("cluster-name")); err != nil {
			return err
		}
		kindPorts = true
	}

	previous, err := operator.InstalledOperatorValues(chart.Namespace)
	if err != nil {
		return err
	}
	changed := cmd.Flags().Changed
	installed, _ := previous["telemetry"].(map[string]any)
	installedConfig := telemetry.ParseValues(installed)
	telemetryConfig, err := telemetryConfigFrom(cmd, installedConfig)
	if err != nil {
		return err
	}
	if !changed("openshift") {
		if profile, ok := previous["openshift"].(map[string]any); ok {
			chart.OpenShift, _ = profile["enabled"].(bool)
		}
	}
	if installedConfig.Mode != telemetry.ModeOff {
		ns, present := installed["namespace"].(string)
		if !present {
			ns = "wandb"
		} else if ns == "" {
			ns = chart.Namespace
		}
		if len(validation.IsDNS1123Label(ns)) != 0 {
			return errors.New("invalid installed telemetry namespace")
		}
		if ns != chart.TelemetryNamespace && (obj != nil || changed("wandb-namespace")) {
			fmt.Printf("Keeping shared telemetry in %s. Metric and log collection may not cover %s.\n", ns, chart.TelemetryNamespace)
		}
		chart.TelemetryNamespace = ns
	}
	manageKubeStateMetrics := opts.installKubeStateMetricsMode != operator.KubeStateMetricsInstallModeFalse
	installKubeStateMetrics := manageKubeStateMetrics && telemetryConfig.Mode == telemetry.ModeFull
	if changed("install-kube-state-metrics") || previous == nil {
		telemetryConfig.ScrapeKubeStateMetrics = installKubeStateMetrics
	}
	chart.Telemetry = telemetryConfig
	installOperator, err := operator.PrepareOperator(ctx, *chart, previous, changed)
	if err != nil {
		return err
	}

	currentStep, totalSteps := 1, 1 // The operator is always installed.
	if opts.installNginxGatewayMode != nginxGatewayInstallModeFalse {
		totalSteps++
	}
	if opts.installCertManagerMode != certManagerInstallModeFalse {
		totalSteps++
	}
	if installKubeStateMetrics {
		totalSteps++
	}
	if obj != nil {
		totalSteps++
	}

	// Step: Ensure nginx-gateway-fabric
	var nginxGateway operator.NginxGatewayResult
	if opts.installNginxGatewayMode != nginxGatewayInstallModeFalse {
		fmt.Printf("[%d/%d] Ensuring nginx-gateway-fabric...", currentStep, totalSteps)
		nginxGateway, err = opts.ensureNginxGateway(ctx, kindPorts)
		if err != nil {
			return err
		}
		currentStep++
	}

	// A fresh install needs the nginx port mapping before selecting a listener.
	if obj != nil {
		if err := configureKindListener(ctx, obj.Unstructured, kindPorts); err != nil {
			return err
		}
	}

	// Step: Ensure cert-manager
	if opts.installCertManagerMode != certManagerInstallModeFalse {
		fmt.Printf("[%d/%d] Ensuring cert-manager...", currentStep, totalSteps)
		if err := opts.ensureCertManager(ctx); err != nil {
			return err
		}
		currentStep++
	}

	if installKubeStateMetrics {
		fmt.Printf("[%d/%d] Ensuring kube-state-metrics...", currentStep, totalSteps)
		currentStep++
	}
	ksmOwned, err := opts.ensureKubeStateMetrics(ctx, installKubeStateMetrics)
	if err != nil {
		return err
	}

	// Create the operator namespace before recording ownership.
	if err := operator.CreateNamespace(ctx, chart.Namespace); err != nil {
		return err
	}

	// Mark KSM before the operator install (which can fail on the webhook race), so a
	// crash can't strand a wsm-installed KSM unmarked and thus unremovable later.
	if ksmOwned {
		if err := kubectl.AddDeploymentMarker(ctx, chart.Namespace, "kube-state-metrics"); err != nil {
			return err
		}
	}

	if err := checkOperatorArch(ctx, chart.ChartVersion, opts.allowUnsupportedArch); err != nil {
		return err
	}

	// Deploy the W&B operator.
	fmt.Printf("[%d/%d] Deploying Required operators...", currentStep, totalSteps)
	start := time.Now()

	if err := installOperator(); err != nil {
		fmt.Println(" ✗")
		return err
	}

	// For an HTTPS mirror with a self-signed / internal CA, mount that CA into the
	// operator so its in-cluster server-manifest fetch trusts the registry. Done
	// before WaitForOperator so the wait observes the rolled (CA-trusting) pod.
	if mirror != nil && mirror.CAFile != "" {
		if err := operator.InjectRegistryCAIntoOperator(ctx, chart.Namespace, mirror.CAFile); err != nil {
			fmt.Println(" ✗")
			return err
		}
	}

	operatorReadinessTimeout := 5 * time.Minute
	if chart.InstallTimeout > 0 {
		operatorReadinessTimeout = chart.InstallTimeout
	}
	if err := operator.WaitForOperator(ctx, chart.Namespace, operatorReadinessTimeout); err != nil {
		fmt.Println(" ✗")
		return err
	}

	// Add to the marker rather than overwrite it: a re-run that skips a component
	// (e.g. --install-nginx-gateway=false) leaves an earlier install in place, so
	// wsm must keep owning it or cluster cleanup would strand it.
	markers := []string{"cert-manager", "operator"}
	if nginxGateway.WsmOwned {
		markers = append(markers, "nginx-gateway")
	}
	for _, component := range markers {
		if err := kubectl.AddDeploymentMarker(ctx, chart.Namespace, component); err != nil {
			fmt.Println(" ✗")
			return err
		}
	}

	fmt.Printf(" ✓ (%s)\n", time.Since(start).Round(time.Second))
	currentStep++

	if obj != nil {
		fmt.Printf("[%d/%d] Creating W&B instance...", currentStep, totalSteps)
		start = time.Now()

		err := deployWandbCR(ctx, obj)
		if err != nil {
			return err
		}

		fmt.Printf(" ✓ (%s)\n", time.Since(start).Round(time.Second))
	}

	return nil
}

func (opts deployOptions) setupKind(ctx context.Context, nameSet bool) error {
	contextName := kubectl.GetContext()
	clusterName, create, err := resolveKindSetup(ctx, contextName, opts.clusterName, nameSet)
	if err != nil {
		return err
	}
	if !create {
		fmt.Printf("Reusing Kind cluster %q via context %q.\n", clusterName, contextName)
		return nil
	}
	fmt.Printf("Setting up cluster (%d workers)...", opts.workers)
	start := time.Now()

	// When the user supplied --mirror-registry --insecure-registry on the
	// combined --setup-k8s-cluster path, treat that host as insecure for
	// the new Kind node's containerd too — otherwise kubelet would default
	// to HTTPS and ImagePullBackOff on every chart pod.
	insecureRegistryHost := ""
	if mirror := opts.chart.Mirror; mirror != nil && mirror.Insecure {
		insecureRegistryHost = mirror.Host
	}
	if err := kind.CreateCluster(ctx, clusterName, opts.workers, 8080, 8443, opts.kindNodeImage, insecureRegistryHost); err != nil {
		return err
	}

	// Kind has now written the context. Verify it before the first Kubernetes write.
	cfg, err := kubectl.LoadKubeconfig()
	if err != nil {
		return err
	}
	address, err := kubeContextAddress(cfg, contextName)
	if err != nil {
		return err
	}
	if err := verifyKindAddress(contextName, address, clusterName); err != nil {
		return err
	}
	kubectl.ResetClients()
	if err := initializeKindCluster(ctx, clusterName); err != nil {
		return err
	}
	fmt.Printf(" ✓ (%s)\n", time.Since(start).Round(time.Second))
	return nil
}

// resolveKindSetup checks the selected cluster before setup can change it.
func resolveKindSetup(ctx context.Context, contextName, clusterName string, nameSet bool) (string, bool, error) {
	cfg, err := kubectl.LoadKubeconfig()
	if err != nil {
		return "", false, err
	}
	contextCluster, kindContext := strings.CutPrefix(contextName, "kind-")
	kindContext = kindContext && contextCluster != ""
	if nameSet && clusterName == "" {
		return "", false, errors.New("--cluster-name must not be empty")
	}
	selected := cfg.Contexts[contextName]
	if selected == nil {
		if !kindContext || (nameSet && clusterName != contextCluster) {
			return "", false, fmt.Errorf("cannot create Kind context %q; use --context kind-<name> with a matching --cluster-name", contextName)
		}
		clusterName = contextCluster
	}

	clusters, err := kind.ListClusters()
	if err != nil {
		return "", false, err
	}
	if selected == nil {
		if slices.Contains(clusters, clusterName) {
			return "", false, fmt.Errorf("context %q is missing for existing Kind cluster %q; run kind export kubeconfig --name %s", contextName, clusterName, clusterName)
		}
		return clusterName, true, nil
	}

	address, err := kubeContextAddress(cfg, contextName)
	if err != nil {
		return "", false, err
	}
	if !nameSet {
		// An existing context selects a Kind cluster by address, even if it uses an alias.
		var lookupErrors []error
		for _, name := range clusters {
			kindAddress, err := kind.APIServerAddress(name)
			if err != nil {
				lookupErrors = append(lookupErrors, err)
				continue
			}
			if address == kindAddress {
				return name, false, nil
			}
		}
		if len(lookupErrors) > 0 {
			return "", false, fmt.Errorf("could not verify Kind cluster for context %q at %s: %w", contextName, address, errors.Join(lookupErrors...))
		}
		if !kindContext || slices.Contains(clusters, contextCluster) {
			return "", false, fmt.Errorf("context %q at %s does not point to a local Kind cluster", contextName, address)
		}
		clusterName = contextCluster
	}

	if slices.Contains(clusters, clusterName) {
		return clusterName, false, verifyKindAddress(contextName, address, clusterName)
	}
	// Kind can replace its own stale context for a deleted cluster. A live
	// address or an entry that Kind would not have generated must be left alone.
	if kindContext && clusterName == contextCluster && selected.Cluster == contextName &&
		selected.AuthInfo == contextName && staleKindAddress(ctx, address) {
		fmt.Printf("Recreating Kind cluster %q for stale context %q.\n", clusterName, contextName)
		return clusterName, true, nil
	}
	return "", false, fmt.Errorf("context %q points to %s but Kind cluster %q does not exist; refusing to replace the context", contextName, address, clusterName)
}

func kubeContextAddress(cfg *clientcmdapi.Config, contextName string) (string, error) {
	if cfg.Contexts[contextName] == nil {
		return "", fmt.Errorf("context %q was not found in kubeconfig", contextName)
	}
	clientConfig := clientcmd.NewNonInteractiveClientConfig(*cfg, contextName, &clientcmd.ConfigOverrides{}, nil)
	config, err := clientConfig.ClientConfig()
	if err != nil {
		return "", fmt.Errorf("read context %q: %w", contextName, err)
	}
	address, err := url.Parse(config.Host)
	if err != nil || address.Hostname() == "" || (address.Scheme != "http" && address.Scheme != "https") ||
		address.User != nil || address.RawQuery != "" || address.Fragment != "" {
		return "", fmt.Errorf("context %q has an invalid Kubernetes API address", contextName)
	}
	return strings.TrimRight(address.String(), "/"), nil
}

func verifyKindAddress(contextName, address, clusterName string) error {
	kindAddress, err := kind.APIServerAddress(clusterName)
	if err != nil {
		return err
	}
	if address != kindAddress {
		return fmt.Errorf("context %q points to %s, but Kind cluster %q uses %s; select a context for that cluster", contextName, address, clusterName, kindAddress)
	}
	return nil
}

func staleKindAddress(ctx context.Context, address string) bool {
	server, err := url.Parse(address)
	if err != nil || server.Scheme != "https" || server.Port() == "" || server.Path != "" || !net.ParseIP(server.Hostname()).IsLoopback() {
		return false
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", server.Host)
	if err == nil {
		_ = conn.Close()
		return false
	}
	return errors.Is(err, syscall.ECONNREFUSED)
}

func (opts deployOptions) ensureNginxGateway(ctx context.Context, kindPorts bool) (operator.NginxGatewayResult, error) {
	start := time.Now()

	nginxGateway, err := operator.InstallNginxGatewayWithKindPorts(ctx, opts.installNginxGatewayMode == nginxGatewayInstallModeAuto, opts.chart.Mirror, opts.gatewayCRDURL, opts.skipGatewayCRDs, kindPorts)
	if err != nil {
		fmt.Println(" ✗")
		return nginxGateway, err
	}

	if err := operator.WaitForNginxGateway(ctx, 5*time.Minute); err != nil {
		fmt.Println(" ✗")
		return nginxGateway, err
	}

	fmt.Printf(" ✓ (%s)\n", time.Since(start).Round(time.Second))
	if nginxGateway.Reused && nginxGateway.Outdated {
		if nginxGateway.WsmOwned {
			fmt.Printf("  ! Reused existing nginx-gateway-fabric %s; wsm pins %s. Rerun with --install-nginx-gateway true to upgrade it.\n", nginxGateway.Version, operator.NginxGatewayVersion)
		} else {
			fmt.Printf("  ! Reused nginx-gateway-fabric %s, which wsm did not install; wsm pins %s. Upgrade it through the tool that installed it: see docs/operations/managing.md#upgrade-nginx-gateway-fabric\n", nginxGateway.Version, operator.NginxGatewayVersion)
		}
	}
	return nginxGateway, nil
}

func (opts deployOptions) ensureCertManager(ctx context.Context) error {
	start := time.Now()

	switch opts.installCertManagerMode {
	case certManagerInstallModeAuto:
		if err := operator.InstallCertManager(ctx, opts.enableGatewayAPI, true, opts.chart.Mirror); err != nil {
			fmt.Println(" ✗")
			return err
		}
	case certManagerInstallModeTrue:
		if err := operator.InstallCertManager(ctx, opts.enableGatewayAPI, false, opts.chart.Mirror); err != nil {
			fmt.Println(" ✗")
			return err
		}
	case certManagerInstallModeFalse:
		// Skip installation and only verify cert-manager readiness below.
	default:
		fmt.Println(" ✗")
		return fmt.Errorf("invalid --install-cert-manager value %q (expected: auto, true, false)", opts.installCertManagerMode)
	}

	if err := operator.WaitForCertManager(ctx, 5*time.Minute); err != nil {
		fmt.Println(" ✗")
		return err
	}

	fmt.Printf(" ✓ (%s)\n", time.Since(start).Round(time.Second))
	return nil
}

func (opts deployOptions) ensureKubeStateMetrics(ctx context.Context, install bool) (bool, error) {
	// ksmOwned is seeded from the marker so a prior install's ownership survives re-runs;
	// a customer's own KSM is never marked, so never owned.
	ksmOwned, err := kubectl.HasDeploymentMarker(ctx, opts.chart.Namespace, "kube-state-metrics")
	if err != nil {
		return false, err
	}
	if install {
		start := time.Now()

		auto := opts.installKubeStateMetricsMode == operator.KubeStateMetricsInstallModeAuto
		installed, err := operator.InstallKubeStateMetrics(ctx, auto, opts.chart.Mirror, opts.chart.OpenShift)
		if err != nil {
			fmt.Println(" ✗")
			return false, err
		}
		if installed {
			if err := operator.WaitForKubeStateMetrics(ctx, 5*time.Minute); err != nil {
				fmt.Println(" ✗")
				return false, err
			}
			ksmOwned = true
		}

		fmt.Printf(" ✓ (%s)\n", time.Since(start).Round(time.Second))
	} else if opts.installKubeStateMetricsMode != operator.KubeStateMetricsInstallModeFalse && ksmOwned {
		// Downgraded from full: uninstall the KSM wsm installed so no orphan remains.
		// Gated on ownership, so a customer's own KSM is never touched.
		fmt.Print("→ Removing kube-state-metrics (observability-mode no longer full)...")
		if _, err := operator.DeleteKubeStateMetrics(ctx); err != nil {
			fmt.Println(" ✗")
			return false, err
		}
		// Release ownership right away so a later step failing can't leave the marker
		// claiming a KSM we already uninstalled.
		if err := kubectl.DeleteDeploymentMarker(ctx, opts.chart.Namespace, "kube-state-metrics"); err != nil {
			fmt.Println(" ✗")
			return false, err
		}
		ksmOwned = false
		fmt.Println(" ✓")
	} else if opts.chart.Telemetry.Mode == telemetry.ModeFull && !opts.chart.Telemetry.ScrapeKubeStateMetrics {
		// full telemetry but KSM disabled: warn that kube_* metrics won't be collected.
		fmt.Println("→ Skipping kube-state-metrics (--install-kube-state-metrics=false); kube_* metrics won't be collected")
	}
	return ksmOwned, nil
}

func destroyWandbCR(ctx context.Context, name string, namespace string) error {
	hasMarker, err := kubectl.HasDeploymentMarker(ctx, namespace, "wandb-cr")
	if err != nil {
		return err
	}

	if !hasMarker {
		return errors.New("no wsm deployment marker found - W&B instance may not be managed by wsm")
	}

	// The marker is per namespace, not per CR, so check the named CR exists before
	// touching it: a misspelled --wandb-name must not drop the marker that the real
	// instance still needs.
	crs, err := operator.ListCRs(ctx, namespace)
	if err != nil {
		return fmt.Errorf("failed to list W&B CRs in namespace %q: %w", namespace, err)
	}
	if !slices.Contains(crs, name) {
		return fmt.Errorf("no W&B instance %q in namespace %q (found: %s)", name, namespace, strings.Join(crs, ", "))
	}

	if err := operator.DeleteCR(ctx, name, namespace); err != nil {
		return fmt.Errorf("failed to delete W&B CR: %w", err)
	}

	// Keep the marker while other wsm-deployed instances remain in the namespace.
	if remaining := slices.DeleteFunc(crs, func(n string) bool { return n == name }); len(remaining) > 0 {
		fmt.Printf("Keeping the deployment marker in %q: other W&B instances remain (%s)\n", namespace, strings.Join(remaining, ", "))
		return nil
	}

	if err := kubectl.DeleteDeploymentMarker(ctx, namespace, "wandb-cr"); err != nil {
		return fmt.Errorf("failed to delete deployment marker: %w", err)
	}

	return nil
}

func configureKindListener(ctx context.Context, obj *unstructured.Unstructured, kindPorts bool) error {
	var cr v2.WeightsAndBiases
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &cr); err != nil {
		return err
	}
	n := cr.Spec.Networking
	if n.Mode != v2.NetworkingModeGatewayAPI || n.GatewayAPI == nil {
		return nil
	}
	g := n.GatewayAPI.Gateway
	if !g.Managed {
		return nil
	}
	implicit := func() error {
		if len(g.Listeners) == 0 && n.GatewayAPI.ListenerName != nil && *n.GatewayAPI.ListenerName != "http" {
			return errors.New("the default Gateway listener is named http; supply a matching listener in YAML")
		}
		return nil
	}
	if !kindPorts || g.GatewayClassName == nil || *g.GatewayClassName != "nginx" {
		return implicit()
	}
	if len(g.Listeners) > 0 {
		for _, l := range g.Listeners {
			var node int
			switch l.Port {
			case kind.HTTPListenerPort:
				node = kind.HTTPNodePort
			case kind.HTTPSListenerPort:
				node = kind.HTTPSNodePort
			default:
				continue
			}
			if _, err := operator.KindGatewayPort(ctx, cr.Namespace, cr.Name, int(l.Port), node); err != nil {
				return err
			}
		}
		return nil
	}
	u, err := url.Parse(cr.Spec.Wandb.Hostname)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("the Kind nginx listener requires an http:// or https:// W&B hostname")
	}
	listener, node := kind.HTTPListenerPort, kind.HTTPNodePort
	if u.Scheme == "https" {
		listener, node = kind.HTTPSListenerPort, kind.HTTPSNodePort
	}
	ok, err := operator.KindGatewayPort(ctx, cr.Namespace, cr.Name, listener, node)
	if err != nil {
		return err
	}
	if !ok {
		return implicit()
	}
	if port := u.Port(); port != "" && port != strconv.Itoa(listener) {
		fmt.Fprintf(os.Stderr, "Kind: keeping URL port %s with internal Gateway listener %d. Verify the cluster maps host port %s to node port %d.\n", port, listener, port, node)
	}
	name := "http" // Operator default for both protocols.
	if n.GatewayAPI.ListenerName != nil {
		name = *n.GatewayAPI.ListenerName
	}
	return unstructured.SetNestedSlice(obj.Object, []any{map[string]any{
		"name": name, "protocol": strings.ToUpper(u.Scheme), "hostname": u.Hostname(), "port": int64(listener),
	}}, "spec", "networking", "gatewayAPI", "gateway", "listeners")
}

func deployWandbCR(ctx context.Context, obj *preparedInstance) error {
	if err := operator.CreateNamespace(ctx, obj.GetNamespace()); err != nil {
		return err
	}

	if obj.createCA {
		err := createCAIssuer(ctx, obj.GetName(), obj.GetNamespace())
		if err != nil {
			return fmt.Errorf("failed to create CA issuer: %w", err)
		}
	}

	if obj.awsIngressClass != "" {
		err := createDefaultAwsIngressClass(ctx, obj.awsIngressClass)
		if err != nil {
			return fmt.Errorf("failed to create AWS ingress class: %w", err)
		}
	}

	if obj.createAWSStorageClass {
		err := createDefaultAwsStorageClass(ctx)
		if err != nil {
			return fmt.Errorf("failed to create AWS storage class: %w", err)
		}
	}

	if err := operator.ApplyPreparedCR(ctx, obj.Unstructured); err != nil {
		fmt.Println(" ✗")
		return err
	}

	if err := kubectl.AddDeploymentMarker(ctx, obj.GetNamespace(), "wandb-cr"); err != nil {
		fmt.Println(" ✗")
		return err
	}
	return nil
}

func performCreateCluster(ctx context.Context, clusterName string, workers int, httpPort int32, httpsPort int32, nodeImage string, insecureRegistryHost string) error {
	exists, err := kind.ClusterExists(ctx, clusterName)
	if err != nil {
		fmt.Println(" ✗")
		return fmt.Errorf("failed to check if cluster exists: %w", err)
	}

	if !exists {
		if err := kind.CreateCluster(ctx, clusterName, workers, httpPort, httpsPort, nodeImage, insecureRegistryHost); err != nil {
			fmt.Println(" ✗")
			return err
		}

		kind.SetKubectlContext(ctx, clusterName)
		kubectl.ResetClients()

		return initializeKindCluster(ctx, clusterName)
	}
	return nil
}

func initializeKindCluster(ctx context.Context, clusterName string) error {
	if err := kind.InstallMetricsServer(ctx); err != nil {
		fmt.Println(" ✗")
		return err
	}

	if err := kubectl.CreateDeploymentMarker(ctx, clusterName, "default", "kind-cluster"); err != nil {
		fmt.Println(" ✗")
		return err
	}

	if err := waitForAllClusterPodsReady(ctx, 5*time.Minute); err != nil {
		fmt.Println(" ✗")
		return err
	}
	return nil
}

func waitForAllClusterPodsReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		allReady, _, err := clusterPodsReady(ctx)
		if err == nil && allReady {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}

	_, notReadyPods, err := clusterPodsReady(ctx)
	if err != nil {
		return fmt.Errorf("timed out waiting for all cluster pods to become ready within %s: %w", timeout, err)
	}

	if len(notReadyPods) == 0 {
		return fmt.Errorf("timed out waiting for all cluster pods to become ready within %s", timeout)
	}

	return fmt.Errorf(
		"timed out waiting for all cluster pods to become ready within %s; not ready pods: %s",
		timeout,
		strings.Join(notReadyPods, ", "),
	)
}

func clusterPodsReady(ctx context.Context) (bool, []string, error) {
	_, cs, err := kubectl.GetClientset()
	if err != nil {
		return false, nil, err
	}

	pods, err := cs.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, nil, err
	}

	notReadyPods := make([]string, 0)
	for _, pod := range pods.Items {
		if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded {
			continue
		}

		if !isPodReady(pod.Status.Conditions) {
			notReadyPods = append(notReadyPods, fmt.Sprintf("%s/%s", pod.Namespace, pod.Name))
		}
	}

	return len(notReadyPods) == 0, notReadyPods, nil
}

func isPodReady(conditions []corev1.PodCondition) bool {
	for _, condition := range conditions {
		if condition.Type == corev1.PodReady {
			return condition.Status == corev1.ConditionTrue
		}
	}

	return false
}

func createCAIssuer(ctx context.Context, wandbName string, namespace string) error {
	selfSignedIssuerName := wandbName + "-selfsigned-issuer"
	rootCertName := wandbName + "-root-cert"
	caIssuerName := wandbName + "-ca-issuer"

	selfSignedIssuer := certmanagerv1.Issuer{
		ObjectMeta: metav1.ObjectMeta{
			Name:      selfSignedIssuerName,
			Namespace: namespace,
		},
		Spec: certmanagerv1.IssuerSpec{
			IssuerConfig: certmanagerv1.IssuerConfig{
				SelfSigned: &certmanagerv1.SelfSignedIssuer{},
			},
		},
	}
	rootCert := certmanagerv1.Certificate{
		ObjectMeta: metav1.ObjectMeta{
			Name:      rootCertName,
			Namespace: namespace,
		},
		Spec: certmanagerv1.CertificateSpec{
			SecretName: rootCertName,
			IsCA:       true,
			CommonName: "wandb-ca",
			Duration:   &metav1.Duration{Duration: 8760 * 24 * time.Hour},
			IssuerRef: certmanagermetav1.IssuerReference{
				Name:  selfSignedIssuerName,
				Kind:  "Issuer",
				Group: "cert-manager.io",
			},
		},
	}
	caIssuer := certmanagerv1.Issuer{
		ObjectMeta: metav1.ObjectMeta{
			Name:      caIssuerName,
			Namespace: namespace,
		},
		Spec: certmanagerv1.IssuerSpec{
			IssuerConfig: certmanagerv1.IssuerConfig{
				CA: &certmanagerv1.CAIssuer{
					SecretName: rootCertName,
				},
			},
		},
	}

	if err := kubectl.ApplyIssuer(ctx, &selfSignedIssuer); err != nil {
		return err
	}
	if err := kubectl.ApplyCertificate(ctx, &rootCert); err != nil {
		return err
	}
	if err := kubectl.ApplyIssuer(ctx, &caIssuer); err != nil {
		return err
	}

	return nil
}

func createDefaultAwsIngressClass(ctx context.Context, ingressClass string) error {
	awsIngressClassParams := map[string]interface{}{
		"apiVersion": "eks.amazonaws.com/v1",
		"kind":       "IngressClassParams",
		"metadata": map[string]interface{}{
			"name": ingressClass,
		},
		"spec": map[string]interface{}{
			"scheme": "internet-facing",
		},
	}
	awsIngressClassParamsYaml, err := yaml.Marshal(awsIngressClassParams)
	if err != nil {
		return fmt.Errorf("failed to marshal AWS ingress class params YAML: %w", err)
	}

	awsIngressClass := networkingv1.IngressClass{
		ObjectMeta: metav1.ObjectMeta{
			Name: ingressClass,
			Annotations: map[string]string{
				"ingressclass.kubernetes.io/is-default-class": "true",
			},
		},
		Spec: networkingv1.IngressClassSpec{
			Controller: "eks.amazonaws.com/alb",
			Parameters: &networkingv1.IngressClassParametersReference{
				APIGroup: ptr.String("eks.amazonaws.com"),
				Kind:     "IngressClassParams",
				Name:     ingressClass,
			},
		},
	}

	err = kubectl.ApplyYAML(ctx, awsIngressClassParamsYaml)
	if err != nil {
		return fmt.Errorf("failed to apply AWS ingress class params YAML: %w", err)
	}

	return kubectl.ApplyIngressClass(ctx, awsIngressClass)
}

func createDefaultAwsStorageClass(ctx context.Context) error {
	storageClass := storagev1.StorageClass{
		ObjectMeta: metav1.ObjectMeta{
			Name: "gp3",
			Annotations: map[string]string{
				"storageclass.kubernetes.io/is-default-class": "true",
			},
		},
		Provisioner: "ebs.csi.eks.amazonaws.com",
		Parameters: map[string]string{
			"type":      "gp3",
			"encrypted": "true",
		},
		ReclaimPolicy:        nil,
		MountOptions:         nil,
		AllowVolumeExpansion: ptr.Bool(true),
		VolumeBindingMode:    nil,
		AllowedTopologies: []corev1.TopologySelectorTerm{
			{
				MatchLabelExpressions: []corev1.TopologySelectorLabelRequirement{
					{
						Key:    "eks.amazonaws.com/compute-type",
						Values: []string{"auto"},
					},
				},
			},
		},
	}

	return kubectl.ApplyStorageClass(ctx, &storageClass)
}

// changedInt32 returns a pointer to the flag's int32 value only when the user
// explicitly set it, so an unset flag leaves the operator's own default intact.
func changedInt32(cmd *cobra.Command, name string) *int32 {
	if !cmd.Flags().Changed(name) {
		return nil
	}
	v, _ := cmd.Flags().GetInt32(name)
	return &v
}

func changedBool(cmd *cobra.Command, name string) *bool {
	if !cmd.Flags().Changed(name) {
		return nil
	}
	v, _ := cmd.Flags().GetBool(name)
	return &v
}

// wandbCRFlags holds every flag value that shapes the WeightsAndBiases CR. Both
// `wandb deploy` and `operator` build the same CR, so they read this one set via
// wandbCRFlagsFrom — keeping the two commands in lockstep and avoiding a long
// positional argument list where adjacent same-typed values are easy to swap.
type wandbCRFlags struct {
	crFile                string
	wandbVersion          string
	wandbName             string
	wandbHostname         string
	gatewayClass          string
	ingressClass          string
	ingressName           string
	issuerName            string
	addIngressAnnotations bool
	license               string
	licenseFile           string
	telemetryMode         string
	wandbNamespace        string
	createCA              bool
	size                  string
	retentionPolicy       string
	oidcClientID          string
	oidcClientSecret      string
	oidcIssuerURL         string
	oidcAuthMethod        string
	oidcSessionLength     string
	imageRegistry         string
	customCACertFiles     []string
	imagePullSecrets      []string
	customCAConfigMap     string
	// spec.global.proxy: literal URL or <secret>:<key> per http/https.
	proxyHTTPURL        string
	proxyHTTPSURL       string
	proxyHTTPSecret     string
	proxyHTTPSSecret    string
	noProxy             []string
	objectStoreCopies   *int32
	bucketProxy         *bool
	adminConsole        *bool
	security            operator.SecurityFlags
	artifactGC          *bool
	dataRetentionPeriod string
	notifyEmail         operator.EmailInputs
	notifySlack         operator.SlackInputs
	// Air-gap install fields. mirrorRegistry is the one-stop mirror flag: it
	// points the operator/subchart charts + images and the server manifest at the
	// mirror (defaults manifestRepo). It does NOT set spec.global.imageRegistry.
	mirrorRegistry         string
	insecureRegistry       bool
	registryCAFile         string
	manifestRepo           string
	objectStoreStorageSize string
	// crSet is applied to the unstructured CR at apply time (operator.ApplyCR),
	// not by processWandbCR, since it can address any field the typed struct has.
	crSet []string
}

// wandbCRFlagsFrom reads the CR-shaping flags off cmd. Both subcommands declare
// them through addWandbCRFlags, so they see the same names.
func wandbCRFlagsFrom(cmd *cobra.Command) wandbCRFlags {
	str := func(name string) string { v, _ := cmd.Flags().GetString(name); return v }
	boolean := func(name string) bool { v, _ := cmd.Flags().GetBool(name); return v }

	certFiles, _ := cmd.Flags().GetStringArray("custom-ca-cert-file")
	imagePullSecrets, _ := cmd.Flags().GetStringArray("image-pull-secret")
	crSet, _ := cmd.Flags().GetStringArray("cr-set")
	noProxy, _ := cmd.Flags().GetStringArray("no-proxy")
	return wandbCRFlags{
		crFile:                str("cr-file"),
		wandbVersion:          str("wandb-version"),
		wandbName:             str("wandb-name"),
		wandbHostname:         str("wandb-hostname"),
		gatewayClass:          str("gateway-class"),
		ingressClass:          str("ingress-class"),
		ingressName:           str("ingress-name"),
		issuerName:            str("issuer-name"),
		addIngressAnnotations: boolean("add-ingress-annotations"),
		license:               str("license"),
		licenseFile:           str("license-file"),
		telemetryMode:         str("observability-mode"),
		wandbNamespace:        str("wandb-namespace"),
		createCA:              boolean("create-ca"),
		size:                  str("size"),
		retentionPolicy:       str("retention-policy"),
		oidcClientID:          str("oidc-client-id"),
		oidcClientSecret:      str("oidc-client-secret"),
		oidcIssuerURL:         str("oidc-issuer-url"),
		oidcAuthMethod:        str("oidc-auth-method"),
		oidcSessionLength:     str("oidc-session-length"),
		imageRegistry:         str("image-registry"),
		customCACertFiles:     certFiles,
		imagePullSecrets:      imagePullSecrets,
		customCAConfigMap:     str("custom-ca-configmap"),
		proxyHTTPURL:          str("proxy-http-url"),
		proxyHTTPSURL:         str("proxy-https-url"),
		proxyHTTPSecret:       str("proxy-http-secret"),
		proxyHTTPSSecret:      str("proxy-https-secret"),
		noProxy:               noProxy,
		objectStoreCopies:     changedInt32(cmd, "objectstore-copies"),
		bucketProxy:           changedBool(cmd, "bucket-proxy"),
		adminConsole:          changedBool(cmd, "admin-console"),
		security: operator.SecurityFlags{
			AllowUserTeamCreation:          changedBool(cmd, "security-allow-user-team-creation"),
			DisableCodeSaving:              changedBool(cmd, "security-disable-code-saving"),
			AllowAnonymousPublicProjects:   changedBool(cmd, "security-allow-anonymous-public-projects"),
			DisableSSOProvisioning:         changedBool(cmd, "security-disable-sso-provisioning"),
			InsecureAllowAPIKeyAdminAccess: changedBool(cmd, "security-insecure-allow-apikey-admin-access"),
			HideUpgradeBanner:              changedBool(cmd, "security-hide-upgrade-banner"),
		},
		artifactGC:          changedBool(cmd, "artifact-gc"),
		dataRetentionPeriod: str("data-retention-period"),
		notifyEmail: operator.EmailInputs{
			Sink:         str("email-sink"),
			SMTPHost:     str("smtp-host"),
			SMTPPort:     str("smtp-port"),
			SMTPUsername: str("smtp-username"),
			SMTPPassword: str("smtp-password"),
		},
		notifySlack: operator.SlackInputs{
			ClientID:     str("slack-client-id"),
			ClientSecret: str("slack-client-secret"),
		},
		mirrorRegistry:         str("mirror-registry"),
		insecureRegistry:       boolean("insecure-registry"),
		registryCAFile:         str("registry-ca-file"),
		manifestRepo:           str("manifest-repository"),
		objectStoreStorageSize: str("object-store-storage-size"),
		crSet:                  crSet,
	}
}

// Omitted flags keep the installed value. An explicit empty string clears it.
func telemetryConfigFrom(cmd *cobra.Command, installed telemetry.Config) (telemetry.Config, error) {
	flags := cmd.Flags()
	str := func(name, current string) string {
		if !flags.Changed(name) {
			return current
		}
		value, _ := flags.GetString(name)
		return value
	}

	cfg := installed
	cfg.Mode = str("observability-mode", installed.Mode)
	cfg.OtelSecretName = str("observability-otel-secret", installed.OtelSecretName)
	cfg.OtelProtocol = str("observability-otel-protocol", installed.OtelProtocol)
	cfg.OtelServiceName = str("observability-otel-service-name", installed.OtelServiceName)
	cfg.OtelResourceAttrs = str("observability-otel-resource-attributes", installed.OtelResourceAttrs)
	cfg.ForwardEndpoint = str("observability-forward-endpoint", installed.ForwardEndpoint)
	cfg.ForwardProtocol = str("observability-forward-protocol", installed.ForwardProtocol)
	if flags.Changed("observability-forward-headers") {
		cfg.ForwardHeaders, _ = flags.GetStringToString("observability-forward-headers")
	} else if cfg.Mode == telemetry.ModeForward && cfg.ForwardEndpoint != installed.ForwardEndpoint && len(installed.ForwardHeaders) > 0 {
		return telemetry.Config{}, errors.New("changing the forwarding endpoint requires explicit --observability-forward-headers to avoid sending existing headers to a new destination")
	}
	if !telemetry.ValidMode(cfg.Mode) {
		return telemetry.Config{}, fmt.Errorf("unsupported installed observability mode %q", cfg.Mode)
	}
	if cfg.Mode == telemetry.ModeForward && cfg.ForwardEndpoint == "" {
		return telemetry.Config{}, errors.New("--observability-mode=forward requires --observability-forward-endpoint")
	}
	if cfg.Mode != telemetry.ModeFull {
		cfg.ScrapeKubeStateMetrics = false
	}
	return cfg, nil
}

// validateWandbVersion rejects a W&B server version below minWandbVersion.
func validateWandbVersion(version string) error {
	return serverversion.CheckFloor(version, minWandbVersion)
}

type preparedInstance struct {
	*unstructured.Unstructured
	createCA              bool
	awsIngressClass       string
	createAWSStorageClass bool
}

// prepareInstance handles both deployment paths. Even without a CR the chart
// can consume the shared pull secrets.
func prepareInstance(cmd *cobra.Command, f wandbCRFlags, include bool) (*preparedInstance, error) {
	if err := validateObservabilityMode(f.telemetryMode); err != nil {
		return nil, err
	}
	if cmd.Flags().Changed("image-pull-secret") && len(f.imagePullSecrets) == 0 {
		return nil, errors.New("--image-pull-secret must not be empty")
	}
	if err := operator.ValidateImagePullSecretNames(f.imagePullSecrets); err != nil || !include {
		return nil, err
	}
	if cmd.Name() == "operator" {
		markInstanceFlagGroups(cmd)
		if err := cmd.ValidateFlagGroups(); err != nil {
			return nil, err
		}
	}
	if err := validateNetworkingFlags(cmd.Flags().Changed("gateway-class"), f.gatewayClass, f.ingressClass); err != nil {
		return nil, err
	}
	obj, err := resolveInstance(cmd, f)
	if err != nil {
		return nil, err
	}
	// Read the final values from the actual request. Re-encoding a typed CR
	// would discard --cr-set fields that the pinned Go API doesn't know.
	var cr v2.WeightsAndBiases
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &cr); err != nil {
		return nil, fmt.Errorf("invalid W&B configuration: %w", err)
	}
	resolveManifest(&cr.Spec.Wandb, f.mirrorRegistry)
	if err := validateInstance(&cr, f); err != nil {
		return nil, err
	}

	if cr.Spec.ObjectStore[v2.DefaultInstanceName].ExternalObjectStore == nil && !cr.Spec.Wandb.BucketProxy && f.bucketProxy != nil {
		fmt.Fprintln(os.Stderr, "Warning: the operator enables bucket proxy for managed default storage")
	}
	instance := &preparedInstance{Unstructured: obj}
	// The file or --cr-set can replace the ingress class after flag parsing.
	f.ingressClass = ""
	if ingress := cr.Spec.Networking.Ingress; ingress != nil {
		f.ingressClass = *ingress.IngressClassName
	}
	awsIngress, _ := cmd.Flags().GetBool("create-aws-ingress-class")
	if err := validateCRFlagDependencies(f, awsIngress); err != nil {
		return nil, err
	}
	if awsIngress {
		instance.awsIngressClass = f.ingressClass
	}
	instance.createAWSStorageClass, _ = cmd.Flags().GetBool("create-aws-storage-class")
	if err := resolveTLS(cmd, instance, f, &cr.Spec.Networking, cr.Spec.Wandb.Hostname); err != nil {
		return nil, err
	}

	wandb := cr.Spec.Wandb
	if err := unstructured.SetNestedField(obj.Object, wandb.Version, "spec", "wandb", "version"); err != nil {
		return nil, err
	}
	if wandb.ManifestRepository != "" {
		if err := unstructured.SetNestedField(obj.Object, wandb.ManifestRepository, "spec", "wandb", "manifestRepository"); err != nil {
			return nil, err
		}
	} else if cr.Spec.Global.ImageRegistry == "" {
		// Only public installs need a Docker Hub lookup, after local validation.
		if err := serverversion.CheckAvailable(cmd.Context(), wandb.Version, minWandbVersion); err != nil {
			return nil, err
		}
	}
	return instance, nil
}

func resolveInstance(cmd *cobra.Command, f wandbCRFlags) (*unstructured.Unstructured, error) {
	overrides, err := operator.ParseCROverrides(f.crSet)
	if err != nil {
		return nil, err
	}
	wandbCR := operator.DefaultWandbCR()
	modeSet := false
	if f.crFile != "" {
		wandbCR, modeSet, err = readCRFile(f.crFile)
		if err != nil {
			return nil, err
		}
	}
	for _, override := range overrides {
		switch strings.Join(override.Path, ".") {
		case "spec", "spec.networking", "spec.networking.mode":
			modeSet = true
		}
	}
	configureRouting(cmd, f, &wandbCR.Spec.Networking, modeSet)
	if err := processWandbCR(cmd, f, wandbCR); err != nil {
		return nil, err
	}
	return operator.PrepareCR(wandbCR, overrides)
}

func resolveManifest(w *v2.WandbAppSpec, mirror string) {
	w.Version = operator.NormalizeVersion(w.Version)
	if w.ManifestRepository == "" && mirror != "" {
		w.ManifestRepository = "oci://" + strings.TrimRight(mirror, "/") + "/wandb/server-manifest"
	}
	// The beta.10 webhook defaults bare registry references to OCI.
	if w.ManifestRepository != "" && !strings.Contains(w.ManifestRepository, "://") {
		w.ManifestRepository = "oci://" + w.ManifestRepository
	}
}

func validateInstance(cr *v2.WeightsAndBiases, f wandbCRFlags) error {
	if cr.APIVersion != "apps.wandb.com/v2" || cr.Kind != "WeightsAndBiases" {
		return errors.New("expected an apps.wandb.com/v2 WeightsAndBiases resource")
	}
	if len(validation.IsDNS1123Subdomain(cr.Name)) != 0 || len(validation.IsDNS1123Label(cr.Namespace)) != 0 {
		return errors.New("invalid W&B name or namespace")
	}
	s := &cr.Spec
	if strings.TrimSpace(s.Wandb.Hostname) == "" {
		return errors.New("spec.wandb.hostname is required")
	}
	if err := validateRouting(&s.Networking); err != nil {
		return err
	}
	if err := validateSize(string(s.Size)); err != nil {
		return err
	}
	if err := validateRetentionPolicy(string(s.RetentionPolicy.OnDelete)); err != nil {
		return err
	}
	if err := validateWandbVersion(s.Wandb.Version); err != nil {
		return err
	}
	if err := validateManagedServices(cr, f); err != nil {
		return err
	}
	return validateManifestRepository(s.Wandb.ManifestRepository, f)
}

func validateManifestRepository(repo string, f wandbCRFlags) error {
	if repo == "" {
		return nil
	}
	source, err := url.Parse(repo)
	if err != nil || (source.Scheme != "oci" && source.Scheme != "file") ||
		(source.Scheme == "oci" && source.Hostname() == "") || (source.Scheme == "file" && source.Path == "" && source.Host == "") {
		return errors.New("spec.wandb.manifestRepository requires an OCI repository or a file:// path")
	}
	if f.insecureRegistry && f.mirrorRegistry != "" && strings.HasPrefix(strings.TrimPrefix(repo, "oci://"), strings.TrimRight(f.mirrorRegistry, "/")+"/") {
		return errors.New("--insecure-registry: the operator requires HTTPS for an OCI manifest; use --registry-ca-file or a mounted file:// manifest")
	}
	return nil
}

func validateManagedServices(cr *v2.WeightsAndBiases, f wandbCRFlags) error {
	s := &cr.Spec
	const key = v2.DefaultInstanceName
	_, mysql := s.MySQL[key]
	_, redis := s.Redis[key]
	_, ch := s.ClickHouse[key]
	store, ok := s.ObjectStore[key]
	if (len(s.MySQL) > 0 && !mysql) || (len(s.Redis) > 0 && !redis) || (len(s.ClickHouse) > 0 && !ch) || (len(s.ObjectStore) > 0 && !ok) {
		return errors.New("nonempty mysql, redis, clickhouse and objectStore maps must each contain a default instance")
	}
	for name, db := range s.MySQL {
		if db.ExternalMysql != nil && db.ManagedMysql != nil {
			return fmt.Errorf("mysql.%s cannot be both managed and external", name)
		}
	}
	for name, db := range s.Redis {
		if db.ExternalRedis != nil && db.ManagedRedis != nil {
			return fmt.Errorf("redis.%s cannot be both managed and external", name)
		}
	}
	for name, db := range s.ClickHouse {
		if db.ExternalClickHouse != nil && db.ManagedClickHouse != nil {
			return fmt.Errorf("clickhouse.%s cannot be both managed and external", name)
		}
	}
	_, pending := cr.Annotations[appsv1.BucketPendingAnnotation]
	for name, o := range s.ObjectStore {
		if o.ExternalObjectStore != nil && o.ExternalObjectStore.Bucket.IsZero() && !pending {
			return fmt.Errorf("objectStore.%s requires an external bucket or Secret reference", name)
		}
		m := o.ManagedObjectStore
		if m == nil {
			continue
		}
		if o.ExternalObjectStore != nil {
			return fmt.Errorf("objectStore.%s cannot be both managed and external", name)
		}
		for _, size := range []string{m.StorageSize, m.SeaweedObjectStoreSpec.FilerStorageSize} {
			if size != "" {
				if q, err := resource.ParseQuantity(size); err != nil || q.Sign() <= 0 {
					return fmt.Errorf("objectStore.%s storage size must be a positive quantity, e.g. 100Gi", name)
				}
			}
		}
	}
	if store.ExternalObjectStore != nil && (f.objectStoreStorageSize != "" || f.objectStoreCopies != nil) {
		return errors.New("managed storage size and copies cannot be applied to an external object store")
	}
	return nil
}

func validateRouting(n *v2.NetworkingSpec) error {
	switch n.Mode {
	case v2.NetworkingModeNone:
		if n.Ingress != nil || n.GatewayAPI != nil {
			return errors.New("set spec.networking.mode to ingress or gateway, or remove the routing block to disable routing")
		}
	case v2.NetworkingModeIngress:
		if n.GatewayAPI != nil || n.Ingress == nil || n.Ingress.IngressClassName == nil || strings.TrimSpace(*n.Ingress.IngressClassName) == "" {
			return errors.New("ingress mode requires ingressClassName and no gatewayAPI")
		}
	case v2.NetworkingModeGatewayAPI:
		if n.Ingress != nil || n.GatewayAPI == nil {
			return errors.New("gateway mode requires gatewayAPI and no ingress")
		}
		g := n.GatewayAPI.Gateway
		if g.Managed && (g.GatewayRef != nil || g.GatewayClassName == nil || *g.GatewayClassName == "") {
			return errors.New("managed Gateway requires gatewayClassName and no gatewayRef")
		}
		if !g.Managed && (g.GatewayRef == nil || g.GatewayRef.Name == "") {
			return errors.New("external Gateway requires gatewayRef.name")
		}
		selector := n.GatewayAPI.ListenerName
		if selector != nil && strings.TrimSpace(*selector) == "" {
			return errors.New("gatewayAPI.listenerName cannot be empty")
		}
		if g.Managed && len(g.Listeners) > 0 && selector != nil {
			for _, listener := range g.Listeners {
				if listener.Name == *selector {
					return nil
				}
			}
			return errors.New("gatewayAPI.listenerName does not match a configured listener")
		}
	default:
		return errors.New("networking mode must be gateway, ingress or empty")
	}
	return nil
}

// A default class must not replace a routing choice from the file.
func configureRouting(cmd *cobra.Command, f wandbCRFlags, n *v2.NetworkingSpec, modeSet bool) {
	explicit := cmd.Flags().Changed("gateway-class")
	switch {
	case f.ingressClass != "":
		n.Mode, n.GatewayAPI = v2.NetworkingModeIngress, nil
		if n.Ingress == nil {
			n.Ingress = &v2.IngressConfig{}
		}
		n.Ingress.IngressClassName = &f.ingressClass
	case explicit && f.gatewayClass == "":
		// Suppress the default Gateway without removing file-supplied routes.
	case explicit || (!modeSet && n.Ingress == nil && n.GatewayAPI == nil):
		// Keep any gatewayRef until --cr-set has had a chance to replace it.
		// Validate the managed Gateway against the final configuration.
		n.Mode, n.Ingress = v2.NetworkingModeGatewayAPI, nil
		if n.GatewayAPI == nil {
			n.GatewayAPI = &v2.GatewayAPIConfig{}
		}
		n.GatewayAPI.Gateway.Managed = true
		n.GatewayAPI.Gateway.GatewayClassName = &f.gatewayClass
	}
	if n.Ingress != nil && cmd.Flags().Changed("ingress-name") {
		n.Ingress.Name = f.ingressName
	}
	if f.addIngressAnnotations {
		if n.GatewayAPI == nil || !n.GatewayAPI.Gateway.Managed {
			fmt.Fprintln(os.Stderr, "Warning: --add-ingress-annotations applies only to managed Gateways")
			return
		}
		gw := &n.GatewayAPI.Gateway
		if gw.InfrastructureAnnotations == nil {
			gw.InfrastructureAnnotations = map[string]string{}
		}
		gw.InfrastructureAnnotations["service.beta.kubernetes.io/aws-load-balancer-scheme"] = "internet-facing"
	}
}

// Decide whether to provision an issuer only after --cr-set has been applied.
func resolveTLS(cmd *cobra.Command, obj *preparedInstance, f wandbCRFlags, n *v2.NetworkingSpec, hostname string) error {
	managed := false
	needsTLS := strings.HasPrefix(hostname, "https://")
	switch n.Mode {
	case v2.NetworkingModeIngress:
		managed = n.Ingress.Managed == nil || *n.Ingress.Managed
	case v2.NetworkingModeGatewayAPI:
		g := n.GatewayAPI.Gateway
		managed = g.Managed
		if managed && len(g.Listeners) > 0 {
			needsTLS = false
			for _, l := range g.Listeners {
				if l.Protocol == "HTTPS" && (l.TLS == nil || (l.TLS.CertificateRef == nil && len(l.TLS.Options) == 0)) {
					needsTLS = true
					break
				}
			}
		}
	}
	if !needsTLS {
		return nil
	}
	explicitCA := f.createCA && cmd.Flags().Changed("create-ca")
	if !managed || n.TLS != nil {
		if explicitCA || f.issuerName != "" {
			return errors.New("explicit certificate creation or issuer conflicts with existing TLS or externally managed routing")
		}
		if managed && n.TLS != nil && n.TLS.SecretName == "" {
			if n.TLS.CertManager == nil || (n.TLS.CertManager.Issuer == "" && n.TLS.CertManager.ClusterIssuer == "") {
				return errors.New("HTTPS requires a TLS Secret or an issuer")
			}
			return unstructured.SetNestedField(obj.Object, obj.GetName()+"-tls-secret", "spec", "networking", "tls", "secretName")
		}
		return nil
	}
	issuer := f.issuerName
	if f.createCA {
		obj.createCA = true
		issuer = obj.GetName() + "-ca-issuer"
	}
	if issuer == "" {
		return errors.New("HTTPS requires a TLS Secret, --issuer-name or --create-ca")
	}
	return unstructured.SetNestedMap(obj.Object, map[string]any{
		"secretName":  obj.GetName() + "-tls-secret",
		"certManager": map[string]any{"issuer": issuer},
	}, "spec", "networking", "tls")
}

func applyStorageFlags(spec *v2.WeightsAndBiasesSpec, f wandbCRFlags) {
	if f.objectStoreStorageSize == "" && f.objectStoreCopies == nil {
		return
	}
	const key = v2.DefaultInstanceName
	if len(spec.ObjectStore) == 0 {
		spec.ObjectStore = map[string]v2.ObjectStoreSpec{key: {}}
	}
	store, ok := spec.ObjectStore[key]
	if !ok || store.ExternalObjectStore != nil {
		return
	}
	if store.ManagedObjectStore == nil {
		store.ManagedObjectStore = operator.DefaultWandbCR().Spec.ObjectStore[key].ManagedObjectStore
		spec.ObjectStore[key] = store
	}
	if f.objectStoreStorageSize != "" {
		store.ManagedObjectStore.StorageSize = f.objectStoreStorageSize
	}
	if f.objectStoreCopies != nil {
		store.ManagedObjectStore.Copies = *f.objectStoreCopies
	}
}

func processWandbCR(cmd *cobra.Command, f wandbCRFlags, wandbCR *v2.WeightsAndBiases) error {
	if cmd.Flags().Changed("wandb-namespace") || wandbCR.Namespace == "" {
		wandbCR.Namespace = f.wandbNamespace
	}
	// Apply each flag only when explicitly set; otherwise keep the CR-file value,
	// falling back to the flag default (carried in f.*) when the file left it empty.
	// Preserves the documented precedence: --cr-set > flags > --cr-file.
	if cmd.Flags().Changed("wandb-name") || wandbCR.Name == "" {
		wandbCR.Name = f.wandbName
	}
	if cmd.Flags().Changed("wandb-hostname") || wandbCR.Spec.Wandb.Hostname == "" {
		wandbCR.Spec.Wandb.Hostname = f.wandbHostname
	}
	if cmd.Flags().Changed("size") || wandbCR.Spec.Size == "" {
		wandbCR.Spec.Size = v2.Size(f.size)
	}
	if cmd.Flags().Changed("retention-policy") || wandbCR.Spec.RetentionPolicy.OnDelete == "" {
		wandbCR.Spec.RetentionPolicy.OnDelete = v2.OnDeletePolicy(f.retentionPolicy)
	}

	if wandbCR.Spec.Wandb.Version == "" && f.wandbVersion == "" {
		wandbCR.Spec.Wandb.Version = defaultWandbVersion
	}

	if f.wandbVersion != "" {
		wandbCR.Spec.Wandb.Version = f.wandbVersion
	}

	if f.manifestRepo != "" {
		wandbCR.Spec.Wandb.ManifestRepository = f.manifestRepo
	}

	if f.license != "" && f.licenseFile != "" {
		return fmt.Errorf("cannot specify both license and license file")
	}

	if f.license != "" || f.licenseFile != "" {
		if f.license != "" {
			wandbCR.Spec.Wandb.License = f.license
		}
		if f.licenseFile != "" {
			licenseData, err := os.ReadFile(f.licenseFile)
			if err != nil {
				fmt.Printf("failed to read license file: %v\n", err)
				return err
			}
			wandbCR.Spec.Wandb.License = strings.TrimSpace(string(licenseData))
		}
	}

	// Each OIDC leaf is <secret-name>:<key>. --cr-file wins: a leaf it already set
	// is left alone (the flag for it is ignored). Empty leaves stay zero and get
	// stripped by operator.ApplyCR when none is configured (stripFieldsNotInCRDSchema).
	oidcRefs := []struct {
		value string
		field *v2.ValueOrSecret
		flag  string
	}{
		{f.oidcClientID, &wandbCR.Spec.Wandb.OIDC.ClientId, "--oidc-client-id"},
		{f.oidcClientSecret, &wandbCR.Spec.Wandb.OIDC.ClientSecret, "--oidc-client-secret"},
		{f.oidcIssuerURL, &wandbCR.Spec.Wandb.OIDC.IssuerUrl, "--oidc-issuer-url"},
		{f.oidcAuthMethod, &wandbCR.Spec.Wandb.OIDC.AuthMethod, "--oidc-auth-method"},
	}
	for _, ref := range oidcRefs {
		if ref.value == "" {
			continue
		}
		if !ref.field.IsZero() {
			fmt.Printf("ignoring %s: spec.wandb.oidc value already set by --cr-file\n", ref.flag)
			continue
		}
		secretName, key, ok := strings.Cut(ref.value, ":")
		if !ok || secretName == "" || key == "" {
			return fmt.Errorf("%s must be in <secret-name>:<key> form, got %q", ref.flag, ref.value)
		}
		*ref.field = v2.ValueFromSelector(corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
			Key:                  key,
		})
	}

	// sessionLength is a plain string leaf, not a selector. The W&B app consumes
	// it as a Go duration (default 720h), so reject malformed values here rather
	// than surfacing an opaque failure at reconcile. --cr-file wins.
	if f.oidcSessionLength != "" {
		if _, err := time.ParseDuration(f.oidcSessionLength); err != nil {
			return fmt.Errorf("--oidc-session-length must be a Go duration, e.g. 720h: %w", err)
		}
		if wandbCR.Spec.Wandb.OIDC.SessionLength != "" {
			fmt.Println("ignoring --oidc-session-length: spec.wandb.oidc.sessionLength already set by --cr-file")
		} else {
			wandbCR.Spec.Wandb.OIDC.SessionLength = f.oidcSessionLength
		}
	}

	// spec.global: air-gap image retarget + custom CA trust. Only set when a
	// flag is supplied; an empty GlobalSpec is stripped by operator.ApplyCR.
	//
	// --mirror-registry does NOT set spec.global.imageRegistry: the operator
	// prepends imageRegistry to the full upstream path, which double-prefixes the
	// mirror-rewritten app refs (<mirror>/<mirror>/wandb/*) and misses the
	// host-stripped managed images. App images come from the rewritten manifest
	// (--manifest-repository) and data-plane images from the runtime's registry
	// mirror. --image-registry remains as an explicit escape hatch for a registry
	// that preserves full upstream paths.
	if f.imageRegistry != "" {
		wandbCR.Spec.Global.ImageRegistry = f.imageRegistry
	}
	if f.customCAConfigMap != "" {
		wandbCR.Spec.Global.CACertsConfigMap = f.customCAConfigMap
	}
	for _, certFile := range f.customCACertFiles {
		pem, err := os.ReadFile(certFile)
		if err != nil {
			return fmt.Errorf("failed to read custom CA cert file %q: %w", certFile, err)
		}
		wandbCR.Spec.Global.CustomCACerts = append(wandbCR.Spec.Global.CustomCACerts, string(pem))
	}
	if err := operator.SetImagePullSecrets(wandbCR, f.imagePullSecrets); err != nil {
		return err
	}

	// spec.global.proxy: a proxy flag overrides the --cr-file value for that leaf
	// (documented precedence: flags > --cr-file); an unset leaf keeps the file's.
	httpProxy, err := proxyValueFromFlags(f.proxyHTTPURL, f.proxyHTTPSecret, "--proxy-http-url", "--proxy-http-secret")
	if err != nil {
		return err
	}
	httpsProxy, err := proxyValueFromFlags(f.proxyHTTPSURL, f.proxyHTTPSSecret, "--proxy-https-url", "--proxy-https-secret")
	if err != nil {
		return err
	}
	if httpProxy != nil || httpsProxy != nil || len(f.noProxy) > 0 {
		if wandbCR.Spec.Global.Proxy == nil {
			wandbCR.Spec.Global.Proxy = &v2.ProxySpec{}
		}
		p := wandbCR.Spec.Global.Proxy
		if httpProxy != nil {
			p.HTTPProxy = httpProxy
		}
		if httpsProxy != nil {
			p.HTTPSProxy = httpsProxy
		}
		if len(f.noProxy) > 0 {
			p.NoProxy = append(p.NoProxy, f.noProxy...)
		}
	}

	applyStorageFlags(&wandbCR.Spec, f)

	// Only an explicit mode overrides telemetry on existing managed defaults.
	if cmd.Flags().Changed("observability-mode") {
		enabled := f.telemetryMode != telemetry.ModeOff
		// The map value is a struct copy, but ManagedX are pointers, so mutating
		// through them reaches the pointee — no write-back to the map needed.
		if m, ok := wandbCR.Spec.MySQL[v2.DefaultInstanceName]; ok && m.ManagedMysql != nil {
			m.ManagedMysql.Telemetry.Enabled = enabled
		}
		if wandbCR.Spec.Kafka.ManagedKafka != nil {
			wandbCR.Spec.Kafka.ManagedKafka.Telemetry.Enabled = enabled
		}
		if c, ok := wandbCR.Spec.ClickHouse[v2.DefaultInstanceName]; ok && c.ManagedClickHouse != nil {
			c.ManagedClickHouse.Telemetry.Enabled = enabled
		}
		if r, ok := wandbCR.Spec.Redis[v2.DefaultInstanceName]; ok && r.ManagedRedis != nil {
			r.ManagedRedis.Telemetry.Enabled = enabled
		}
		if o, ok := wandbCR.Spec.ObjectStore[v2.DefaultInstanceName]; ok && o.ManagedObjectStore != nil {
			o.ManagedObjectStore.Telemetry.Enabled = enabled
		}
	}

	if f.bucketProxy != nil {
		wandbCR.Spec.Wandb.BucketProxy = *f.bucketProxy
	}

	if f.adminConsole != nil {
		wandbCR.Spec.AdminConsoleEnabled = f.adminConsole
	} else if wandbCR.Spec.AdminConsoleEnabled == nil {
		// Apply the CLI default when a --cr-file leaves the field unset, while
		// preserving an explicit true or false value from the file.
		wandbCR.Spec.AdminConsoleEnabled = ptr.Bool(true)
	}

	operator.SetSecurity(wandbCR, f.security)

	if err := operator.SetRetention(wandbCR, f.artifactGC, f.dataRetentionPeriod); err != nil {
		return err
	}

	notifications, err := operator.MergeNotifications(wandbCR.Spec.Wandb.Notifications, f.notifyEmail, f.notifySlack)
	if err != nil {
		return err
	}
	if notifications != nil {
		wandbCR.Spec.Wandb.Notifications = notifications
	}

	return nil
}

// proxyValueFromFlags builds a *v2.ValueOrSecret from a literal-URL flag and a
// <secret>:<key> flag. The two are mutually exclusive; nil when neither is set.
func proxyValueFromFlags(urlVal, secretVal, urlFlag, secretFlag string) (*v2.ValueOrSecret, error) {
	if urlVal != "" && secretVal != "" {
		return nil, fmt.Errorf("%s and %s are mutually exclusive", urlFlag, secretFlag)
	}
	switch {
	case urlVal != "":
		u, err := url.Parse(urlVal)
		if err != nil {
			return nil, fmt.Errorf("%s %q is not a valid URL: %w", urlFlag, urlVal, err)
		}
		if u.Scheme == "" || u.Host == "" {
			return nil, fmt.Errorf("%s %q must be an absolute URL, e.g. http://proxy:3128", urlFlag, urlVal)
		}
		if u.User != nil {
			return nil, fmt.Errorf("%s must not embed credentials; use %s (a Secret ref) for a credentialed proxy URL", urlFlag, secretFlag)
		}
		return &v2.ValueOrSecret{Value: urlVal}, nil
	case secretVal != "":
		ref, err := parseSecretKeyRef(secretVal, secretFlag)
		if err != nil {
			return nil, err
		}
		return &v2.ValueOrSecret{ValueFrom: &v2.SecretValueSource{SecretKeyRef: &ref}}, nil
	}
	return nil, nil
}

// parseSecretKeyRef parses a <secret-name>:<key> flag value into a selector.
func parseSecretKeyRef(value, flag string) (corev1.SecretKeySelector, error) {
	name, key, ok := strings.Cut(value, ":")
	if !ok || name == "" || key == "" {
		return corev1.SecretKeySelector{}, fmt.Errorf("%s must be in <secret-name>:<key> form, got %q", flag, value)
	}
	return corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: name},
		Key:                  key,
	}, nil
}

func readCRFile(crPath string) (*v2.WeightsAndBiases, bool, error) {
	crData, err := os.ReadFile(crPath)
	if err != nil {
		return nil, false, fmt.Errorf("failed to read CR file: %w", err)
	}
	cr := &v2.WeightsAndBiases{}
	// Strict surfaces unknown/misspelled keys as errors instead of dropping them
	if err := sigsyaml.UnmarshalStrict(crData, cr); err != nil {
		return nil, false, fmt.Errorf("failed to parse CR YAML from %s: %w", crPath, err)
	}
	var raw map[string]interface{}
	if err := sigsyaml.Unmarshal(crData, &raw); err != nil {
		return nil, false, fmt.Errorf("failed to parse CR YAML from %s: %w", crPath, err)
	}
	telemetry.DefaultOmittedEnabled(cr, raw)
	_, modeSet, _ := unstructured.NestedFieldNoCopy(raw, "spec", "networking", "mode")
	return cr, modeSet, nil
}

// ClusterCmd returns the cluster command with subcommands
func ClusterCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cluster",
		Short: "Manage Kubernetes clusters",
		Long:  `Create and delete Kubernetes clusters for local development`,
	}

	cmd.AddCommand(clusterCreateCmd())
	cmd.AddCommand(clusterDestroyCmd())
	cmd.AddCommand(clusterListCmd())
	cmd.AddCommand(clusterCleanupCmd())

	return cmd
}

func clusterCreateCmd() *cobra.Command {
	var clusterName string
	var workers int
	var httpPort, httpsPort int32
	var kindNodeImage string
	var insecureRegistryHost string
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new kind cluster",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := performCreateCluster(context.Background(), clusterName, workers, httpPort, httpsPort, kindNodeImage, insecureRegistryHost); err != nil {
				fmt.Printf("✗ Cluster Create failed: %v\n", err)
				return err
			}
			fmt.Printf("✓ Kind cluster '%s' created successfully\n", clusterName)
			return nil
		},
	}

	cmd.Flags().StringVar(&clusterName, "cluster-name", "kind", "Name of the Kind cluster")
	cmd.Flags().IntVar(&workers, "workers", 0, "Number of worker nodes")
	cmd.Flags().Int32Var(&httpPort, "http-port", 8080, "HTTP port for Kind cluster ingress")
	cmd.Flags().Int32Var(&httpsPort, "https-port", 8443, "HTTPS port for Kind cluster ingress")
	cmd.Flags().StringVar(&kindNodeImage, "kind-node-image", "", "Kind node image to use, e.g. myreg.example.com/kindest/node:v1.35.1@sha256:... (defaults to the upstream pinned image)")
	cmd.Flags().StringVar(&insecureRegistryHost, "insecure-registry-host", "", "Configure containerd to pull from this host over plain HTTP (e.g. host.docker.internal:5000). Pairs with 'wsm registry mirror --plain-http' for local-laptop testing against a plain-HTTP registry:2.")

	return cmd
}

func clusterDestroyCmd() *cobra.Command {
	var clusterName string
	cmd := &cobra.Command{
		Use:   "destroy",
		Short: "Destroy a wsm-managed Kind cluster",
		Long:  `Delete a Kind cluster created by wsm. Clusters without the wsm deployment marker are refused.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			kubectl.SetContext(fmt.Sprintf("kind-%s", clusterName))

			hasMarker, err := kubectl.HasDeploymentMarker(ctx, "default", "kind-cluster")
			if err != nil {
				return err
			}

			if !hasMarker {
				return fmt.Errorf("no wsm deployment marker found - cluster may not be managed by wsm")
			}

			fmt.Printf("→ Deleting Kind cluster '%s'...\n", clusterName)
			if err := kind.DeleteCluster(ctx, clusterName); err != nil {
				return err
			}

			if err := kind.CleanupDistDirectory(); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: %v\n", err)
			}

			fmt.Printf("✓ Kind cluster '%s' deleted successfully\n", clusterName)
			return nil
		},
	}

	cmd.Flags().StringVar(&clusterName, "cluster-name", "kind", "Name of the Kind cluster to delete")

	return cmd
}

func clusterListCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List wsm-managed Kind clusters",
		Long:  `List local Kind clusters that contain the wsm deployment marker`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()

			clusters, err := listWSMManagedKindClusters(ctx)
			if err != nil {
				return err
			}

			if len(clusters) == 0 {
				fmt.Println("! No wsm-managed Kind clusters found.")
				return nil
			}

			fmt.Println("WSM-managed Kind clusters:")
			for _, clusterName := range clusters {
				fmt.Printf("  • %s\n", clusterName)
			}

			return nil
		},
	}

	return cmd
}

func listWSMManagedKindClusters(ctx context.Context) ([]string, error) {
	kindClusters, err := kind.ListClusters()
	if err != nil {
		return nil, err
	}

	originalContext := kubectl.GetContext()
	defer func() {
		kubectl.SetContext(originalContext)
		kubectl.ResetClients()
	}()

	clusters := make([]string, 0, len(kindClusters))
	for _, clusterName := range kindClusters {
		kubectl.SetContext(fmt.Sprintf("kind-%s", clusterName))
		kubectl.ResetClients()

		hasMarker, err := kubectl.HasDeploymentMarker(ctx, "default", "kind-cluster")
		if err != nil {
			return nil, fmt.Errorf("failed to check deployment marker for cluster %q: %w", clusterName, err)
		}

		if hasMarker {
			clusters = append(clusters, clusterName)
		}
	}

	return clusters, nil
}

func performCleanup() error {
	ctx := context.Background()

	// 1. Delete W&B CRs in all namespaces that have the marker
	wandbNamespaces, err := kubectl.FindNamespacesWithMarker(ctx, "wandb-cr")
	if err != nil {
		return err
	}

	if len(wandbNamespaces) == 0 {
		fmt.Println("! No wsm-managed W&B deployments found.")
	}

	for _, ns := range wandbNamespaces {
		crs, err := operator.ListCRs(ctx, ns)
		if apierrors.IsNotFound(err) {
			crs = nil
		} else if err != nil {
			fmt.Printf("✗ Failed to list W&B CRs in namespace %s: %v\n", ns, err)
			continue
		}

		for _, cr := range crs {
			fmt.Printf("→ Deleting W&B CR '%s' in namespace '%s'...\n", cr, ns)
			if err := operator.DeleteCR(ctx, cr, ns); err != nil {
				fmt.Printf("  ✗ Failed to delete W&B CR %s/%s: %v\n", ns, cr, err)
			}
		}

		fmt.Printf("→ Removing deployment marker in namespace '%s'...\n", ns)
		if err := kubectl.DeleteDeploymentMarker(ctx, ns, "wandb-cr"); err != nil {
			fmt.Printf("  ✗ Failed to delete deployment marker in %s: %v\n", ns, err)
		}
	}

	// 2. Delete W&B operators in all namespaces that have the marker
	operatorNamespaces, err := kubectl.FindNamespacesWithMarker(ctx, "operator")
	if err != nil {
		return err
	}

	if len(operatorNamespaces) == 0 {
		fmt.Println("! No wsm-managed W&B operators found.")
	}

	for _, ns := range operatorNamespaces {
		fmt.Printf("→ Deleting W&B operator in namespace '%s'...\n", ns)
		if _, err := operator.DeleteOperator(ctx, ns); err != nil {
			fmt.Printf("  ✗ Failed to delete operator in %s: %v\n", ns, err)
			return err
		}

		fmt.Printf("→ Removing deployment marker in namespace '%s'...\n", ns)
		if err := kubectl.DeleteDeploymentMarker(ctx, ns, "operator"); err != nil {
			fmt.Printf("  ✗ Failed to delete deployment marker in %s: %v\n", ns, err)
			return err
		}
	}

	// 3. Delete shared infra only when a wsm marker claims it, so a cert-manager,
	// nginx-gateway or kube-state-metrics that wsm didn't install is left in place.
	// Each one is attempted even if an earlier one fails; cleanup then exits non-zero.
	return errors.Join(
		deleteSharedIfMarked(ctx, "cert-manager", operator.DeleteCertManager),
		deleteSharedIfMarked(ctx, "nginx-gateway", operator.DeleteNginxGateway),
		deleteSharedIfMarked(ctx, "kube-state-metrics", operator.DeleteKubeStateMetrics),
	)
}

// deleteSharedIfMarked uninstalls a shared component and drops its markers, but
// only when some namespace's wsm marker lists it. The markers are kept when the
// uninstall fails, so a later cleanup still owns the release and retries it.
func deleteSharedIfMarked(ctx context.Context, component string, uninstall func(context.Context) (bool, error)) error {
	namespaces, err := kubectl.FindNamespacesWithMarker(ctx, component)
	if err != nil {
		fmt.Printf("  ✗ Failed to look up %s markers, leaving it in place: %v\n", component, err)
		return fmt.Errorf("look up %s markers: %w", component, err)
	}
	if len(namespaces) == 0 {
		fmt.Printf("! No wsm marker for %s; leaving it in place.\n", component)
		return nil
	}

	fmt.Printf("→ Deleting %s...\n", component)
	// uninstall reports a release that is already gone as success, so its marker
	// is dropped in that case too.
	if _, err := uninstall(ctx); err != nil {
		fmt.Printf("  ✗ Failed to delete %s, keeping its marker: %v\n", component, err)
		return fmt.Errorf("delete %s: %w", component, err)
	}

	var errs []error
	for _, ns := range namespaces {
		if err := kubectl.DeleteDeploymentMarker(ctx, ns, component); err != nil {
			fmt.Printf("  ✗ Failed to remove %s marker in %s: %v\n", component, ns, err)
			errs = append(errs, fmt.Errorf("remove %s marker in %s: %w", component, ns, err))
		}
	}
	return errors.Join(errs...)
}

func clusterCleanupCmd() *cobra.Command {
	var (
		kubeContext string
		yes         bool
	)

	cmd := &cobra.Command{
		Use:   "cleanup",
		Short: "Cleanup wsm-managed resources",
		Long: `Delete all resources deployed by wsm, including operator and CR.
Shared infra (cert-manager, nginx-gateway, kube-state-metrics) is removed only
when a wsm deployment marker claims it.`,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if kubeContext == "" {
				return errors.New("context is required")
			}

			kubectl.SetContext(kubeContext)
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			prompt := fmt.Sprintf("Delete every wsm-managed W&B CR, operator and shared component in context %q?", kubeContext)
			if ok, err := confirm(cmd.Context(), yes, prompt); !ok || err != nil {
				return err
			}

			if err := performCleanup(); err != nil {
				fmt.Printf("✗ Cleanup failed: %v\n", err)
				return err
			}

			fmt.Println("✓ Cleanup completed successfully")
			return nil
		},
	}

	cmd.Flags().StringVar(&kubeContext, "context", "", "name of the kubeconfig context to use (Required)")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Don't ask for confirmation")

	return cmd
}
