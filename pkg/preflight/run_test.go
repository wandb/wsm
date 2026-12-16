package preflight

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	v1 "github.com/wandb/operator/api/v1"
	v2 "github.com/wandb/operator/api/v2"
	operatorPreflight "github.com/wandb/operator/pkg/preflight"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8sversion "k8s.io/apimachinery/pkg/version"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestReadCR(t *testing.T) {
	cr, err := ReadCR([]byte("apiVersion: apps.wandb.com/v2\nkind: WeightsAndBiases\nmetadata:\n  name: wandb\n  namespace: wandb\nspec: {}\n"))
	if err != nil {
		t.Fatalf("ReadCR: %v", err)
	}
	if cr.GetNamespace() != "wandb" {
		t.Errorf("namespace = %q, want wandb", cr.GetNamespace())
	}

	if _, err := ReadCR([]byte("apiVersion: apps.wandb.com/v1\nkind: WeightsAndBiases\n")); err == nil {
		t.Error("ReadCR accepted a v1 CR")
	}
	if _, err := ReadCR([]byte("spec: [")); err == nil {
		t.Error("ReadCR accepted invalid YAML")
	}
	for name, doc := range map[string]string{
		"omitted spec": "apiVersion: apps.wandb.com/v2\nkind: WeightsAndBiases\n",
		"null spec":    "apiVersion: apps.wandb.com/v2\nkind: WeightsAndBiases\nspec: null\n",
		"list spec":    "apiVersion: apps.wandb.com/v2\nkind: WeightsAndBiases\nspec: []\n",
	} {
		if _, err := ReadCR([]byte(doc)); err == nil {
			t.Errorf("ReadCR accepted a CR with %s", name)
		}
	}
}

func TestMatchCRField(t *testing.T) {
	obj := map[string]any{
		"spec": map[string]any{
			"mysql": map[string]any{
				"replica": map[string]any{"externalMysql": map[string]any{"host": "b"}},
				"default": map[string]any{"externalMysql": map[string]any{"host": "a"}},
				"managed": map[string]any{"managedMysql": map[string]any{}},
				"bad":     "not-a-map",
			},
		},
	}

	got := matchCRField(obj, strings.Split("spec.mysql.*.externalMysql", "."), "")
	want := []string{"spec.mysql.default.externalMysql", "spec.mysql.replica.externalMysql"}
	if len(got) != len(want) {
		t.Fatalf("got %d matches, want %d: %+v", len(got), len(want), got)
	}
	for i, m := range got {
		if m.path != want[i] {
			t.Errorf("match %d path = %q, want %q", i, m.path, want[i])
		}
	}

	if got := matchCRField(obj, strings.Split("spec.redis.*.externalRedis", "."), ""); len(got) != 0 {
		t.Errorf("absent field matched: %+v", got)
	}
}

func TestRunChecksSkipAnnotation(t *testing.T) {
	cr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps.wandb.com/v2",
		"kind":       "WeightsAndBiases",
		"metadata": map[string]any{
			"name":        "wandb",
			"namespace":   "wandb",
			"annotations": map[string]any{operatorPreflight.SkipPreflightsAnnotation: operatorPreflight.ExternalMysqlCheck},
		},
		"spec": map[string]any{
			"mysql": map[string]any{
				"default": map[string]any{"externalMysql": map[string]any{"host": map[string]any{"value": "127.0.0.1"}}},
			},
		},
	}}

	// The resolver must not be reached for a skipped check.
	resolve := func(context.Context, v2.ValueOrSecret) (string, error) {
		t.Fatal("resolver called for a skipped check")
		return "", nil
	}
	// Other registered checks (e.g. serverManifestCheck on "spec") match this CR too; only the skipped one matters.
	var runs []CheckRun
	for _, r := range RunChecks(context.Background(), cr, resolve) {
		if r.Result.Check == operatorPreflight.ExternalMysqlCheck {
			runs = append(runs, r)
		}
	}
	if len(runs) != 1 {
		t.Fatalf("got %d externalMysqlCheck runs, want 1: %+v", len(runs), runs)
	}
	if runs[0].Result.Outcome != operatorPreflight.OutcomeSkipped {
		t.Errorf("outcome = %q, want skipped", runs[0].Result.Outcome)
	}
	if runs[0].FieldPath != "spec.mysql.default.externalMysql" {
		t.Errorf("field path = %q", runs[0].FieldPath)
	}
	if err := Err(runs); err != nil {
		t.Errorf("Err on a skipped run = %v, want nil", err)
	}
}

func TestLegacySkipAliasesExpandToConnectionVariants(t *testing.T) {
	cr := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"annotations": map[string]any{
				operatorPreflight.SkipPreflightsAnnotation: strings.Join([]string{
					operatorPreflight.ExternalClickHouseCheck,
					operatorPreflight.ExternalObjectStoreCheck,
				}, ","),
			},
		},
	}}

	skip := skipList(cr)
	for _, name := range []string{
		operatorPreflight.ExternalClickHouseCheck,
		operatorPreflight.ExternalClickHouseNonReplicatedCheck,
		operatorPreflight.ExternalClickHouseReplicatedCheck,
		operatorPreflight.ExternalObjectStoreCheck,
		operatorPreflight.ExternalObjectStoreS3Check,
		operatorPreflight.ExternalObjectStoreGCSCheck,
		operatorPreflight.ExternalObjectStoreAzureCheck,
	} {
		if !skip[name] {
			t.Errorf("legacy annotation did not skip %s", name)
		}
	}

	plan := make([]PlannedRun, 0, 5)
	for _, name := range []string{
		operatorPreflight.ExternalClickHouseNonReplicatedCheck,
		operatorPreflight.ExternalClickHouseReplicatedCheck,
		operatorPreflight.ExternalObjectStoreS3Check,
		operatorPreflight.ExternalObjectStoreGCSCheck,
		operatorPreflight.ExternalObjectStoreAzureCheck,
	} {
		plan = append(plan, PlannedRun{
			Check:     operatorPreflight.Checks[name],
			FieldPath: "spec.test",
			value:     map[string]any{},
		})
	}
	runs := ExecuteChecks(context.Background(), cr, plan, ExecOptions{Offline: true})
	for _, run := range runs {
		if run.Result.Outcome != operatorPreflight.OutcomeSkipped {
			t.Errorf("%s outcome = %q, want skipped", run.Result.Check, run.Result.Outcome)
		}
	}
}

