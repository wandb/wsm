package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/wandb/operator/pkg/kubeletverify"
	"github.com/wandb/wsm/pkg/kubectl"
	"github.com/wandb/wsm/pkg/observability/telemetry"
	"github.com/wandb/wsm/pkg/operator"
)

func init() {
	rootCmd.AddCommand(TelemetryCmd())
}

// TelemetryCmd groups the telemetry UI and diagnostic commands.
func TelemetryCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "telemetry",
		Short: "View telemetry UIs and verify direct kubelet scraping",
		Long: `View the telemetry UIs deployed by the v2 operator or verify direct kubelet scraping.

The telemetry stack is deployed when the operator is installed with
--observability-mode=full (Grafana + Victoria stack) or forward (Victoria
stack only). Its services are ClusterIP-only, so UI subcommands port-forward
to a service and open it in a browser; press Ctrl+C to stop.`,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			kubeContext, _ := cmd.Flags().GetString("context")
			kubectl.SetContext(kubeContext)
			return nil
		},
	}

	cmd.PersistentFlags().String("context", "", "name of the kubeconfig context to use")
	cmd.PersistentFlags().String("wandb-namespace", "wandb", "Namespace where the telemetry stack is deployed")
	cmd.PersistentFlags().String("operator-namespace", "wandb-operators", "Namespace of the operator Helm release (used to read the installed telemetry mode)")

	for _, ui := range telemetry.Catalog {
		cmd.AddCommand(telemetryUICmd(ui))
	}

	cmd.AddCommand(telemetryVerifyCmd())
	return cmd
}

func telemetryVerifyCmd() *cobra.Command {
	var requireVolumeStats bool
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Verify direct kubelet scraping, VMagent permissions and metric ingestion",
		Long: `Check direct kubelet scraping on every node in a full or forward install.
Requires telemetry.scrape.kubeletDirect=true. Queries the live Kubernetes
resources and Victoria APIs without opening a local port or browser.
A failed check exits nonzero.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ns, err := cmd.Flags().GetString("wandb-namespace")
			if err != nil {
				return err
			}
			_, client, err := kubectl.GetClientset()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), time.Minute)
			defer cancel()
			if err := kubeletverify.Verify(ctx, client, ns, requireVolumeStats); err != nil {
				return fmt.Errorf("direct kubelet verification in %q failed: %w", ns, err)
			}
			cmd.Println("Direct kubelet verification passed")
			return nil
		},
	}
	cmd.Flags().BoolVar(&requireVolumeStats, "require-volume-stats", false, "Fail when no kubelet_volume_stats_available_bytes series are present")
	return cmd
}

func telemetryUICmd(ui telemetry.UI) *cobra.Command {
	var service string
	var localPort int
	var remotePort int
	var noBrowser bool

	cmd := &cobra.Command{
		Use:   ui.Name,
		Short: fmt.Sprintf("Port-forward to the %s UI", ui.Name),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			namespace, _ := cmd.Flags().GetString("wandb-namespace")
			operatorNamespace, _ := cmd.Flags().GetString("operator-namespace")

			cfg, cs, err := kubectl.GetClientset()
			if err != nil {
				return err
			}

			// Report the installed mode and guard obvious mismatches before forwarding.
			tc, err := operator.GetOperatorTelemetryConfig(ctx, operatorNamespace)
			if err != nil {
				return fmt.Errorf("failed to read telemetry config from operator namespace %q (set --operator-namespace if the operator is installed elsewhere): %w", operatorNamespace, err)
			}
			fmt.Printf("Telemetry mode: %s\n", tc.Mode)
			if tc.Mode == telemetry.ModeOff {
				return fmt.Errorf("telemetry is not enabled on this install (mode=off); redeploy the operator with --observability-mode=full")
			}
			if ui.Name == "grafana" && tc.Mode != telemetry.ModeFull {
				return fmt.Errorf("grafana is only deployed with --observability-mode=full (current mode: %s); try `wsm telemetry victoria`", tc.Mode)
			}

			if !cmd.Flags().Changed("service") {
				resolved, err := telemetry.ResolveService(ctx, cs, namespace, ui)
				if err != nil {
					return err
				}
				service = resolved
			}

			session, err := kubectl.PortForward(ctx, cfg, cs, namespace, service, remotePort, localPort)
			if err != nil {
				return err
			}
			defer func() { _ = session.Close() }()

			url := fmt.Sprintf("http://localhost:%d%s", session.LocalPort, ui.URLPath)
			fmt.Printf("→ Forwarding %s/%s to %s (Ctrl+C to stop)\n", namespace, service, url)
			if !noBrowser {
				_ = openBrowser(url)
			}

			ctxSig, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
			defer stop()
			select {
			case <-ctxSig.Done():
				return nil
			case err := <-session.Done():
				if err != nil {
					return fmt.Errorf("port-forward to %s/%s ended unexpectedly: %w", namespace, service, err)
				}
				return nil
			}
		},
	}

	cmd.Flags().StringVar(&service, "service", ui.Service, "Service name to forward")
	cmd.Flags().IntVar(&localPort, "local-port", ui.Port, "Local port to bind (0 for an OS-assigned port)")
	cmd.Flags().IntVar(&remotePort, "remote-port", ui.Port, "Service port")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "Do not open a browser automatically")

	return cmd
}
