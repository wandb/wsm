package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/Masterminds/semver/v3"
	"github.com/spf13/cobra"
	operatorPreflight "github.com/wandb/operator/pkg/preflight"
	"github.com/wandb/wsm/pkg/kubectl"
	"github.com/wandb/wsm/pkg/operator"
	"github.com/wandb/wsm/pkg/preflight"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var gitDescribeVersion = regexp.MustCompile(`-\d+-g[0-9a-f]+(?:-dirty)?$`)

func init() {
	rootCmd.AddCommand(PreflightCmd())
}

// PreflightCmd runs the operator's preflight checks client-side against a v2 CR
// file via pkg/preflight. Which checks run is driven by the operator's registry:
// every registered CRField present in the CR triggers its check, so new upstream
// checks land on `go get`.
func PreflightCmd() *cobra.Command {
	var (
		kubeContext          string
		namespace            string
		offline              bool
		releaseCompatibility preflightReleaseFlags
		optionalComponents   optionalComponentFlags
		verbose              bool
	)

	cmd := &cobra.Command{
		Use:   "preflight <cr-file>",
		Short: "Run the operator's preflight checks against a v2 WeightsAndBiases CR file",
		Args:  cobra.ExactArgs(1),
		Long: `Run the operator's preflight checks client-side against a v2 WeightsAndBiases CR file.

		  Checks are selected from the operator's preflight registry: each registered CR field
		  present in the file triggers its check. By default, output contains only each check's
		  outcome and name, followed by a summary. Use --verbose to print actionable warnings,
		  notices, and failure explanations after the summary.

		  Checks that create resources (resourceCreate) ask for confirmation first. Checks that
		  write temporary data to an external system (readWrite) ask separately. Declining either
		  prompt skips only those checks and continues with the others. With --offline the cluster is never contacted:
		  cluster checks are skipped and Secret-backed values aren't read (checks that need
		  them report SKIPPED). Static checks and connection checks to external services and
		  the manifest registry still run from this machine.

		  The server manifest and operator-chart tag are checked with your Docker
		  credentials (docker login). The operator image defaults to the selected chart
		  version and can be overridden with --operator-version.

		  Checks run from the machine running wsm, not from inside the cluster. An endpoint
		  reachable only from the cluster network (e.g. *.svc, private VPC hosts) may FAIL here
		  even though W&B pods can reach it.

		  Exits non-zero if any check fails or is inconclusive (unknown). Skip checks with the
		  skipPreflights annotation (comma-separated check names).`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if kubeContext != "" {
				kubectl.SetContext(kubeContext)
			}
			cr, err := readPreflightCR(args[0], namespace)
			if err != nil {
				return err
			}
			opts := releaseCompatibility.execOptions(cmd)
			opts.Offline = offline
			if !offline {
				opts.HelmApplyMode = releaseCompatibility.helmApplyMode()
			}
			opts.OptionalComponents = optionalComponents.config()
			runs, err := runPreflight(cmd.Context(), cr, opts)
			if err != nil {
				return err
			}
			printPreflightResults(runs, verbose)
			if err := preflight.Err(runs); err != nil {
				// The result lines and summary already communicate the failure. Avoid
				// Cobra appending a second, field-path-heavy error line.
				cmd.SilenceErrors = true
				return err
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&kubeContext, "context", "", "Kubeconfig context used to resolve Secret-backed values (valueFrom.secretKeyRef)")
	cmd.Flags().StringVar(&namespace, "wandb-namespace", "", "Namespace the CR will be deployed to; overrides metadata.namespace and is where referenced Secrets are read (default: the CR's metadata.namespace)")
	cmd.Flags().BoolVar(&offline, "offline", false, "Don't contact the cluster: skip cluster checks and don't read Secrets; static and connection checks still run")
	releaseCompatibility.addFlags(cmd)
	optionalComponents.addFlags(cmd)
	cmd.Flags().BoolVar(&verbose, "verbose", false, "Print actionable warnings, notices, and failure explanations after the summary")

	return cmd
}

// readPreflightCR reads the CR file that standalone preflight checks. The file
// may be a convert-v2 output, so the literal v1 values parked in the pending
// annotations are filled in, the same way convert-v2 does for its own checks.
// The file on disk is not changed.
func readPreflightCR(path, namespace string) (*unstructured.Unstructured, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read CR file: %w", err)
	}
	cr, err := preflight.ReadCR(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// Mirrors deploy-v2, which places the CR in --wandb-namespace regardless of
	// the file's metadata.namespace, so Secrets resolve where they will live.
	if namespace != "" {
		cr.SetNamespace(namespace)
	}
	cr, err = preflight.WithLegacyPendingValues(cr)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cr, nil
}

// preflightReleaseFlags are the release inputs shared by standalone and
// conversion preflight. Cobra's Changed state distinguishes the built-in chart
// default from a chart version the user explicitly selected.
type preflightReleaseFlags struct {
	operatorVersion         string
	operatorChartVersion    string
	operatorChartRepository string
	operatorChartPlainHTTP  bool
	operatorNamespace       string
	isolationNamespaces     []string
	acknowledgeTakeover     bool
}

func (f *preflightReleaseFlags) addFlags(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.operatorVersion, "operator-version", "", "Operator image version; defaults to --operator-chart-version")
	cmd.Flags().StringVar(&f.operatorChartVersion, "operator-chart-version", defaultOperatorChartVersion, "Operator chart version checked for release compatibility (a leading v is accepted)")
	cmd.Flags().StringVar(&f.operatorChartRepository, "operator-chart-repository", "", "Operator chart OCI repository; defaults to the CR image-registry mirror or the public W&B repository")
	cmd.Flags().BoolVar(&f.operatorChartPlainHTTP, "operator-chart-plain-http", false, "Use plain HTTP for the operator chart registry lookup only (e.g. a mirror populated with wsm registry mirror --plain-http)")
	cmd.Flags().StringVar(&f.operatorNamespace, "operator-namespace", "wandb-operators", "Namespace of the installed operator Helm release, checked by helmApplyModeCheck")
	cmd.Flags().StringSliceVar(&f.isolationNamespaces, "isolation-namespaces", nil, "Namespaces watched by an operator configured with --isolation-namespaces; omit when its watch is unrestricted")
	cmd.Flags().BoolVar(&f.acknowledgeTakeover, "acknowledge-legacy-takeover", false, "Acknowledge that an existing v1 W&B CR is converted and taken over immediately when the v2 operator is installed")
}

