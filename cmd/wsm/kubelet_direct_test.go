package main

import (
	"testing"

	"github.com/wandb/wsm/pkg/observability/telemetry"
)

func TestKubeletDirectFlagRoundTrip(t *testing.T) {
	for _, value := range []string{"", "true", "false"} {
		cmd := operatorDeployCmd()
		if value != "" {
			if err := cmd.Flags().Set("observability-kubelet-direct", value); err != nil {
				t.Fatal(err)
			}
		}
		cfg := telemetryConfigFrom(cmd)
		cfg.ScrapeKubeStateMetrics = true
		parsed := telemetry.ParseValues(telemetry.BuildValues(cfg))
		if !parsed.ScrapeKubeStateMetrics {
			t.Error("lost kube-state-metrics setting")
		}
		if value == "" {
			if parsed.KubeletDirect != nil {
				t.Error("omitted flag set a default")
			}
		} else if parsed.KubeletDirect == nil || *parsed.KubeletDirect != (value == "true") {
			t.Errorf("lost explicit %s setting", value)
		}
	}
}
