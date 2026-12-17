package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	apiv1 "github.com/wandb/operator/api/v1"
	operatorPreflight "github.com/wandb/operator/pkg/preflight"
	"github.com/wandb/wsm/pkg/preflight"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestFormatPreflightResultsConcise(t *testing.T) {
	runs := preflightOutputTestRuns()

	got := formatPreflightResults(runs, false)
	want := "" +
		"[PASS] backendSelectionCheck\n" +
		"[PASS] optionalComponentConsistencyCheck\n" +
		"[SKIPPED] clusterCheck\n" +
		"[SKIPPED] externalObjectStoreGCSCheck\n" +
		"[FAIL] externalMysqlCheck\n" +
		"[UNKNOWN] discoveryCheck\n" +
		"[SKIPPED] externalRedisCheck\n" +
		"\n" +
		"Preflight summary: 2 passed, 3 skipped, 2 failed\n"
	if got != want {
		t.Fatalf("formatPreflightResults() =\n%s\nwant:\n%s", got, want)
	}

	for _, unwanted := range []string{
		"spec.",
		"selected backend",
		"cluster check not run offline",
		"weaveTrace",
		"cannot connect",
		"discovery unavailable",
		"covered by",
	} {
		if strings.Contains(got, unwanted) {
			t.Errorf("concise output contains %q:\n%s", unwanted, got)
		}
	}
}

func TestFormatPreflightResultsVerboseActionableDetails(t *testing.T) {
	got := formatPreflightResults(preflightOutputTestRuns(), true)

	for _, want := range []string{
		"Preflight summary: 2 passed, 3 skipped, 2 failed\n",
		"skipped: externalObjectStoreGCSCheck (spec.objectStore.default.externalObjectStore): no secretKey; workload identity can only be verified from W&B pods\n",
		"warning: weaveTrace is enabled and will deploy optional Weave workloads\n",
		"failure: externalMysqlCheck (spec.mysql.default.externalMysql): cannot connect to mysql.example:3306\n",
		"failure: discoveryCheck (spec): discovery unavailable\n",
		"notice: externalRedisCheck (spec.redis.default.externalRedis): not reachable from this machine; covered by externalRedisInClusterCheck; only network reachability from the cluster was verified, not credentials, TLS or server settings; run preflight from a host that can reach the service to verify them\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("verbose output does not contain %q:\n%s", want, got)
		}
	}

	for _, unwanted := range []string{
		"selected backend: managed",
		"cluster check not run offline",
		"skipped: externalRedisCheck",
	} {
		if strings.Contains(got, unwanted) {
			t.Errorf("verbose output contains non-actionable text %q:\n%s", unwanted, got)
		}
	}
}

func TestActionablePreflightMessageKeepsWarningTail(t *testing.T) {
	message := "ClickHouse 25.8 is reachable; warning: OLAP compatibility was not evaluated; no OLAP flag is enabled"
	want := "warning: OLAP compatibility was not evaluated; no OLAP flag is enabled"
	if got := actionablePreflightMessage(message); got != want {
		t.Fatalf("actionablePreflightMessage() = %q, want %q", got, want)
	}
	if got := actionablePreflightMessage("selected W&B service account: existing"); got != "" {
		t.Fatalf("actionablePreflightMessage() = %q, want empty", got)
	}
	if got := actionablePreflightMessage("configuration checked; notice: admin console is disabled"); got != "notice: admin console is disabled" {
		t.Fatalf("actionablePreflightMessage() = %q, want notice", got)
	}
}

func TestPreflightEntryPointsHaveSharedFlags(t *testing.T) {
	commands := map[string]*cobra.Command{
		"preflight":  PreflightCmd(),
		"convert-v2": ConvertV2Cmd(),
	}
	wantDefaults := map[string]string{
		"verbose":                              "false",
		"moco-enabled":                         "true",
		"redis-operator-enabled":               "true",
		"seaweedfs-operator-enabled":           "true",
		"altinity-clickhouse-operator-enabled": "true",
	}
	for commandName, command := range commands {
		for flagName, wantDefault := range wantDefaults {
			flag := command.Flags().Lookup(flagName)
			if flag == nil {
				t.Errorf("%s command does not define --%s", commandName, flagName)
				continue
			}
			if flag.DefValue != wantDefault {
				t.Errorf("%s --%s default = %q, want %q", commandName, flagName, flag.DefValue, wantDefault)
			}
		}
	}
}