func (f preflightReleaseFlags) execOptions(cmd *cobra.Command) preflight.ExecOptions {
	chartVersion := f.operatorChartVersion
	if f.operatorVersion != "" && !cmd.Flags().Changed("operator-chart-version") {
		chartVersion = f.operatorVersion
	}
	operatorVersion := f.operatorVersion
	if operatorVersion == "" {
		operatorVersion = chartVersion
	}
	return preflight.ExecOptions{
		OperatorVersion:         operatorVersion,
		OperatorChartVersion:    chartVersion,
		OperatorChartRepository: f.operatorChartRepository,
		OperatorChartPlainHTTP:  f.operatorChartPlainHTTP,
		WSMVersion:              preflightWSMVersion(version),
		RegistryAuth:            preflight.DockerRegistryAuth(),
		IsolationNamespaces:     slices.Clone(f.isolationNamespaces),

		LegacyCRTakeoverAcknowledged: f.acknowledgeTakeover,
	}
}

// operatorReleaseApplyMethod is swapped in tests so they don't need a cluster.
var operatorReleaseApplyMethod = operator.OperatorReleaseApplyMethod

// helmApplyMode reads the installed operator release for helmApplyModeCheck. The
// upgrade settings are the ones pkg/operator's DeployOperator uses.
func (f preflightReleaseFlags) helmApplyMode() *operatorPreflight.HelmApplyModeContext {
	mode := &operatorPreflight.HelmApplyModeContext{
		ReleaseName:      operator.OperatorReleaseName,
		ReleaseNamespace: f.operatorNamespace,
		UpgradeApplyMode: operator.OperatorUpgradeApplyMode,
		ForceConflicts:   operator.OperatorUpgradeForceConflicts,
	}
	found, applyMethod, err := operatorReleaseApplyMethod(f.operatorNamespace)
	if err != nil {
		mode.ReleaseLookupFailure = err.Error()
		return mode
	}
	mode.ReleaseFound = found
	mode.ReleaseApplyMethod = applyMethod
	return mode
}

// preflightWSMVersion keeps release builds comparable while treating `go run`
// and git-describe development strings as development builds rather than bad releases.
func preflightWSMVersion(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasSuffix(raw, "-dirty") || gitDescribeVersion.MatchString(raw) {
		return "dev"
	}
	normalized := strings.TrimPrefix(raw, "v")
	if _, err := semver.StrictNewVersion(normalized); err != nil {
		return "dev"
	}
	return raw
}

