package preflight

import (
	"context"
	"reflect"
	"strings"
	"testing"

	operatorPreflight "github.com/wandb/operator/pkg/preflight"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const mysqlField = "spec.mysql.default.externalMysql"

func run(check string, field string, outcome operatorPreflight.Outcome, failure operatorPreflight.FailureKind) CheckRun {
	return CheckRun{FieldPath: field, Result: operatorPreflight.Result{
		Check: check, Outcome: outcome, Failure: failure, Message: "dial tcp: lookup db.wandb.svc: no such host",
	}}
}

func TestRegistryHasMysqlCoverage(t *testing.T) {
	// collapse reads Covers from the registry; the cases below assume this relation exists.
	if got := operatorPreflight.Checks[operatorPreflight.ExternalMysqlInClusterCheck].Covers; !reflect.DeepEqual(got, []string{operatorPreflight.ExternalMysqlCheck}) {
		t.Fatalf("%s.Covers = %v, want [%s]", operatorPreflight.ExternalMysqlInClusterCheck, got, operatorPreflight.ExternalMysqlCheck)
	}
}

func TestCollapse(t *testing.T) {
	const (
		inCluster = operatorPreflight.ExternalMysqlInClusterCheck
		local     = operatorPreflight.ExternalMysqlCheck
		pass      = operatorPreflight.OutcomePass
		fail      = operatorPreflight.OutcomeFail
		skipped   = operatorPreflight.OutcomeSkipped
		unknown   = operatorPreflight.OutcomeUnknown
		unreach   = operatorPreflight.FailureUnreachable
		rejected  = operatorPreflight.FailureRejected
	)
	tests := []struct {
		name          string
		runs          []CheckRun
		wantOutcome   operatorPreflight.Outcome // of the local run, runs[1]
		wantCoveredBy string
	}{
		{
			name:          "in-cluster pass covers an unreachable local failure",
			runs:          []CheckRun{run(inCluster, mysqlField, pass, ""), run(local, mysqlField, fail, unreach)},
			wantOutcome:   skipped,
			wantCoveredBy: inCluster,
		},
		{
			name:        "a rejected local failure stays a failure",
			runs:        []CheckRun{run(inCluster, mysqlField, pass, ""), run(local, mysqlField, fail, rejected)},
			wantOutcome: fail,
		},
		{
			name:        "a failure without a kind stays a failure",
			runs:        []CheckRun{run(inCluster, mysqlField, pass, ""), run(local, mysqlField, fail, "")},
			wantOutcome: fail,
		},
		{
			name:        "a failing in-cluster check covers nothing",
			runs:        []CheckRun{run(inCluster, mysqlField, fail, ""), run(local, mysqlField, fail, unreach)},
			wantOutcome: fail,
		},
		{
			name:        "a skipped in-cluster check covers nothing",
			runs:        []CheckRun{run(inCluster, mysqlField, skipped, ""), run(local, mysqlField, fail, unreach)},
			wantOutcome: fail,
		},
		{
			name:        "an unknown in-cluster check covers nothing",
			runs:        []CheckRun{run(inCluster, mysqlField, unknown, ""), run(local, mysqlField, fail, unreach)},
			wantOutcome: fail,
		},
		{
			name:        "a pass on another instance covers nothing",
			runs:        []CheckRun{run(inCluster, "spec.mysql.other.externalMysql", pass, ""), run(local, mysqlField, fail, unreach)},
			wantOutcome: fail,
		},
		{
			name:        "a local pass is left alone",
			runs:        []CheckRun{run(inCluster, mysqlField, pass, ""), run(local, mysqlField, pass, "")},
			wantOutcome: pass,
		},
		{
			name:        "covering works whichever run comes first",
			runs:        []CheckRun{run(local, mysqlField, fail, unreach), run(inCluster, mysqlField, pass, "")},
			wantOutcome: skipped, // checked on runs[0] below
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			collapse(tt.runs)
			var got operatorPreflight.Result
			for _, r := range tt.runs {
				if r.Result.Check == local {
					got = r.Result
				}
			}
			if got.Outcome != tt.wantOutcome {
				t.Errorf("local outcome = %q, want %q", got.Outcome, tt.wantOutcome)
			}
			wantCoveredBy := tt.wantCoveredBy
			if tt.wantOutcome == skipped {
				wantCoveredBy = inCluster
			}
			if got.CoveredBy != wantCoveredBy {
				t.Errorf("CoveredBy = %q, want %q", got.CoveredBy, wantCoveredBy)
			}
			if got.CoveredBy != "" && !strings.Contains(got.Message, "no such host") {
				t.Errorf("Message = %q, want the original error kept", got.Message)
			}
			for _, r := range tt.runs {
				if r.Result.Check == inCluster && r.Result.CoveredBy != "" {
					t.Errorf("covering run was itself marked covered: %+v", r.Result)
				}
			}
		})
	}
}

