package main

import (
	"testing"

	operatorPreflight "github.com/wandb/operator/pkg/preflight"
	"github.com/wandb/wsm/pkg/preflight"
)

func TestFormatPreflightSummary(t *testing.T) {
	runs := []preflight.CheckRun{
		{Result: operatorPreflight.Result{Outcome: operatorPreflight.OutcomePass}},
		{Result: operatorPreflight.Result{Outcome: operatorPreflight.OutcomePass}},
		{Result: operatorPreflight.Result{Outcome: operatorPreflight.OutcomeFail}},
		{Result: operatorPreflight.Result{Outcome: operatorPreflight.OutcomeSkipped}},
		{Result: operatorPreflight.Result{Outcome: operatorPreflight.OutcomeSkipped}},
		{Result: operatorPreflight.Result{Outcome: operatorPreflight.OutcomeSkipped}},
		{Result: operatorPreflight.Result{Outcome: operatorPreflight.OutcomeUnknown}},
	}

	const want = "Preflight summary: 2 passed, 1 failed, 3 skipped, 1 unknown"
	if got := formatPreflightSummary(runs); got != want {
		t.Fatalf("formatPreflightSummary() = %q, want %q", got, want)
	}
}