// optionalComponentFlags captures the effective Helm settings needed by
// optionalComponentConsistencyCheck and crdOwnershipConflictCheck. Both
// preflight entry points use the same flag definitions so standalone and
// conversion checks evaluate the same input.
type optionalComponentFlags struct {
	mocoEnabled     bool
	redisEnabled    bool
	seaweedEnabled  bool
	altinityEnabled bool
}

func (f *optionalComponentFlags) addFlags(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&f.mocoEnabled, "moco-enabled", true, "Effective moco.enabled Helm value used by optional-component and CRD ownership checks")
	cmd.Flags().BoolVar(&f.redisEnabled, "redis-operator-enabled", true, "Effective redis-operator.enabled Helm value used by optional-component and CRD ownership checks")
	cmd.Flags().BoolVar(&f.seaweedEnabled, "seaweedfs-operator-enabled", true, "Effective seaweedfs-operator.enabled Helm value used by optional-component and CRD ownership checks")
	cmd.Flags().BoolVar(&f.altinityEnabled, "altinity-clickhouse-operator-enabled", true, "Effective altinity-clickhouse-operator.enabled Helm value used by optional-component and CRD ownership checks")
}

func (f optionalComponentFlags) config() *operatorPreflight.OptionalComponentConfig {
	return &operatorPreflight.OptionalComponentConfig{
		MOCOEnabled:                       f.mocoEnabled,
		RedisOperatorEnabled:              f.redisEnabled,
		SeaweedFSOperatorEnabled:          f.seaweedEnabled,
		AltinityClickHouseOperatorEnabled: f.altinityEnabled,
	}
}

// runPreflight asks separately for checks that create cluster resources and
// checks that write to external systems. Declining either prompt reports only
// those checks as skipped; every other check still runs.
func runPreflight(ctx context.Context, cr *unstructured.Unstructured, opts preflight.ExecOptions) ([]preflight.CheckRun, error) {
	return runPreflightPlan(ctx, cr, preflight.PlanChecks(cr), opts)
}

// runCRPreflight runs only checks that can validate the candidate CR without
// contacting Kubernetes, registries, or configured backend services.
func runCRPreflight(ctx context.Context, cr *unstructured.Unstructured, opts preflight.ExecOptions) ([]preflight.CheckRun, error) {
	// Use the offline resolver so a future static check cannot turn a Secret
	// reference into an implicit Kubernetes read. Declining resource creation
	// and external writes likewise guarantees this path never prompts or mutates.
	opts.Offline = true
	opts.DeclinedResourceCreate = true
	opts.DeclinedReadWrite = true

	return runPreflightPlan(ctx, cr, crPreflightPlan(cr), opts)
}

func crPreflightPlan(cr *unstructured.Unstructured) []preflight.PlannedRun {
	return slices.DeleteFunc(preflight.PlanChecks(cr), func(run preflight.PlannedRun) bool {
		return run.Check.Type != operatorPreflight.TypeStatic
	})
}

func runPreflightPlan(
	ctx context.Context,
	cr *unstructured.Unstructured,
	plan []preflight.PlannedRun,
	opts preflight.ExecOptions,
) ([]preflight.CheckRun, error) {

	if needs := preflight.RequiringConfirmation(cr, plan, opts); len(needs) > 0 {
		fmt.Println("These checks create resources in the cluster:")
		for _, c := range needs {
			fmt.Printf("  %s (%s)\n", c.Name, joinResourceReqs(c.ResourceReqs))
		}
		if !confirmOnStdin("Run them? (If no, these will be skipped and all other checks will still run)") {
			opts.DeclinedResourceCreate = true
		}
		fmt.Println()
	}

	if needs := preflight.RequiringReadWriteConfirmation(cr, plan, opts); len(needs) > 0 {
		fmt.Println("These checks will write temporary objects to the configured external object store:")
		for _, c := range needs {
			fmt.Printf("  %s (%s)\n", c.Name, joinResourceReqs(c.ResourceReqs))
		}
		if confirmOnStdin("Run them? (If no, these will be skipped and all other checks will still run)") {
			opts.ObjectStoreWriteProbe = true
		} else {
			opts.DeclinedReadWrite = true
		}
		fmt.Println()
	}

	// Installed after the prompt so Ctrl+C at "Run them?" still exits. Cancelling ctx
	// lets a running probe pod's deferred delete run before we return.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	runs := preflight.ExecuteChecks(ctx, cr, plan, opts)
	if ctx.Err() != nil {
		return nil, errors.New("preflight interrupted")
	}
	return runs, nil
}

