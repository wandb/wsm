package preflight

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	apiv1 "github.com/wandb/operator/api/v1"
	v2 "github.com/wandb/operator/api/v2"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// legacyPendingFields maps each pending annotation's JSON keys to the externalX field
// the reconciler fills from it (internal/controller/reconciler/migrate_legacy.go).
var legacyPendingFields = []struct {
	annotation string
	path       []string
	fields     map[string]string // pending key -> v2 connection field
}{
	{
		annotation: apiv1.MySQLPendingAnnotation,
		path:       []string{"spec", "mysql", v2.DefaultInstanceName, "externalMysql"},
		fields: map[string]string{
			"host": "host", "port": "port", "database": "database",
			"user": "username", "password": "password", "caCert": "sslCa",
		},
	},
	{
		annotation: apiv1.RedisPendingAnnotation,
		path:       []string{"spec", "redis", v2.DefaultInstanceName, "externalRedis"},
		fields: map[string]string{
			"host": "host", "port": "port", "password": "password", "caCert": "sslCa", "tls": "tls",
		},
	},
	{
		annotation: apiv1.ClickHousePendingAnnotation,
		path:       []string{"spec", "clickhouse", v2.DefaultInstanceName, "externalClickhouse"},
		fields: map[string]string{
			"host": "host", "port": "httpPort", "database": "database",
			"user": "username", "password": "password", "replicated": "replicated",
		},
	},
}

// WithLegacyPendingValues returns a copy of a converted v2 CR with the literal v1
// connection values the conversion parked in pending annotations copied into the
// matching empty externalMysql, externalRedis and externalClickhouse fields. The
// reconciler moves them into a Secret only after install, so checks on the raw
// conversion output would otherwise see missing hosts and ports. Fields the
// conversion already set are kept. The bucket-pending annotation is left alone:
// its endpoint derivation lives in the operator's internal packages.
func WithLegacyPendingValues(cr *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	out := cr.DeepCopy()
	annotations := out.GetAnnotations()
	for _, m := range legacyPendingFields {
		raw, ok := annotations[m.annotation]
		if !ok {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		var payload map[string]any
		if err := dec.Decode(&payload); err != nil {
			return nil, fmt.Errorf("decode %s: %w", m.annotation, err)
		}
		conn, _, err := unstructured.NestedMap(out.Object, m.path...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", strings.Join(m.path, "."), err)
		}
		if conn == nil {
			conn = map[string]any{}
		}
		for key, field := range m.fields {
			value := legacyPendingString(payload[key])
			if value == "" {
				continue
			}
			if existing, ok := conn[field].(map[string]any); ok && len(existing) > 0 {
				continue
			}
			conn[field] = map[string]any{"value": value}
		}
		if err := unstructured.SetNestedMap(out.Object, conn, m.path...); err != nil {
			return nil, fmt.Errorf("%s: %w", strings.Join(m.path, "."), err)
		}
	}
	return out, nil
}

// legacyPendingString matches the reconciler's normalizePort: a zero port means unset.
func legacyPendingString(v any) string {
	switch p := v.(type) {
	case nil:
		return ""
	case string:
		return p
	case json.Number:
		if i, err := p.Int64(); err == nil {
			if i == 0 {
				return ""
			}
			return strconv.FormatInt(i, 10)
		}
		return string(p)
	default:
		return fmt.Sprintf("%v", p)
	}
}
