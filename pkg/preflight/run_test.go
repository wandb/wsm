package preflight

import (
	"context"
	"errors"
	"strings"
	"testing"

	v1 "github.com/wandb/operator/api/v1"
	v2 "github.com/wandb/operator/api/v2"
	operatorPreflight "github.com/wandb/operator/pkg/preflight"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestReadCR(t *testing.T) {
	cr, err := ReadCR([]byte("apiVersion: apps.wandb.com/v2\nkind: WeightsAndBiases\nmetadata:\n  name: wandb\n  namespace: wandb\n"))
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

func TestExecuteChecksPassesHelmApplyModeContext(t *testing.T) {
	clusterClient := fake.NewClientBuilder().Build()
	helmContext := &operatorPreflight.HelmApplyModeContext{
		ReleaseName: "wandb-operator", ReleaseNamespace: "operators", ReleaseFound: true,
		ReleaseApplyMethod: operatorPreflight.HelmApplyModeServerSide,
		UpgradeApplyMode:   operatorPreflight.HelmApplyModeAuto,
		ForceConflicts:     true,
	}
	checked := false
	check := operatorPreflight.Check{
		Name:         operatorPreflight.HelmApplyModeCheck,
		CRField:      "spec",
		Type:         operatorPreflight.TypeCluster,
		ResourceReqs: []operatorPreflight.ResourceReq{operatorPreflight.ReqReadOnly},
		NewSpec:      func() any { return &map[string]any{} },
		Run: func(_ context.Context, _ any, env operatorPreflight.Env) operatorPreflight.Result {
			checked = true
			if env.HelmApplyMode != helmContext {
				t.Errorf("Helm apply-mode context = %#v, want supplied context", env.HelmApplyMode)
			}
			return operatorPreflight.NewResult(operatorPreflight.HelmApplyModeCheck, operatorPreflight.OutcomePass, "")
		},
	}
	cr := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}}}
	runs := ExecuteChecks(t.Context(), cr, []PlannedRun{{Check: check, FieldPath: "spec", value: map[string]any{}}}, ExecOptions{
		Client: clusterClient, HelmApplyMode: helmContext,
	})
	if !checked || len(runs) != 1 || runs[0].Result.Outcome != operatorPreflight.OutcomePass {
		t.Fatalf("checked = %v, runs = %+v", checked, runs)
	}
}

func TestRequiringConfirmation(t *testing.T) {
	var ran []string
	create := fakeCheck("createsPods", operatorPreflight.TypeConnection, &ran, operatorPreflight.ReqReadWrite, operatorPreflight.ReqResourceCreate)
	plan := []PlannedRun{
		{Check: fakeCheck("readOnly", operatorPreflight.TypeConnection, &ran, operatorPreflight.ReqReadOnly), FieldPath: "spec.a", value: map[string]any{}},
		{Check: create, FieldPath: "spec.objectStore.default.externalObjectStore", value: map[string]any{}},
		{Check: create, FieldPath: "spec.objectStore.other.externalObjectStore", value: map[string]any{}},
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

	// A skipped create check needs no confirmation, and the runnable check beside it still runs.
	skipped := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"annotations": map[string]any{operatorPreflight.SkipPreflightsAnnotation: "createsPods"},
		},
	}}
	if got := RequiringConfirmation(skipped, plan, ExecOptions{}); len(got) != 0 {
		t.Errorf("skipped: got %v, want none", got)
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
