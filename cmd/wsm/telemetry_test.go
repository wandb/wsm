package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wandb/wsm/pkg/kubectl"
	"github.com/wandb/wsm/pkg/observability/telemetry"
)

func TestTelemetryTraces(t *testing.T) {
	ui, ok := telemetry.Lookup("traces")
	if !ok || ui.Service != "vtsingle-victoria-traces" || ui.Port != 10428 || ui.URLPath != "/select/vmui/" {
		t.Fatalf("unexpected VictoriaTraces endpoint: %+v", ui)
	}
	cmd, _, err := TelemetryCmd().Find([]string{"traces"})
	if err != nil || cmd.Name() != "traces" {
		t.Fatalf("missing traces command: %v", err)
	}
	if err := cmd.ParseFlags([]string{"--no-browser", "--local-port", "0"}); err != nil {
		t.Fatal(err)
	}
}

func TestTelemetryVerifyUsesSelectedNamespace(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api":
			_, _ = fmt.Fprint(w, `{"kind":"APIVersions","versions":[]}`)
		case "/apis":
			_, _ = fmt.Fprint(w, `{"kind":"APIGroupList","groups":[]}`)
		case "/api/v1/nodes":
			_, _ = fmt.Fprint(w, `{"kind":"NodeList","apiVersion":"v1","items":[{"metadata":{"name":"worker"}}]}`)
		case "/api/v1/namespaces/monitoring/pods":
			_, _ = fmt.Fprint(w, `{"kind":"PodList","apiVersion":"v1","items":[]}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	old := kubectl.GetContext()
	t.Cleanup(func() { kubectl.SetContext(old) })
	path := filepath.Join(t.TempDir(), "config")
	config := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: %s
contexts:
- name: selected
  context:
    cluster: test
`, server.URL)
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", path)
	cmd := TelemetryCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"verify", "--context", "selected", "--wandb-namespace", "monitoring", "--require-volume-stats"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "expected one VMagent pod, found 0") {
		t.Fatalf("expected missing VMagent error, got %v", err)
	}
}