func TestCRPreflightPlanContainsOnlyStaticReadOnlyChecks(t *testing.T) {
	cr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps.wandb.com/v2",
		"kind":       "WeightsAndBiases",
		"metadata": map[string]any{
			"name":      "wandb",
			"namespace": "wandb",
		},
		"spec": map[string]any{},
	}}

	plan := crPreflightPlan(cr)
	if len(plan) == 0 {
		t.Fatal("CR preflight plan is empty")
	}

	seen := map[string]bool{}
	for _, run := range plan {
		seen[run.Check.Name] = true

		if run.Check.Type != operatorPreflight.TypeStatic {
			t.Errorf("%s has type %s, want %s",
				run.Check.Name, run.Check.Type, operatorPreflight.TypeStatic)
		}
		if preflight.NeedsConfirmation(run.Check) {
			t.Errorf("%s creates cluster resources", run.Check.Name)
		}
		if run.Check.Requires(operatorPreflight.ReqReadWrite) {
			t.Errorf("%s writes to an external system", run.Check.Name)
		}
	}

	if !seen[operatorPreflight.HostnameConfigurationCheck] {
		t.Error("hostnameConfigurationCheck is missing from the CR-only plan")
	}
	if seen[operatorPreflight.ServerManifestCheck] {
		t.Error("serverManifestCheck is present in the CR-only plan")
	}
	if seen[operatorPreflight.KubernetesCompatibilityCheck] {
		t.Error("kubernetesCompatibilityCheck is present in the CR-only plan")
	}
}

