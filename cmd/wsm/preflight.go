package main

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/spf13/cobra"
	operatorPreflight "github.com/wandb/operator/pkg/preflight"
	"github.com/wandb/wsm/pkg/kubectl"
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
		kubeContext             string
		namespace               string
		offline                 bool
		operatorVersion         string
		operatorChartVersion    string
		operatorChartRepository string
		objectStoreWriteProbe   bool
	)

	cmd := &cobra.Command{
		Use:   "preflight <cr-file>",
		Short: "Run the operator's preflight checks against a v2 WeightsAndBiases CR file",
		Args:  cobra.ExactArgs(1),
		Long: `Run the operator's preflight checks client-side against a v2 WeightsAndBiases CR file.

		  Checks are selected from the operator's preflight registry: each registered CR field
		  present in the file triggers its check. The checks found are listed with their type
		  (static, cluster, connection) and the access they need before any of them runs.

		  Checks that create resources (resourceCreate) ask for confirmation first; declining
		  skips those checks and continues with the others. With --offline the cluster is never contacted:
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
			data, err := os.ReadFile(args[0])
			if err != nil {
				return fmt.Errorf("failed to read CR file: %w", err)
			}
			cr, err := preflight.ReadCR(data)
			if err != nil {
				return fmt.Errorf("%s: %w", args[0], err)
			}
			// Mirrors deploy-v2, which places the CR in --wandb-namespace regardless of
			// the file's metadata.namespace, so Secrets resolve where they will live.
			if namespace != "" {
				cr.SetNamespace(namespace)
			}
			effectiveOperatorVersion := operatorVersion
			if effectiveOperatorVersion == "" {
				effectiveOperatorVersion = operatorChartVersion
			}
			runs, err := runPreflight(cmd.Context(), cr, preflight.ExecOptions{
				Offline:                 offline,
				OperatorVersion:         effectiveOperatorVersion,
				OperatorChartVersion:    operatorChartVersion,
				OperatorChartRepository: operatorChartRepository,
				WSMVersion:              preflightWSMVersion(version),
				RegistryAuth:            preflight.DockerRegistryAuth(),
				ObjectStoreWriteProbe:   objectStoreWriteProbe,
			})
			if err != nil {
				return err
			}
			printPreflightResults(runs)
			return preflight.Err(runs)
		},
	}

	cmd.Flags().StringVar(&kubeContext, "context", "", "Kubeconfig context used to resolve Secret-backed values (valueFrom.secretKeyRef)")
	cmd.Flags().StringVar(&namespace, "wandb-namespace", "", "Namespace the CR will be deployed to; overrides metadata.namespace and is where referenced Secrets are read (default: the CR's metadata.namespace)")
	cmd.Flags().BoolVar(&offline, "offline", false, "Don't contact the cluster: skip cluster checks and don't read Secrets; static and connection checks still run")
	cmd.Flags().StringVar(&operatorVersion, "operator-version", "", "Operator image version; defaults to --operator-chart-version")
	cmd.Flags().StringVar(&operatorChartVersion, "operator-chart-version", defaultOperatorChartVersion, "Operator chart version checked for release compatibility (a leading v is accepted)")
	cmd.Flags().StringVar(&operatorChartRepository, "operator-chart-repository", "", "Operator chart OCI repository; defaults to the CR image-registry mirror or the public W&B repository")
	cmd.Flags().BoolVar(&objectStoreWriteProbe, "object-store-write-probe", false, "Run the optional external object-store write/read/delete probe")

	return cmd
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

// runPreflight lists the checks found and, before running anything, asks once
// for all checks that create resources. Declining skips only those checks;
// every other check still runs.
func runPreflight(ctx context.Context, cr *unstructured.Unstructured, opts preflight.ExecOptions) ([]preflight.CheckRun, error) {
	plan := preflight.PlanChecks(cr)
	printPreflightPlan(plan, opts)

	if needs := preflight.RequiringConfirmation(cr, plan, opts); len(needs) > 0 {
		fmt.Println("These checks create resources in the cluster:")
		for _, c := range needs {
			fmt.Printf("  %s (%s)\n", c.Name, joinResourceReqs(c.ResourceReqs))
		}
		if !confirmOnStdin("Run them? (If no, these will be skipped and all other checks will still run)") {
			declined := make(map[string]bool, len(needs))
			for _, c := range needs {
				declined[c.Name] = true
			}
			plan = slices.DeleteFunc(plan, func(p preflight.PlannedRun) bool {
				return declined[p.Check.Name]
			})
		}
		fmt.Println()
	}

	return preflight.ExecuteChecks(ctx, cr, plan, opts), nil
}

func printPreflightPlan(plan []preflight.PlannedRun, opts preflight.ExecOptions) {
	if len(plan) == 0 {
		return
	}
	header := "Preflight checks found:"
	if opts.Offline {
		header = "Preflight checks found (offline: cluster checks are skipped):"
	}
	fmt.Println(header)
	for _, p := range plan {
		fmt.Printf("  %s (%s) [type: %s, access: %s]\n", p.Check.Name, p.FieldPath, p.Check.Type, joinResourceReqs(p.Check.ResourceReqs))
	}
	fmt.Println()
}

func joinResourceReqs(reqs []operatorPreflight.ResourceReq) string {
	parts := make([]string, len(reqs))
	for i, r := range reqs {
		parts[i] = string(r)
	}
	return strings.Join(parts, ", ")
}

func printPreflightResults(runs []preflight.CheckRun) {
	if len(runs) == 0 {
		fmt.Println("No preflight checks apply to this CR.")
		return
	}
	var unverified []string
	for _, r := range runs {
		line := fmt.Sprintf("[%s] %s (%s)", strings.ToUpper(string(r.Result.Outcome)), r.Result.Check, r.FieldPath)
		if r.Result.Message != "" {
			line += ": " + r.Result.Message
		}
		if r.Result.CoveredBy != "" {
			line += fmt.Sprintf("\n    covered by %s", r.Result.CoveredBy)
			unverified = append(unverified, r.FieldPath)
		}
		fmt.Println(line)
	}
	if len(unverified) > 0 {
		fmt.Printf("\nNot verified: credentials for %s. Run wsm from a host on the cluster network to verify them.\n", strings.Join(unverified, ", "))
	}
	fmt.Printf("\n%s\n", formatPreflightSummary(runs))
}

func formatPreflightSummary(runs []preflight.CheckRun) string {
	var passed, failed, skipped, unknown int
	for _, run := range runs {
		switch run.Result.Outcome {
		case operatorPreflight.OutcomePass:
			passed++
		case operatorPreflight.OutcomeFail:
			failed++
		case operatorPreflight.OutcomeSkipped:
			skipped++
		default:
			unknown++
		}
	}

	return fmt.Sprintf("Preflight summary: %d passed, %d failed, %d skipped, %d unknown", passed, failed, skipped, unknown)
}