func TestExactVariantSkipDoesNotExpandToSiblingVariants(t *testing.T) {
	cr := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"annotations": map[string]any{
				operatorPreflight.SkipPreflightsAnnotation: operatorPreflight.ExternalObjectStoreS3Check,
			},
		},
	}}
	skip := skipList(cr)
	if !skip[operatorPreflight.ExternalObjectStoreS3Check] {
		t.Fatal("exact S3 variant was not skipped")
	}
	for _, name := range []string{
		operatorPreflight.ExternalObjectStoreGCSCheck,
		operatorPreflight.ExternalObjectStoreAzureCheck,
	} {
		if skip[name] {
			t.Errorf("exact S3 skip unexpectedly expanded to %s", name)
		}
	}
}

// RunChecks never asks, so it must never create resources, whatever kubeconfig is current on a laptop or CI runner.
func TestRunChecksDropsResourceCreateChecks(t *testing.T) {
	var creating []string
	for name, c := range operatorPreflight.Checks {
		if NeedsConfirmation(c) {
			creating = append(creating, name)
		}
	}
	if len(creating) == 0 {
		t.Skip("no registered check creates resources")
	}

	// Skip every other check that matches, so a resolver call can only come from a resource-creating check.
	cr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps.wandb.com/v2",
		"kind":       "WeightsAndBiases",
		"metadata": map[string]any{
			"name":      "wandb",
			"namespace": "wandb",
			"annotations": map[string]any{operatorPreflight.SkipPreflightsAnnotation: strings.Join([]string{
				operatorPreflight.ExternalMysqlCheck, operatorPreflight.ServerManifestCheck, operatorPreflight.ClusterCapacityCheck,
			}, ",")},
		},
		"spec": map[string]any{
			"mysql": map[string]any{
				"default": map[string]any{"externalMysql": map[string]any{
					"host": map[string]any{"value": "127.0.0.1"},
					"port": map[string]any{"value": "3306"},
				}},
			},
		},
	}}
	resolve := func(context.Context, v2.ValueOrSecret) (string, error) {
		t.Fatal("resolver called: a resource-creating check ran without confirmation")
		return "", nil
	}
	for _, r := range RunChecks(context.Background(), cr, resolve) {
		if NeedsConfirmation(operatorPreflight.Checks[r.Result.Check]) {
			t.Errorf("RunChecks returned %s (%s); resource-creating checks must be left out", r.Result.Check, r.FieldPath)
		}
	}
}

func TestErr(t *testing.T) {
	result := func(o operatorPreflight.Outcome) CheckRun {
		return CheckRun{FieldPath: "spec.mysql.default.externalMysql", Result: operatorPreflight.Result{Check: "c", Outcome: o}}
	}

	if err := Err(nil); err != nil {
		t.Errorf("Err(nil) = %v", err)
	}
	if err := Err([]CheckRun{result(operatorPreflight.OutcomePass), result(operatorPreflight.OutcomeSkipped)}); err != nil {
		t.Errorf("Err(pass, skipped) = %v", err)
	}

	err := Err([]CheckRun{result(operatorPreflight.OutcomeFail), result(operatorPreflight.OutcomeUnknown)})
	if err == nil {
		t.Fatal("Err(fail, unknown) = nil")
	}
	for _, s := range []string{"1 failed", "1 inconclusive"} {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("Err message %q missing %q", err, s)
		}
	}
}

func TestSecretResolverWithoutNamespace(t *testing.T) {
	resolve := SecretResolver("")

	if v, err := resolve(context.Background(), v2.ValueOrSecret{Value: "literal"}); err != nil || v != "literal" {
		t.Errorf("literal = (%q, %v), want (literal, nil)", v, err)
	}

	ref := v2.ValueOrSecret{ValueFrom: &v2.SecretValueSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: "mysql"},
		Key:                  "password",
	}}}
	if _, err := resolve(context.Background(), ref); err == nil || !strings.Contains(err.Error(), "metadata.namespace") {
		t.Errorf("secret ref with no namespace: err = %v, want a metadata.namespace error", err)
	}
}

func fakeCheck(name string, typ operatorPreflight.CheckType, ran *[]string, reqs ...operatorPreflight.ResourceReq) operatorPreflight.Check {
	return operatorPreflight.Check{
		Name:         name,
		Type:         typ,
		ResourceReqs: reqs,
		NewSpec:      func() any { return &map[string]any{} },
		Run: func(context.Context, any, operatorPreflight.Env) operatorPreflight.Result {
			*ran = append(*ran, name)
			return operatorPreflight.Result{Check: name, Outcome: operatorPreflight.OutcomePass}
		},
	}
}