func TestOptionalComponentFlagsConfig(t *testing.T) {
	var flags optionalComponentFlags
	command := &cobra.Command{Use: "test"}
	flags.addFlags(command)
	if err := command.ParseFlags([]string{
		"--moco-enabled=false",
		"--redis-operator-enabled=false",
		"--seaweedfs-operator-enabled=false",
		"--altinity-clickhouse-operator-enabled=false",
	}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	config := flags.config()
	if config.MOCOEnabled || config.RedisOperatorEnabled || config.SeaweedFSOperatorEnabled ||
		config.AltinityClickHouseOperatorEnabled {
		t.Errorf("config = %+v, want every optional component disabled", config)
	}
}

func TestPreflightCommandHasOperatorNamespaceFlag(t *testing.T) {
	flag := PreflightCmd().Flags().Lookup("operator-namespace")
	if flag == nil {
		t.Fatal("preflight command does not define --operator-namespace")
	}
	if flag.DefValue != "wandb-operators" {
		t.Errorf("--operator-namespace default = %q, want wandb-operators", flag.DefValue)
	}
}

func TestPreflightCommandConfirmsObjectStoreWritesInsteadOfExposingAFlag(t *testing.T) {
	if flag := PreflightCmd().Flags().Lookup("object-store-write-probe"); flag != nil {
		t.Fatalf("preflight command still exposes --object-store-write-probe: %#v", flag)
	}
}

func TestPreflightCommandsHaveLegacyTakeoverAcknowledgementFlag(t *testing.T) {
	for name, cmd := range map[string]*cobra.Command{
		"preflight":  PreflightCmd(),
		"convert-v2": ConvertV2Cmd(),
	} {
		flag := cmd.Flags().Lookup("acknowledge-legacy-takeover")
		if flag == nil {
			t.Errorf("%s command does not define --acknowledge-legacy-takeover", name)
			continue
		}
		if flag.DefValue != "false" {
			t.Errorf("%s --acknowledge-legacy-takeover default = %q, want false", name, flag.DefValue)
		}
	}
}

func preflightOutputTestRuns() []preflight.CheckRun {
	return []preflight.CheckRun{
		{FieldPath: "spec", Result: operatorPreflight.Result{
			Check: "backendSelectionCheck", Outcome: operatorPreflight.OutcomePass,
			Message: "selected backend: managed",
		}},
		{FieldPath: "spec", Result: operatorPreflight.Result{
			Check: "optionalComponentConsistencyCheck", Outcome: operatorPreflight.OutcomePass,
			Message: "configuration checked; warning: weaveTrace is enabled and will deploy optional Weave workloads",
		}},
		{FieldPath: "spec", Result: operatorPreflight.Result{
			Check: "clusterCheck", Outcome: operatorPreflight.OutcomeSkipped,
			Message: "cluster check not run offline",
		}, SkippedByCaller: true},
		{FieldPath: "spec.objectStore.default.externalObjectStore", Result: operatorPreflight.Result{
			Check: "externalObjectStoreGCSCheck", Outcome: operatorPreflight.OutcomeSkipped,
			Message: "no secretKey; workload identity can only be verified from W&B pods",
		}},
		{FieldPath: "spec.mysql.default.externalMysql", Result: operatorPreflight.Result{
			Check: "externalMysqlCheck", Outcome: operatorPreflight.OutcomeFail,
			Message: "cannot connect to mysql.example:3306",
		}},
		{FieldPath: "spec", Result: operatorPreflight.Result{
			Check: "discoveryCheck", Outcome: operatorPreflight.OutcomeUnknown,
			Message: "discovery unavailable",
		}},
		{FieldPath: "spec.redis.default.externalRedis", Result: operatorPreflight.Result{
			Check: "externalRedisCheck", Outcome: operatorPreflight.OutcomeSkipped,
			Message: "not reachable from this machine", CoveredBy: "externalRedisInClusterCheck",
		}},
	}
}

func TestReadPreflightCRFillsLegacyPendingValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wandb-v2.yaml")
	data := `apiVersion: apps.wandb.com/v2
kind: WeightsAndBiases
metadata:
  name: wandb
  namespace: default
  annotations:
    ` + apiv1.MySQLPendingAnnotation + `: '{"host":"mysql.example.com","port":3306,"database":"wandb","user":"wandb","password":"literal"}'
spec:
  mysql:
    default:
      externalMysql: {}
`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	cr, err := readPreflightCR(path, "wandb")
	if err != nil {
		t.Fatalf("readPreflightCR: %v", err)
	}
	if cr.GetNamespace() != "wandb" {
		t.Errorf("namespace = %q, want wandb", cr.GetNamespace())
	}
	if host, _, _ := unstructured.NestedString(cr.Object, "spec", "mysql", "default", "externalMysql", "host", "value"); host != "mysql.example.com" {
		t.Errorf("externalMysql host = %q, want mysql.example.com", host)
	}
	if onDisk, _ := os.ReadFile(path); string(onDisk) != data {
		t.Error("readPreflightCR modified the CR file")
	}
}

func TestVerboseCoverageNoteOnlyForNetworkOnlyProbes(t *testing.T) {
	covered := func(check, by string) preflight.CheckRun {
		return preflight.CheckRun{FieldPath: "spec", Result: operatorPreflight.Result{
			Check: check, Outcome: operatorPreflight.OutcomeSkipped, Message: "not reachable from this machine", CoveredBy: by,
		}}
	}
	details := verbosePreflightDetails([]preflight.CheckRun{
		covered(operatorPreflight.ExternalMysqlCheck, operatorPreflight.ExternalMysqlInClusterCheck),
		covered(operatorPreflight.ExternalObjectStoreS3Check, operatorPreflight.ExternalObjectStoreS3InClusterCheck),
	})
	if len(details) != 2 {
		t.Fatalf("details = %q, want 2 notices", details)
	}
	if !strings.Contains(details[0], networkOnlyCoverageNote) {
		t.Errorf("MySQL notice lacks the network-only note: %q", details[0])
	}
	if strings.Contains(details[1], networkOnlyCoverageNote) {
		t.Errorf("object-store notice has the network-only note: %q", details[1])
	}
}
