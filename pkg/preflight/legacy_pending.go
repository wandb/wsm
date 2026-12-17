package preflight

import (
	"github.com/wandb/operator/pkg/legacypending"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// WithLegacyPendingValues returns a copy of a converted v2 CR with the literal v1
// connection values the conversion parked in legacy.operator.wandb.com/*-pending
// annotations filled into the matching empty externalMysql, externalRedis,
// externalClickhouse and externalObjectStore fields. The reconciler moves them into
// a Secret only after install, so checks on the raw conversion output would
// otherwise see missing hosts, ports and buckets. Fields the conversion already set
// are kept. The decoding is the operator's, shared with its reconciler.
func WithLegacyPendingValues(cr *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	out := cr.DeepCopy()
	if err := legacypending.FillLiterals(out.Object); err != nil {
		return nil, err
	}
	return out, nil
}
