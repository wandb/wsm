package preflight

import (
	"fmt"

	operatorPreflight "github.com/wandb/operator/pkg/preflight"
	wsmoperator "github.com/wandb/wsm/pkg/operator"
)

// InspectOperatorHelmApplyMode reads the installed operator release with the
// same Helm driver and kube context used by wsm deploy-v2.
func InspectOperatorHelmApplyMode(namespace string) *operatorPreflight.HelmApplyModeContext {
	found, method, err := wsmoperator.OperatorReleaseApplyMethod(namespace)
	return newHelmApplyModeContext(namespace, found, method, err)
}

func newHelmApplyModeContext(
	namespace string,
	found bool,
	method string,
	err error,
) *operatorPreflight.HelmApplyModeContext {
	config := &operatorPreflight.HelmApplyModeContext{
		ReleaseName:        wsmoperator.OperatorReleaseName,
		ReleaseNamespace:   namespace,
		ReleaseFound:       found,
		ReleaseApplyMethod: method,
		UpgradeApplyMode:   wsmoperator.OperatorUpgradeApplyMode,
		ForceConflicts:     wsmoperator.OperatorUpgradeForceConflicts,
	}
	if err != nil {
		config.ReleaseLookupFailure = fmt.Sprintf("%v", err)
	}
	return config
}
