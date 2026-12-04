package kind

import "testing"

func TestGenerateClusterConfigIngressListenAddress(t *testing.T) {
	cfg := generateClusterConfig(0, 8080, 8443, "", "")
	pms := cfg.Nodes[0].ExtraPortMappings
	if len(pms) != 2 {
		t.Fatalf("want 2 ingress port mappings, got %d", len(pms))
	}
	for _, pm := range pms {
		if pm.ListenAddress != "127.0.0.1" {
			t.Errorf("port %d: ListenAddress = %q, want %q", pm.HostPort, pm.ListenAddress, "127.0.0.1")
		}
	}
}