func TestExecuteChecksOfflineSkipsClusterChecks(t *testing.T) {
	var ran []string
	plan := []PlannedRun{
		{Check: fakeCheck("static", operatorPreflight.TypeStatic, &ran, operatorPreflight.ReqReadOnly), FieldPath: "spec.a", value: map[string]any{}},
		{Check: fakeCheck("cluster", operatorPreflight.TypeCluster, &ran, operatorPreflight.ReqReadOnly), FieldPath: "spec.b", value: map[string]any{}},
		{Check: fakeCheck("conn", operatorPreflight.TypeConnection, &ran, operatorPreflight.ReqReadOnly), FieldPath: "spec.c", value: map[string]any{}},
	}
	cr := &unstructured.Unstructured{Object: map[string]any{}}

	runs := ExecuteChecks(context.Background(), cr, plan, ExecOptions{Offline: true})

	if len(ran) != 2 || ran[0] != "static" || ran[1] != "conn" {
		t.Fatalf("ran = %v, want [static conn]", ran)
	}
	want := []operatorPreflight.Outcome{operatorPreflight.OutcomePass, operatorPreflight.OutcomeSkipped, operatorPreflight.OutcomePass}
	for i, r := range runs {
		if r.Result.Outcome != want[i] {
			t.Errorf("%s outcome = %q, want %q", r.Result.Check, r.Result.Outcome, want[i])
		}
		if wantByCaller := r.Result.Check == "cluster"; r.SkippedByCaller != wantByCaller {
			t.Errorf("%s SkippedByCaller = %v, want %v", r.Result.Check, r.SkippedByCaller, wantByCaller)
		}
	}
}

func TestExecuteChecksPassesReleaseAndObjectStoreOptions(t *testing.T) {
	check := operatorPreflight.Check{
		Name:         "releaseOptions",
		Type:         operatorPreflight.TypeStatic,
		ResourceReqs: []operatorPreflight.ResourceReq{operatorPreflight.ReqReadOnly},
		NewSpec:      func() any { return &map[string]any{} },
		Run: func(_ context.Context, _ any, env operatorPreflight.Env) operatorPreflight.Result {
			if env.OperatorVersion != "2.0.0-beta.11" || env.OperatorChartVersion != "v2.0.0-beta.11" ||
				env.OperatorChartRepository != "oci://registry.example.com/wandb/charts/operator" ||
				env.OperatorChartPlainHTTP != true ||
				env.WSMVersion != "v2.21.3" || !env.ObjectStoreWriteProbe || env.Wandb == nil ||
				env.Wandb.Version != "0.86.2" {
				return operatorPreflight.Result{
					Check: "releaseOptions", Outcome: operatorPreflight.OutcomeFail,
					Message: "release or object-store options were not passed through",
				}
			}
			return operatorPreflight.Result{Check: "releaseOptions", Outcome: operatorPreflight.OutcomePass}
		},
	}
	plan := []PlannedRun{{Check: check, FieldPath: "spec", value: map[string]any{}}}
	cr := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"wandb": map[string]any{"version": "0.86.2"},
	}}}
	runs := ExecuteChecks(context.Background(), cr, plan, ExecOptions{
		OperatorVersion:         "2.0.0-beta.11",
		OperatorChartVersion:    "v2.0.0-beta.11",
		OperatorChartRepository: "oci://registry.example.com/wandb/charts/operator",
		OperatorChartPlainHTTP:  true,
		WSMVersion:              "v2.21.3",
		ObjectStoreWriteProbe:   true,
	})
	if len(runs) != 1 || runs[0].Result.Outcome != operatorPreflight.OutcomePass {
		t.Fatalf("runs = %+v, want one passing result", runs)
	}
}

func TestExecuteChecksPassesOptionalComponentConfig(t *testing.T) {
	components := &operatorPreflight.OptionalComponentConfig{
		MOCOEnabled:                       true,
		RedisOperatorEnabled:              false,
		SeaweedFSOperatorEnabled:          true,
		AltinityClickHouseOperatorEnabled: true,
	}
	check := operatorPreflight.Check{
		Name:         "componentConfig",
		Type:         operatorPreflight.TypeStatic,
		ResourceReqs: []operatorPreflight.ResourceReq{operatorPreflight.ReqReadOnly},
		NewSpec:      func() any { return &map[string]any{} },
		Run: func(_ context.Context, _ any, env operatorPreflight.Env) operatorPreflight.Result {
			if env.OptionalComponents != components {
				return operatorPreflight.Result{
					Check: "componentConfig", Outcome: operatorPreflight.OutcomeFail,
					Message: "optional component config was not passed through",
				}
			}
			return operatorPreflight.Result{Check: "componentConfig", Outcome: operatorPreflight.OutcomePass}
		},
	}
	plan := []PlannedRun{{Check: check, FieldPath: "spec", value: map[string]any{}}}
	runs := ExecuteChecks(context.Background(), &unstructured.Unstructured{}, plan,
		ExecOptions{OptionalComponents: components})
	if len(runs) != 1 || runs[0].Result.Outcome != operatorPreflight.OutcomePass {
		t.Fatalf("runs = %+v, want one passing result", runs)
	}
}

