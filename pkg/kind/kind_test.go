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

func TestServingCertificateBootstrap(t *testing.T) {
	cfg := generateClusterConfig(2, 8080, 8443, "", "")
	if len(cfg.KubeadmConfigPatches) != 1 || cfg.KubeadmConfigPatches[0] != "kind: KubeletConfiguration\nserverTLSBootstrap: true" {
		t.Fatalf("expected a cluster-wide serving TLS patch, got %v", cfg.KubeadmConfigPatches)
	}
}
