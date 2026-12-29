package operator

import (
	"reflect"
	"testing"

	"github.com/wandb/wsm/pkg/observability/telemetry"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
)

func TestResolveKubeletDirect(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name                string
		supported, verified bool
		setting, want       *bool
		reject              bool
	}{
		{"new Kind", true, true, nil, &yes, false},
		{"existing cluster", true, false, nil, nil, false},
		{"legacy chart", false, true, nil, nil, false},
		{"unsupported direct", false, false, &yes, nil, true},
		{"explicit proxy", true, true, &no, &no, false},
		{"explicit direct", true, false, &yes, &yes, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := &chartv2.Chart{}
			if tc.supported {
				ch.Values = map[string]any{"telemetry": map[string]any{"scrape": map[string]any{"kubeletDirect": false}}}
			}
			cfg := telemetry.Config{Mode: telemetry.ModeFull, KubeletDirect: tc.setting}
			err := resolveKubeletDirect(&cfg, ch, func() (bool, error) {
				if tc.setting != nil {
					t.Fatal("explicit setting should skip discovery")
				}
				return tc.verified, nil
			})
			if (err != nil) != tc.reject {
				t.Fatalf("unexpected result: %v", err)
			}
			if err == nil && !reflect.DeepEqual(cfg.KubeletDirect, tc.want) {
				t.Errorf("unexpected direct setting: %v", cfg.KubeletDirect)
			}
		})
	}
}
