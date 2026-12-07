package operator

import (
	"errors"
	"fmt"

	"github.com/wandb/wsm/pkg/kubectl"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/release"
	"helm.sh/helm/v4/pkg/storage/driver"
)

const (
	OperatorReleaseName           = "wandb-operator"
	OperatorUpgradeApplyMode      = "auto"
	OperatorUpgradeForceConflicts = true
)

// OperatorReleaseApplyMethod returns the apply method persisted in the latest
// operator Helm release. An empty method is meaningful: Helm 3 releases did not
// persist it, and Helm 4 treats that as client-side apply.
func OperatorReleaseApplyMethod(namespace string) (found bool, applyMethod string, err error) {
	settings := cli.New()
	settings.SetNamespace(namespace)
	settings.KubeContext = kubectl.GetContext()

	actionConfig, err := initActionConfig(settings)
	if err != nil {
		return false, "", fmt.Errorf("initialize Helm action configuration: %w", err)
	}
	rel, err := action.NewGet(actionConfig).Run(OperatorReleaseName)
	if err != nil {
		if errors.Is(err, driver.ErrReleaseNotFound) {
			return false, "", nil
		}
		return false, "", err
	}
	accessor, err := release.NewAccessor(rel)
	if err != nil {
		return false, "", fmt.Errorf("inspect Helm release: %w", err)
	}
	return true, accessor.ApplyMethod(), nil
}