func TestCollapseKeepsErrPassing(t *testing.T) {
	runs := []CheckRun{
		run(operatorPreflight.ExternalMysqlInClusterCheck, mysqlField, operatorPreflight.OutcomePass, ""),
		run(operatorPreflight.ExternalMysqlCheck, mysqlField, operatorPreflight.OutcomeFail, operatorPreflight.FailureUnreachable),
	}
	if Err(runs) == nil {
		t.Fatal("Err = nil before collapse, want the unreachable failure")
	}
	collapse(runs)
	if err := Err(runs); err != nil {
		t.Errorf("Err after collapse = %v, want nil", err)
	}
}

func TestUnmetDependency(t *testing.T) {
	check := operatorPreflight.Check{Name: "child", DependsOn: []string{"a", "b"}}
	tests := []struct {
		name   string
		passed map[string]bool
		want   string
	}{
		{name: "no prerequisite ran", passed: map[string]bool{}, want: ""},
		{name: "every prerequisite passed", passed: map[string]bool{"a": true, "b": true}, want: ""},
		{name: "a prerequisite that never ran doesn't block", passed: map[string]bool{"a": true}, want: ""},
		{name: "a failed prerequisite blocks", passed: map[string]bool{"a": true, "b": false}, want: "b"},
		{name: "the first failed prerequisite is named", passed: map[string]bool{"a": false, "b": false}, want: "a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := unmetDependency(check, tt.passed); got != tt.want {
				t.Errorf("unmetDependency = %q, want %q", got, tt.want)
			}
		})
	}
	if got := unmetDependency(operatorPreflight.Check{Name: "root"}, map[string]bool{"a": false}); got != "" {
		t.Errorf("check without DependsOn: unmetDependency = %q, want empty", got)
	}
}

func planned(name string, field string, deps ...string) PlannedRun {
	return PlannedRun{Check: operatorPreflight.Check{Name: name, DependsOn: deps}, FieldPath: field}
}

func names(plan []PlannedRun) []string {
	out := make([]string, len(plan))
	for i, p := range plan {
		out[i] = p.Check.Name + "@" + p.FieldPath
	}
	return out
}

func TestOrderByDependsOn(t *testing.T) {
	tests := []struct {
		name string
		plan []PlannedRun
		want []string
	}{
		{
			name: "no dependencies keeps plan order",
			plan: []PlannedRun{planned("b", "spec"), planned("a", "spec"), planned("c", "spec")},
			want: []string{"b@spec", "a@spec", "c@spec"},
		},
		{
			name: "a dependent moves after its prerequisite",
			plan: []PlannedRun{planned("capacity", "spec", "manifest"), planned("manifest", "spec")},
			want: []string{"manifest@spec", "capacity@spec"},
		},
		{
			name: "chains order by depth",
			plan: []PlannedRun{planned("c", "spec", "b"), planned("b", "spec", "a"), planned("a", "spec")},
			want: []string{"a@spec", "b@spec", "c@spec"},
		},
		{
			name: "independent checks keep their relative order",
			plan: []PlannedRun{planned("z", "spec.z"), planned("child", "spec", "root"), planned("y", "spec.y"), planned("root", "spec")},
			want: []string{"z@spec.z", "y@spec.y", "root@spec", "child@spec"},
		},
		{
			name: "every instance of a dependent moves",
			plan: []PlannedRun{planned("child", "spec.a", "root"), planned("child", "spec.b", "root"), planned("root", "spec")},
			want: []string{"root@spec", "child@spec.a", "child@spec.b"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := names(tt.plan)
			got := names(orderByDependsOn(tt.plan))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("order = %v, want %v", got, tt.want)
			}
			if !reflect.DeepEqual(names(tt.plan), before) {
				t.Errorf("input plan was reordered in place: %v", names(tt.plan))
			}
		})
	}
}