func TestMissingDefaultBackendResult(t *testing.T) {
	tests := []struct {
		name    string
		check   string
		spec    v2.WeightsAndBiasesSpec
		service string
	}{
		{
			name:  "mysql",
			check: operatorPreflight.MysqlBackendSelectionCheck,
			spec: v2.WeightsAndBiasesSpec{MySQL: map[string]v2.MySQLSpec{
				"primary": {},
			}},
			service: "spec.mysql",
		},
		{
			name:  "redis",
			check: operatorPreflight.RedisBackendSelectionCheck,
			spec: v2.WeightsAndBiasesSpec{Redis: map[string]v2.RedisSpec{
				"cache": {},
			}},
			service: "spec.redis",
		},
		{
			name:  "object store",
			check: operatorPreflight.ObjectStoreBackendSelectionCheck,
			spec: v2.WeightsAndBiasesSpec{ObjectStore: map[string]v2.ObjectStoreSpec{
				"files": {},
			}},
			service: "spec.objectStore",
		},
		{
			name:  "clickhouse",
			check: operatorPreflight.ClickHouseBackendSelectionCheck,
			spec: v2.WeightsAndBiasesSpec{ClickHouse: map[string]v2.ClickHouseSpec{
				"analytics": {},
			}},
			service: "spec.clickhouse",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, invalid := missingDefaultBackendResult(tt.check, &tt.spec)
			if !invalid {
				t.Fatal("missing default instance was accepted")
			}
			if result.Check != tt.check || result.Outcome != operatorPreflight.OutcomeFail {
				t.Fatalf("result = %+v, want failed %s", result, tt.check)
			}
			if !strings.Contains(result.Message, tt.service) || !strings.Contains(result.Message, v2.DefaultInstanceName) {
				t.Errorf("message = %q, want service and default instance", result.Message)
			}
		})
	}
}

func TestMissingDefaultBackendResultAllowsEmptyAndDefaultMaps(t *testing.T) {
	tests := []struct {
		name  string
		check string
		spec  v2.WeightsAndBiasesSpec
	}{
		{name: "empty mysql", check: operatorPreflight.MysqlBackendSelectionCheck},
		{
			name:  "default mysql",
			check: operatorPreflight.MysqlBackendSelectionCheck,
			spec: v2.WeightsAndBiasesSpec{MySQL: map[string]v2.MySQLSpec{
				v2.DefaultInstanceName: {},
			}},
		},
		{
			name:  "default redis",
			check: operatorPreflight.RedisBackendSelectionCheck,
			spec: v2.WeightsAndBiasesSpec{Redis: map[string]v2.RedisSpec{
				v2.DefaultInstanceName: {},
			}},
		},
		{
			name:  "default object store",
			check: operatorPreflight.ObjectStoreBackendSelectionCheck,
			spec: v2.WeightsAndBiasesSpec{ObjectStore: map[string]v2.ObjectStoreSpec{
				v2.DefaultInstanceName: {},
			}},
		},
		{
			name:  "default clickhouse",
			check: operatorPreflight.ClickHouseBackendSelectionCheck,
			spec: v2.WeightsAndBiasesSpec{ClickHouse: map[string]v2.ClickHouseSpec{
				v2.DefaultInstanceName: {},
			}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if result, invalid := missingDefaultBackendResult(tt.check, &tt.spec); invalid {
				t.Fatalf("valid backend map rejected: %+v", result)
			}
		})
	}
}

func TestExecuteChecksRejectsMissingDefaultBeforeSelectionCheck(t *testing.T) {
	ran := false
	check := operatorPreflight.Check{
		Name:         operatorPreflight.MysqlBackendSelectionCheck,
		Type:         operatorPreflight.TypeStatic,
		ResourceReqs: []operatorPreflight.ResourceReq{operatorPreflight.ReqReadOnly},
		NewSpec:      func() any { return &v2.WeightsAndBiasesSpec{} },
		Run: func(context.Context, any, operatorPreflight.Env) operatorPreflight.Result {
			ran = true
			return operatorPreflight.NewResult(operatorPreflight.MysqlBackendSelectionCheck, operatorPreflight.OutcomePass, "")
		},
	}
	plan := []PlannedRun{{
		Check:     check,
		FieldPath: "spec",
		value: map[string]any{"mysql": map[string]any{
			"primary": map[string]any{},
		}},
	}}

	runs := ExecuteChecks(context.Background(), &unstructured.Unstructured{}, plan, ExecOptions{Offline: true})
	if ran {
		t.Fatal("operator selection check ran before WSM rejected the missing default instance")
	}
	if len(runs) != 1 || runs[0].Result.Outcome != operatorPreflight.OutcomeFail {
		t.Fatalf("runs = %+v, want one failed result", runs)
	}
}