func joinResourceReqs(reqs []operatorPreflight.ResourceReq) string {
	parts := make([]string, len(reqs))
	for i, r := range reqs {
		parts[i] = string(r)
	}
	return strings.Join(parts, ", ")
}

func printPreflightResults(runs []preflight.CheckRun, verbose bool) {
	fmt.Print(formatPreflightResults(runs, verbose))
}

func formatPreflightResults(runs []preflight.CheckRun, verbose bool) string {
	var output strings.Builder
	for _, run := range runs {
		fmt.Fprintf(&output, "[%s] %s\n",
			strings.ToUpper(string(run.Result.Outcome)), run.Result.Check)
	}

	if len(runs) > 0 {
		output.WriteByte('\n')
	}
	output.WriteString(formatPreflightSummary(runs))
	output.WriteByte('\n')

	if verbose {
		for _, detail := range verbosePreflightDetails(runs) {
			output.WriteString(detail)
			output.WriteByte('\n')
		}
	}
	return output.String()
}

func formatPreflightSummary(runs []preflight.CheckRun) string {
	var passed, skipped, failed int
	for _, run := range runs {
		switch run.Result.Outcome {
		case operatorPreflight.OutcomePass:
			passed++
		case operatorPreflight.OutcomeSkipped:
			skipped++
		default:
			// FAIL and UNKNOWN both make the command exit non-zero, so the
			// user-facing summary counts both as failed checks.
			failed++
		}
	}
	return fmt.Sprintf("Preflight summary: %d passed, %d skipped, %d failed", passed, skipped, failed)
}

func verbosePreflightDetails(runs []preflight.CheckRun) []string {
	var details []string
	for _, run := range runs {
		switch run.Result.Outcome {
		case operatorPreflight.OutcomeFail, operatorPreflight.OutcomeUnknown:
			if message := strings.TrimSpace(run.Result.Message); message != "" {
				details = append(details, fmt.Sprintf("failure: %s (%s): %s",
					run.Result.Check, run.FieldPath, message))
			}
		case operatorPreflight.OutcomeSkipped:
			// The skip reason tells the user what was not verified here, e.g. workload
			// identity that only W&B pods can check. Skips the user asked for and
			// skips covered by another check (noticed below) are left out.
			message := strings.TrimSpace(run.Result.Message)
			if message != "" && !run.SkippedByCaller && run.Result.CoveredBy == "" {
				details = append(details, fmt.Sprintf("skipped: %s (%s): %s",
					run.Result.Check, run.FieldPath, message))
			}
		default:
			if message := actionablePreflightMessage(run.Result.Message); message != "" {
				details = append(details, message)
			}
		}

		if run.Result.CoveredBy != "" {
			notice := fmt.Sprintf("notice: %s (%s): %s; covered by %s",
				run.Result.Check, run.FieldPath,
				strings.TrimSpace(run.Result.Message), run.Result.CoveredBy)
			if networkOnlyInClusterChecks[run.Result.CoveredBy] {
				notice += "; " + networkOnlyCoverageNote
			}
			details = append(details, notice)
		}
	}
	return details
}

// networkOnlyInClusterChecks are the in-cluster probes that only open a TCP
// connection, so a local check they cover never had its credentials, TLS or
// server settings verified.
var networkOnlyInClusterChecks = map[string]bool{
	operatorPreflight.ExternalMysqlInClusterCheck:                   true,
	operatorPreflight.ExternalRedisInClusterCheck:                   true,
	operatorPreflight.ExternalClickHouseNonReplicatedInClusterCheck: true,
	operatorPreflight.ExternalClickHouseReplicatedInClusterCheck:    true,
}

const networkOnlyCoverageNote = "only network reachability from the cluster was verified, not credentials, TLS or server settings; run preflight from a host that can reach the service to verify them"

func actionablePreflightMessage(message string) string {
	lower := strings.ToLower(message)
	start := -1
	for _, marker := range []string{"warning:", "notice:"} {
		if i := strings.Index(lower, marker); i >= 0 && (start == -1 || i < start) {
			start = i
		}
	}
	if start == -1 {
		return ""
	}
	return strings.TrimSpace(message[start:])
}
