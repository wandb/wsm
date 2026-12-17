package preflight

import (
	"reflect"
	"testing"

	apiv1 "github.com/wandb/operator/api/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestWithLegacyPendingValues(t *testing.T) {
	selector := map[string]any{"valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "db", "key": "password"}}}
	cr := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{
			"name": "wandb",
			"annotations": map[string]any{
				apiv1.MySQLPendingAnnotation:      `{"host":"mysql.example.com","port":3306,"database":"wandb","user":"wandb","password":"literal"}`,
				apiv1.RedisPendingAnnotation:      `{"host":"redis.example.com","port":"6379"}`,
				apiv1.ClickHousePendingAnnotation: `{"host":"ch.example.com","port":8123,"replicated":"false"}`,
				apiv1.BucketPendingAnnotation:     `{"provider":"s3","name":"minio.example.com:9000/wandb","region":"us-east-1"}`,
			},
		},
		"spec": map[string]any{
			"mysql": map[string]any{"default": map[string]any{"externalMysql": map[string]any{"password": selector}}},
		},
	}}

	got, err := WithLegacyPendingValues(cr)
	if err != nil {
		t.Fatalf("WithLegacyPendingValues: %v", err)
	}

	wantMysql := map[string]any{
		"host":     map[string]any{"value": "mysql.example.com"},
		"port":     map[string]any{"value": "3306"},
		"database": map[string]any{"value": "wandb"},
		"username": map[string]any{"value": "wandb"},
		"password": selector,
	}
	gotMysql, _, _ := unstructured.NestedMap(got.Object, "spec", "mysql", "default", "externalMysql")
	if !reflect.DeepEqual(gotMysql, wantMysql) {
		t.Errorf("externalMysql = %v, want %v", gotMysql, wantMysql)
	}
	if v, _, _ := unstructured.NestedString(got.Object, "spec", "redis", "default", "externalRedis", "port", "value"); v != "6379" {
		t.Errorf("externalRedis port = %q, want 6379", v)
	}
	if v, _, _ := unstructured.NestedString(got.Object, "spec", "clickhouse", "default", "externalClickhouse", "httpPort", "value"); v != "8123" {
		t.Errorf("externalClickhouse httpPort = %q, want 8123", v)
	}
	if v, _, _ := unstructured.NestedString(got.Object, "spec", "objectStore", "default", "externalObjectStore", "bucket", "value"); v != "wandb" {
		t.Errorf("externalObjectStore bucket = %q, want wandb", v)
	}
	if _, found, _ := unstructured.NestedMap(cr.Object, "spec", "redis"); found {
		t.Error("input CR was modified")
	}
}

func TestWithLegacyPendingValuesRejectsBadAnnotation(t *testing.T) {
	cr := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{apiv1.MySQLPendingAnnotation: "{"}},
	}}
	if _, err := WithLegacyPendingValues(cr); err == nil {
		t.Fatal("expected a decode error")
	}
}

// convert-v2 builds the preflight CR before --strip-roundtrip edits the written CR,
// so the copy must keep the v1 round-trip annotations the migration checks need.
func TestWithLegacyPendingValuesKeepsRoundTripAnnotations(t *testing.T) {
	cr := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{
			apiv1.V1ChartAnnotation:  `{"name":"operator-wandb"}`,
			apiv1.V1ValuesAnnotation: `{}`,
		}},
	}}
	got, err := WithLegacyPendingValues(cr)
	if err != nil {
		t.Fatalf("WithLegacyPendingValues: %v", err)
	}
	cr.SetAnnotations(nil)
	if anns := got.GetAnnotations(); anns[apiv1.V1ChartAnnotation] == "" || anns[apiv1.V1ValuesAnnotation] == "" {
		t.Errorf("round-trip annotations = %v, want both kept", anns)
	}
}