func TestRequiringConfirmation(t *testing.T) {
	var ran []string
	create := fakeCheck("createsPods", operatorPreflight.TypeConnection, &ran, operatorPreflight.ReqResourceCreate)
	write := fakeCheck("writesObjects", operatorPreflight.TypeConnection, &ran, operatorPreflight.ReqReadWrite)
	plan := []PlannedRun{
		{Check: fakeCheck("readOnly", operatorPreflight.TypeConnection, &ran, operatorPreflight.ReqReadOnly), FieldPath: "spec.a", value: map[string]any{}},
		{Check: create, FieldPath: "spec.objectStore.default.externalObjectStore", value: map[string]any{}},
		{Check: create, FieldPath: "spec.objectStore.other.externalObjectStore", value: map[string]any{}},
		{Check: write, FieldPath: "spec.objectStore.default.externalObjectStore", value: map[string]any{}},
		{Check: write, FieldPath: "spec.objectStore.other.externalObjectStore", value: map[string]any{}},
	}
	cr := &unstructured.Unstructured{Object: map[string]any{}}

	got := RequiringConfirmation(cr, plan, ExecOptions{})
	if len(got) != 1 || got[0].Name != "createsPods" {
		t.Errorf("online: got %v, want one createsPods", got)
	}
	// Offline still runs connection checks, so a resource-creating one still needs confirmation.
	if got := RequiringConfirmation(cr, plan, ExecOptions{Offline: true}); len(got) != 1 {
		t.Errorf("offline: got %v, want one createsPods", got)
	}
	writeChecks := RequiringReadWriteConfirmation(cr, plan, ExecOptions{})
	if len(writeChecks) != 1 || writeChecks[0].Name != "writesObjects" {
		t.Errorf("readWrite: got %v, want one writesObjects", writeChecks)
	}
	// External writes run from the WSM machine and remain eligible offline.
	if got := RequiringReadWriteConfirmation(cr, plan, ExecOptions{Offline: true}); len(got) != 1 {
		t.Errorf("offline readWrite: got %v, want one writesObjects", got)
	}

	// A skipped create check needs no confirmation, and the runnable check beside it still runs.
	skipped := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"annotations": map[string]any{
				operatorPreflight.SkipPreflightsAnnotation: "createsPods,writesObjects",
			},
		},
	}}
	if got := RequiringConfirmation(skipped, plan, ExecOptions{}); len(got) != 0 {
		t.Errorf("skipped: got %v, want none", got)
	}
	if got := RequiringReadWriteConfirmation(skipped, plan, ExecOptions{}); len(got) != 0 {
		t.Errorf("skipped readWrite: got %v, want none", got)
	}
	runs := ExecuteChecks(context.Background(), skipped, plan, ExecOptions{})
	if len(ran) != 1 || ran[0] != "readOnly" {
		t.Errorf("skipped: ran = %v, want only [readOnly]", ran)
	}
	for _, r := range runs[1:] {
		if r.Result.Outcome != operatorPreflight.OutcomeSkipped {
			t.Errorf("%s (%s) outcome = %q, want skipped", r.Result.Check, r.FieldPath, r.Result.Outcome)
		}
	}
}

func TestOfflineResolverRejectsSecretRefs(t *testing.T) {
	if v, err := offlineResolver(context.Background(), v2.ValueOrSecret{Value: "literal"}); err != nil || v != "literal" {
		t.Errorf("literal = (%q, %v), want (literal, nil)", v, err)
	}
	ref := v2.ValueOrSecret{ValueFrom: &v2.SecretValueSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: "mysql"},
		Key:                  "password",
	}}}
	if _, err := offlineResolver(context.Background(), ref); !errors.Is(err, operatorPreflight.ErrSecretUnavailable) {
		t.Errorf("secret ref offline: err = %v, want ErrSecretUnavailable", err)
	}
}

func TestPlansClusterCheckIgnoresSkippedChecks(t *testing.T) {
	plan := []PlannedRun{{Check: operatorPreflight.Checks[operatorPreflight.ExternalMysqlInClusterCheck]}}
	if !plansClusterCheck(plan, ExecOptions{}, nil) {
		t.Fatal("cluster check not planned without a skip list")
	}
	skip := map[string]bool{operatorPreflight.ExternalMysqlInClusterCheck: true}
	if plansClusterCheck(plan, ExecOptions{}, skip) {
		t.Error("a cluster check listed in skipPreflights still triggers cluster discovery")
	}
}

func TestPodLocalManifestResult(t *testing.T) {
	spec := &v2.WeightsAndBiasesSpec{Wandb: v2.WandbAppSpec{ManifestRepository: "file:///manifests"}}
	result, podLocal := podLocalManifestResult(operatorPreflight.ServerManifestCheck, spec)
	if !podLocal || result.Outcome != operatorPreflight.OutcomeSkipped {
		t.Fatalf("file:// repository = (%+v, %v), want skipped", result, podLocal)
	}
	if _, podLocal := podLocalManifestResult(operatorPreflight.MysqlBackendSelectionCheck, spec); podLocal {
		t.Error("guard applied to a check other than the server manifest check")
	}
	oci := &v2.WeightsAndBiasesSpec{Wandb: v2.WandbAppSpec{ManifestRepository: "oci://registry.example.com/wandb/server-manifest"}}
	if _, podLocal := podLocalManifestResult(operatorPreflight.ServerManifestCheck, oci); podLocal {
		t.Error("guard applied to an oci:// repository")
	}
}

func TestExecuteChecksStopsWhenCancelled(t *testing.T) {
	cr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps.wandb.com/v2",
		"kind":       "WeightsAndBiases",
		"metadata":   map[string]any{"name": "wandb", "namespace": "wandb"},
		"spec":       map[string]any{"wandb": map[string]any{"version": "0.86.0"}},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if runs := ExecuteChecks(ctx, cr, PlanChecks(cr), ExecOptions{Offline: true}); len(runs) != 0 {
		t.Errorf("cancelled run started %d checks, want 0", len(runs))
	}
}

// The in-cluster MySQL probe only proves the port is open, so it may stand in for
// an unreachable failure but never for a rejected one (bad CA, wrong password).
func TestCollapseKeepsRejectedFailures(t *testing.T) {
	for _, tt := range []struct {
		failure operatorPreflight.FailureKind
		want    operatorPreflight.Outcome
	}{
		{operatorPreflight.FailureUnreachable, operatorPreflight.OutcomeSkipped},
		{operatorPreflight.FailureRejected, operatorPreflight.OutcomeFail},
	} {
		runs := []CheckRun{
			{FieldPath: "spec.mysql.default.externalMysql", Result: operatorPreflight.Result{
				Check: operatorPreflight.ExternalMysqlCheck, Outcome: operatorPreflight.OutcomeFail, Failure: tt.failure,
				Message: "tls: failed to verify certificate"}},
			{FieldPath: "spec.mysql.default.externalMysql", Result: operatorPreflight.Result{
				Check: operatorPreflight.ExternalMysqlInClusterCheck, Outcome: operatorPreflight.OutcomePass}},
		}
		collapse(runs)
		if got := runs[0].Result.Outcome; got != tt.want {
			t.Errorf("failure %q next to a passing in-cluster probe: outcome = %q, want %q", tt.failure, got, tt.want)
		}
	}
}

