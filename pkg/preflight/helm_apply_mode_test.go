package preflight

import (
	"errors"
	"testing"

	operatorPreflight "github.com/wandb/operator/pkg/preflight"
	wsmoperator "github.com/wandb/wsm/pkg/operator"
)

func TestNewHelmApplyModeContext(t *testing.T) {
	config := newHelmApplyModeContext("operators", true, operatorPreflight.HelmApplyModeServerSide, nil)
	if config.ReleaseName != wsmoperator.OperatorReleaseName || config.ReleaseNamespace != "operators" {
		t.Errorf("release = %s/%s", config.ReleaseNamespace, config.ReleaseName)
	}
	if !config.ReleaseFound || config.ReleaseApplyMethod != operatorPreflight.HelmApplyModeServerSide {
		t.Errorf("installed release = found %v, method %q", config.ReleaseFound, config.ReleaseApplyMethod)
	}
	if config.UpgradeApplyMode != wsmoperator.OperatorUpgradeApplyMode ||
		config.ForceConflicts != wsmoperator.OperatorUpgradeForceConflicts {
		t.Errorf("upgrade settings = mode %q, force conflicts %v", config.UpgradeApplyMode, config.ForceConflicts)
	}
	if config.ReleaseLookupFailure != "" {
		t.Errorf("lookup failure = %q, want empty", config.ReleaseLookupFailure)
	}

	failed := newHelmApplyModeContext("operators", false, "", errors.New("forbidden"))
	if failed.ReleaseLookupFailure != "forbidden" {
		t.Errorf("lookup failure = %q, want forbidden", failed.ReleaseLookupFailure)
	}
}
