package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
	operatorPreflight "github.com/wandb/operator/pkg/preflight"
	"github.com/wandb/wsm/pkg/preflight"
)

func TestFormatPreflightResultsConcise(t *testing.T) {
	runs := preflightOutputTestRuns()

	got := formatPreflightResults(runs, false)
	want := "" +
		"[PASS] backendSelectionCheck\n" +
		"[PASS] optionalComponentConsistencyCheck\n" +
		"[SKIPPED] clusterCheck\n" +
		"[FAIL] externalMysqlCheck\n" +
		"[UNKNOWN] discoveryCheck\n" +
		"[SKIPPED] externalRedisCheck\n" +
		"\n" +
		"Preflight summary: 2 passed, 2 skipped, 2 failed\n"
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
		"Preflight summary: 2 passed, 2 skipped, 2 failed\n",
		"warning: weaveTrace is enabled and will deploy optional Weave workloads\n",
		"failure: externalMysqlCheck (spec.mysql.default.externalMysql): cannot connect to mysql.example:3306\n",
		"failure: discoveryCheck (spec): discovery unavailable\n",
		"notice: externalRedisCheck (spec.redis.default.externalRedis): not reachable from this machine; covered by externalRedisInClusterCheck\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("verbose output does not contain %q:\n%s", want, got)
		}
	}

	for _, unwanted := range []string{
		"selected backend: managed",
		"cluster check not run offline",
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

func TestPreflightCommandHasVerboseFlag(t *testing.T) {
	flag := PreflightCmd().Flags().Lookup("verbose")
	if flag == nil {
		t.Fatal("preflight command does not define --verbose")
	}
	if flag.DefValue != "false" {
		t.Errorf("--verbose default = %q, want false", flag.DefValue)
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