func TestExecuteChecksPassesCRIdentity(t *testing.T) {
	var got operatorPreflight.Env
	check := operatorPreflight.Check{
		Name:         "crIdentity",
		Type:         operatorPreflight.TypeStatic,
		ResourceReqs: []operatorPreflight.ResourceReq{operatorPreflight.ReqReadOnly},
		NewSpec:      func() any { return &map[string]any{} },
		Run: func(_ context.Context, _ any, env operatorPreflight.Env) operatorPreflight.Result {
			got = env
			return operatorPreflight.Result{Check: "crIdentity", Outcome: operatorPreflight.OutcomePass}
		},
	}
	cr := &unstructured.Unstructured{Object: map[string]any{}}
	cr.SetName("wandb")
	cr.SetNamespace("wandb-ns")
	cr.SetUID("uid-1")
	cr.SetAnnotations(map[string]string{
		"legacy.operator.wandb.com/v1-chart":  "{}",
		"legacy.operator.wandb.com/v1-values": `{"global":{}}`,
	})
	plan := []PlannedRun{{Check: check, FieldPath: "spec.mysql.default", value: map[string]any{}}}
	ExecuteChecks(context.Background(), cr, plan, ExecOptions{Offline: true})

	if got.CRName != "wandb" || got.CRUID != "uid-1" || got.Namespace != "wandb-ns" ||
		!got.ConvertedFromV1 || got.LegacyV1ValuesJSON != `{"global":{}}` || got.FieldPath != "spec.mysql.default" {
		t.Errorf("env = {CRName:%q CRUID:%q Namespace:%q ConvertedFromV1:%v LegacyV1ValuesJSON:%q FieldPath:%q}",
			got.CRName, got.CRUID, got.Namespace, got.ConvertedFromV1, got.LegacyV1ValuesJSON, got.FieldPath)
	}
}

func TestCRNameValidationCheckSeesCRName(t *testing.T) {
	cr, err := ReadCR([]byte("apiVersion: apps.wandb.com/v2\nkind: WeightsAndBiases\nmetadata:\n  name: wandb-preflight\n  namespace: wandb\nspec: {}\n"))
	if err != nil {
		t.Fatalf("ReadCR: %v", err)
	}
	check := operatorPreflight.Checks[operatorPreflight.CRNameValidationCheck]
	plan := []PlannedRun{{Check: check, FieldPath: "spec", value: map[string]any{}}}
	runs := ExecuteChecks(context.Background(), cr, plan, ExecOptions{Offline: true})
	if len(runs) != 1 || runs[0].Result.Outcome != operatorPreflight.OutcomePass {
		t.Fatalf("runs = %+v, want crNameValidationCheck to pass", runs)
	}
}

// The chart lookup must reach a plain-HTTP mirror only when OperatorChartPlainHTTP
// is set; by default it stays on HTTPS and never gets an HTTP response.
func TestReleaseCompatibilityOperatorChartPlainHTTP(t *testing.T) {
	for _, tc := range []struct {
		name      string
		plainHTTP bool
		contacted bool
	}{
		{name: "HTTPS by default"},
		{name: "plain HTTP when enabled", plainHTTP: true, contacted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				http.NotFound(w, r)
			}))
			server.Config.ErrorLog = log.New(io.Discard, "", 0)
			server.Start()
			defer server.Close()

			spec := map[string]any{"wandb": map[string]any{"version": "0.86.2"}}
			cr := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
			check := operatorPreflight.Checks[operatorPreflight.ReleaseCompatibilityCheck]
			plan := []PlannedRun{{Check: check, FieldPath: "spec", value: spec}}
			runs := ExecuteChecks(context.Background(), cr, plan, ExecOptions{
				Offline:                 true,
				OperatorChartVersion:    "2.0.0-beta.10",
				OperatorChartRepository: "oci://" + server.Listener.Addr().String() + "/wandb/charts/operator",
				OperatorChartPlainHTTP:  tc.plainHTTP,
				WSMVersion:              "dev",
			})
			if len(runs) != 1 || runs[0].Result.Outcome == operatorPreflight.OutcomePass {
				t.Fatalf("runs = %+v, want one non-passing result for a missing chart", runs)
			}
			if got := requests.Load() > 0; got != tc.contacted {
				t.Fatalf("HTTP registry contacted = %v, want %v (result: %s)", got, tc.contacted, runs[0].Result.Message)
			}
		})
	}
}

type stubDiscovery struct{}

func (stubDiscovery) ServerVersion() (*k8sversion.Info, error) {
	return &k8sversion.Info{Major: "1", Minor: "35", GitVersion: "v1.35.0"}, nil
}

func (stubDiscovery) ServerResourcesForGroupVersion(string) (*metav1.APIResourceList, error) {
	return &metav1.APIResourceList{}, nil
}

func TestExecuteChecksPassesDiscovery(t *testing.T) {
	var got operatorPreflight.KubernetesDiscovery
	check := operatorPreflight.Check{
		Name:         "discovery",
		Type:         operatorPreflight.TypeStatic,
		ResourceReqs: []operatorPreflight.ResourceReq{operatorPreflight.ReqReadOnly},
		NewSpec:      func() any { return &map[string]any{} },
		Run: func(_ context.Context, _ any, env operatorPreflight.Env) operatorPreflight.Result {
			got = env.Discovery
			return operatorPreflight.Result{Check: "discovery", Outcome: operatorPreflight.OutcomePass}
		},
	}
	plan := []PlannedRun{{Check: check, FieldPath: "spec", value: map[string]any{}}}
	ExecuteChecks(context.Background(), &unstructured.Unstructured{}, plan,
		ExecOptions{Offline: true, Discovery: stubDiscovery{}})
	if _, ok := got.(stubDiscovery); !ok {
		t.Fatalf("env.Discovery = %T, want stubDiscovery", got)
	}
}