func TestOrderByDependsOnRegistry(t *testing.T) {
	plan := []PlannedRun{
		{Check: operatorPreflight.Checks[operatorPreflight.ClusterCapacityCheck], FieldPath: "spec"},
		{Check: operatorPreflight.Checks[operatorPreflight.ServerManifestCheck], FieldPath: "spec"},
	}
	got := names(orderByDependsOn(plan))
	want := []string{operatorPreflight.ServerManifestCheck + "@spec", operatorPreflight.ClusterCapacityCheck + "@spec"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

// staticCheck is a static check (so ExecuteChecks never touches a cluster) that returns outcome and records that it ran.
func staticCheck(name string, outcome operatorPreflight.Outcome, ran *[]string, deps ...string) operatorPreflight.Check {
	c := fakeCheck(name, operatorPreflight.TypeStatic, ran, operatorPreflight.ReqReadOnly)
	c.DependsOn = deps
	c.Run = func(context.Context, any, operatorPreflight.Env) operatorPreflight.Result {
		*ran = append(*ran, name)
		return operatorPreflight.Result{Check: name, Outcome: outcome}
	}
	return c
}

func TestExecuteChecksDependsOn(t *testing.T) {
	const (
		pass = operatorPreflight.OutcomePass
		fail = operatorPreflight.OutcomeFail
	)
	tests := []struct {
		name        string
		rootOutcome operatorPreflight.Outcome
		skipRoot    bool
		wantRan     []string
		wantChild   operatorPreflight.Outcome
	}{
		{name: "prerequisite passes: dependent runs", rootOutcome: pass, wantRan: []string{"root", "child"}, wantChild: pass},
		{name: "prerequisite fails: dependent is skipped", rootOutcome: fail, wantRan: []string{"root"}, wantChild: operatorPreflight.OutcomeSkipped},
		{name: "prerequisite skipped by annotation: dependent is skipped", rootOutcome: pass, skipRoot: true, wantRan: []string{}, wantChild: operatorPreflight.OutcomeSkipped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ran := []string{}
			// Dependent first, so ExecuteChecks has to reorder it.
			plan := []PlannedRun{
				{Check: staticCheck("child", pass, &ran, "root"), FieldPath: "spec", value: map[string]any{}},
				{Check: staticCheck("root", tt.rootOutcome, &ran), FieldPath: "spec", value: map[string]any{}},
			}
			meta := map[string]any{}
			if tt.skipRoot {
				meta["annotations"] = map[string]any{operatorPreflight.SkipPreflightsAnnotation: "root"}
			}
			cr := &unstructured.Unstructured{Object: map[string]any{"metadata": meta}}

			runs := ExecuteChecks(context.Background(), cr, plan, ExecOptions{Offline: true})

			if !reflect.DeepEqual(ran, tt.wantRan) {
				t.Errorf("ran = %v, want %v", ran, tt.wantRan)
			}
			var child operatorPreflight.Result
			for _, r := range runs {
				if r.Result.Check == "child" {
					child = r.Result
				}
			}
			if child.Outcome != tt.wantChild {
				t.Errorf("child outcome = %q, want %q", child.Outcome, tt.wantChild)
			}
			if tt.wantChild == operatorPreflight.OutcomeSkipped && child.Message != "requires root to pass" {
				t.Errorf("child message = %q, want %q", child.Message, "requires root to pass")
			}
		})
	}
}