func TestExecuteChecksPassesClusterScopedReader(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := storagev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	mode := storagev1.VolumeBindingImmediate
	storageClass := &storagev1.StorageClass{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "standard",
			Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"},
		},
		Provisioner:       "example.csi.io",
		VolumeBindingMode: &mode,
	}
	clusterClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(storageClass).Build()
	check := operatorPreflight.Check{
		Name:         "clusterScopedReader",
		Type:         operatorPreflight.TypeCluster,
		ResourceReqs: []operatorPreflight.ResourceReq{operatorPreflight.ReqReadOnly},
		NewSpec:      func() any { return &map[string]any{} },
		Run: func(ctx context.Context, _ any, env operatorPreflight.Env) operatorPreflight.Result {
			classes := &storagev1.StorageClassList{}
			if env.Reader == nil {
				return operatorPreflight.NewResult("clusterScopedReader", operatorPreflight.OutcomeFail,
					"cluster reader was not passed through")
			}
			if err := env.Reader.List(ctx, classes); err != nil || len(classes.Items) != 1 {
				return operatorPreflight.NewResult("clusterScopedReader", operatorPreflight.OutcomeFail,
					"cluster-scoped list did not return the StorageClass")
			}
			return operatorPreflight.NewResult("clusterScopedReader", operatorPreflight.OutcomePass, "")
		},
	}
	plan := []PlannedRun{{Check: check, FieldPath: "spec", value: map[string]any{}}}

	runs := ExecuteChecks(context.Background(), &unstructured.Unstructured{}, plan, ExecOptions{Client: clusterClient})
	if len(runs) != 1 || runs[0].Result.Outcome != operatorPreflight.OutcomePass {
		t.Fatalf("runs = %+v, want cluster-scoped reader check to pass", runs)
	}
}

func TestExecuteChecksPassesInstallerContext(t *testing.T) {
	var got operatorPreflight.Env
	check := operatorPreflight.Check{
		Name:         "installerContext",
		Type:         operatorPreflight.TypeStatic,
		ResourceReqs: []operatorPreflight.ResourceReq{operatorPreflight.ReqReadOnly},
		NewSpec:      func() any { return &map[string]any{} },
		Run: func(_ context.Context, _ any, env operatorPreflight.Env) operatorPreflight.Result {
			got = env
			return operatorPreflight.Result{Check: "installerContext", Outcome: operatorPreflight.OutcomePass}
		},
	}
	mode := &operatorPreflight.HelmApplyModeContext{ReleaseName: "wandb-operator", UpgradeApplyMode: "auto"}
	isolationNamespaces := []string{"wandb", "infrastructure"}
	plan := []PlannedRun{{Check: check, FieldPath: "spec", value: map[string]any{}}}
	ExecuteChecks(context.Background(), &unstructured.Unstructured{}, plan,
		ExecOptions{Offline: true, LegacyCRTakeoverAcknowledged: true, HelmApplyMode: mode,
			IsolationNamespaces: isolationNamespaces})
	if !got.LegacyCRTakeoverAcknowledged || got.HelmApplyMode != mode ||
		!slices.Equal(got.IsolationNamespaces, isolationNamespaces) {
		t.Errorf("env LegacyCRTakeoverAcknowledged=%v HelmApplyMode=%p IsolationNamespaces=%v, want true, %p, and %v",
			got.LegacyCRTakeoverAcknowledged, got.HelmApplyMode, got.IsolationNamespaces, mode, isolationNamespaces)
	}
}

func TestExecuteChecksLimitsClientToResourceCreatePlans(t *testing.T) {
	tests := []struct {
		name       string
		reqs       []operatorPreflight.ResourceReq
		skip       bool
		wantClient bool
	}{
		{name: "read-only plan", reqs: []operatorPreflight.ResourceReq{operatorPreflight.ReqReadOnly}},
		{name: "resource creation plan", reqs: []operatorPreflight.ResourceReq{operatorPreflight.ReqResourceCreate}, wantClient: true},
		{name: "skipped resource creation plan", reqs: []operatorPreflight.ResourceReq{operatorPreflight.ReqResourceCreate}, skip: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clusterClient := fake.NewClientBuilder().Build()
			checked := false
			check := operatorPreflight.Check{
				Name:         "namespacedReadCheck",
				CRField:      "spec",
				Type:         operatorPreflight.TypeCluster,
				ResourceReqs: tt.reqs,
				NewSpec:      func() any { return &map[string]any{} },
				Run: func(_ context.Context, _ any, env operatorPreflight.Env) operatorPreflight.Result {
					checked = true
					if env.Reader == nil {
						t.Error("cluster reader is nil")
					}
					if (env.Client != nil) != tt.wantClient {
						t.Errorf("cluster client present = %v, want %v", env.Client != nil, tt.wantClient)
					}
					if env.Namespace != "wandb" {
						t.Errorf("namespace = %q, want wandb", env.Namespace)
					}
					if env.CRName != "example" {
						t.Errorf("CR name = %q, want example", env.CRName)
					}
					if env.CRUID != "example-uid" {
						t.Errorf("CR UID = %q, want example-uid", env.CRUID)
					}
					if !env.ConvertedFromV1 {
						t.Error("converted-from-v1 metadata was not propagated")
					}
					if env.LegacyV1ValuesJSON != `{}` {
						t.Errorf("legacy v1 values = %q, want {}", env.LegacyV1ValuesJSON)
					}
					if !env.LegacyCRTakeoverAcknowledged {
						t.Error("legacy CR takeover acknowledgement was not propagated")
					}
					if env.FieldPath != "spec" {
						t.Errorf("field path = %q, want spec", env.FieldPath)
					}
					return operatorPreflight.Result{Check: "namespacedReadCheck", Outcome: operatorPreflight.OutcomePass}
				},
			}
			annotations := map[string]any{}
			if tt.skip {
				annotations[operatorPreflight.SkipPreflightsAnnotation] = check.Name
			}
			annotations[v1.V1ChartAnnotation] = `{"name":"operator-wandb"}`
			annotations[v1.V1ValuesAnnotation] = `{}`
			cr := &unstructured.Unstructured{Object: map[string]any{
				"metadata": map[string]any{
					"name": "example", "namespace": "wandb", "uid": "example-uid",
					"annotations": annotations,
				},
				"spec": map[string]any{},
			}}

			runs := ExecuteChecks(context.Background(), cr, []PlannedRun{{
				Check: check, FieldPath: "spec", value: map[string]any{},
			}}, ExecOptions{Client: clusterClient, LegacyCRTakeoverAcknowledged: true})
			if tt.skip {
				if plansResourceCreateCheck([]PlannedRun{{Check: check}}, ExecOptions{}, skipList(cr)) {
					t.Error("skipped resource-creation check exposed a write client")
				}
				if checked {
					t.Fatal("skipped check ran")
				}
				if len(runs) != 1 || runs[0].Result.Outcome != operatorPreflight.OutcomeSkipped {
					t.Fatalf("runs = %+v, want one skipped result", runs)
				}
			} else if !checked {
				t.Fatal("check did not run")
			}
		})
	}
}

// Declined resourceCreate checks stay in the results as skipped, so the summary counts them as --offline does.
func TestExecuteChecksReportsDeclinedResourceCreateChecksSkipped(t *testing.T) {
	cr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps.wandb.com/v2",
		"kind":       "WeightsAndBiases",
		"metadata":   map[string]any{"name": "wandb", "namespace": "wandb"},
		"spec": map[string]any{
			"mysql": map[string]any{
				"default": map[string]any{"externalMysql": map[string]any{
					"host": map[string]any{"value": "127.0.0.1"},
					"port": map[string]any{"value": "3306"},
				}},
			},
		},
	}}
	plan := slices.DeleteFunc(PlanChecks(cr), func(p PlannedRun) bool { return !NeedsConfirmation(p.Check) })
	if len(plan) == 0 {
		t.Skip("no registered resourceCreate check matches the CR")
	}
	opts := ExecOptions{
		DeclinedResourceCreate: true,
		Resolve: func(context.Context, v2.ValueOrSecret) (string, error) {
			t.Fatal("resolver called: a declined resource-creating check ran")
			return "", nil
		},
	}
	if needs := RequiringConfirmation(cr, plan, opts); len(needs) != 0 {
		t.Errorf("RequiringConfirmation after declining = %v, want none", needs)
	}

	runs := ExecuteChecks(context.Background(), cr, plan, opts)
	if len(runs) != len(plan) {
		t.Fatalf("got %d results for %d declined runs", len(runs), len(plan))
	}
	for _, r := range runs {
		if r.Result.Outcome != operatorPreflight.OutcomeSkipped || !strings.Contains(r.Result.Message, "declined") || !r.SkippedByCaller {
			t.Errorf("%s = %s %q (SkippedByCaller %v), want skipped as declined", r.Result.Check, r.Result.Outcome, r.Result.Message, r.SkippedByCaller)
		}
	}
}

func TestExecuteChecksReportsDeclinedReadWriteChecksSkipped(t *testing.T) {
	cr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps.wandb.com/v2",
		"kind":       "WeightsAndBiases",
		"metadata":   map[string]any{"name": "wandb", "namespace": "wandb"},
		"spec": map[string]any{
			"objectStore": map[string]any{
				"default": map[string]any{"externalObjectStore": map[string]any{
					"provider": map[string]any{"value": "s3"},
					"bucket":   map[string]any{"value": "wandb"},
				}},
			},
		},
	}}
	plan := slices.DeleteFunc(PlanChecks(cr), func(p PlannedRun) bool {
		return !p.Check.Requires(operatorPreflight.ReqReadWrite)
	})
	if len(plan) == 0 {
		t.Skip("no registered readWrite check matches the CR")
	}
	opts := ExecOptions{
		DeclinedReadWrite: true,
		Resolve: func(context.Context, v2.ValueOrSecret) (string, error) {
			t.Fatal("resolver called: a declined readWrite check ran")
			return "", nil
		},
	}
	if needs := RequiringReadWriteConfirmation(cr, plan, opts); len(needs) != 0 {
		t.Errorf("RequiringReadWriteConfirmation after declining = %v, want none", needs)
	}

	runs := ExecuteChecks(context.Background(), cr, plan, opts)
	if len(runs) != len(plan) {
		t.Fatalf("got %d results for %d declined runs", len(runs), len(plan))
	}
	for _, r := range runs {
		if r.Result.Outcome != operatorPreflight.OutcomeSkipped ||
			!strings.Contains(r.Result.Message, "declined") || !r.SkippedByCaller {
			t.Errorf("%s = %s %q (SkippedByCaller %v), want skipped as declined",
				r.Result.Check, r.Result.Outcome, r.Result.Message, r.SkippedByCaller)
		}
	}
}
