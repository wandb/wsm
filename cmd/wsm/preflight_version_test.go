package main

import (
	"errors"
	"slices"
	"testing"

	"github.com/spf13/cobra"
	operatorPreflight "github.com/wandb/operator/pkg/preflight"
)

func TestPreflightWSMVersion(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "tagged release", raw: "v2.21.3", want: "v2.21.3"},
		{name: "release without prefix", raw: "2.21.3", want: "2.21.3"},
		{name: "prerelease", raw: "v2.22.0-beta.1", want: "v2.22.0-beta.1"},
		{name: "git describe", raw: "v2.21.3-4-gabc1234", want: "dev"},
		{name: "dirty release", raw: "v2.21.3-dirty", want: "dev"},
		{name: "development build", raw: "dev", want: "dev"},
		{name: "invalid", raw: "not-semver", want: "dev"},
		{name: "empty", raw: "", want: "dev"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := preflightWSMVersion(tt.raw); got != tt.want {
				t.Fatalf("preflightWSMVersion(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}

func TestPreflightReleaseVersionResolution(t *testing.T) {
	tests := []struct {
		name         string
		args         []string
		wantOperator string
		wantChart    string
	}{
		{
			name:         "defaults",
			wantOperator: defaultOperatorChartVersion,
			wantChart:    defaultOperatorChartVersion,
		},
		{
			name:         "operator override selects matching chart",
			args:         []string{"--operator-version", "2.0.0-beta.9"},
			wantOperator: "2.0.0-beta.9",
			wantChart:    "2.0.0-beta.9",
		},
		{
			name:         "chart override selects matching operator",
			args:         []string{"--operator-chart-version", "2.0.0-beta.11"},
			wantOperator: "2.0.0-beta.11",
			wantChart:    "2.0.0-beta.11",
		},
		{
			name: "explicit mismatch is preserved for validation",
			args: []string{
				"--operator-version", "2.0.0-beta.9",
				"--operator-chart-version", "2.0.0-beta.11",
			},
			wantOperator: "2.0.0-beta.9",
			wantChart:    "2.0.0-beta.11",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var flags preflightReleaseFlags
			cmd := &cobra.Command{Use: "test"}
			flags.addFlags(cmd)
			if err := cmd.ParseFlags(tt.args); err != nil {
				t.Fatalf("ParseFlags: %v", err)
			}
			opts := flags.execOptions(cmd)
			if opts.OperatorVersion != tt.wantOperator || opts.OperatorChartVersion != tt.wantChart {
				t.Errorf("versions = operator %q, chart %q; want operator %q, chart %q",
					opts.OperatorVersion, opts.OperatorChartVersion, tt.wantOperator, tt.wantChart)
			}
		})
	}
}

func TestPreflightEntryPointsExposeReleaseFlags(t *testing.T) {
	commands := map[string]*cobra.Command{
		"preflight":  PreflightCmd(),
		"convert-v2": ConvertV2Cmd(),
	}
	for commandName, command := range commands {
		for _, flagName := range []string{
			"operator-version",
			"operator-chart-version",
			"operator-chart-repository",
			"operator-chart-plain-http",
			"operator-namespace",
			"isolation-namespaces",
			"acknowledge-legacy-takeover",
			"verbose",
		} {
			if command.Flags().Lookup(flagName) == nil {
				t.Errorf("%s command does not define --%s", commandName, flagName)
			}
		}
	}
}

func TestPreflightIsolationNamespaces(t *testing.T) {
	var flags preflightReleaseFlags
	cmd := &cobra.Command{Use: "test"}
	flags.addFlags(cmd)
	if err := cmd.ParseFlags([]string{"--isolation-namespaces", "wandb,databases,storage"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}

	if got, want := flags.execOptions(cmd).IsolationNamespaces, []string{"wandb", "databases", "storage"}; !slices.Equal(got, want) {
		t.Errorf("IsolationNamespaces = %v, want %v", got, want)
	}
}

func TestPreflightOperatorChartPlainHTTP(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "defaults to HTTPS"},
		{name: "flag enables plain HTTP", args: []string{"--operator-chart-plain-http"}, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var flags preflightReleaseFlags
			cmd := &cobra.Command{Use: "test"}
			flags.addFlags(cmd)
			if err := cmd.ParseFlags(tt.args); err != nil {
				t.Fatalf("ParseFlags: %v", err)
			}
			if got := flags.execOptions(cmd).OperatorChartPlainHTTP; got != tt.want {
				t.Errorf("OperatorChartPlainHTTP = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPreflightAcknowledgeLegacyTakeover(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want bool
	}{
		{name: "not acknowledged by default"},
		{name: "flag acknowledges takeover", args: []string{"--acknowledge-legacy-takeover"}, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var flags preflightReleaseFlags
			cmd := &cobra.Command{Use: "test"}
			flags.addFlags(cmd)
			if err := cmd.ParseFlags(tt.args); err != nil {
				t.Fatalf("ParseFlags: %v", err)
			}
			if got := flags.execOptions(cmd).LegacyCRTakeoverAcknowledged; got != tt.want {
				t.Errorf("LegacyCRTakeoverAcknowledged = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPreflightHelmApplyMode(t *testing.T) {
	tests := []struct {
		name        string
		found       bool
		applyMethod string
		err         error
		want        operatorPreflight.HelmApplyModeContext
	}{
		{
			name: "fresh install",
			want: operatorPreflight.HelmApplyModeContext{ReleaseName: "wandb-operator", ReleaseNamespace: "ops", UpgradeApplyMode: "auto", ForceConflicts: true},
		},
		{
			name: "installed release", found: true, applyMethod: "ssa",
			want: operatorPreflight.HelmApplyModeContext{ReleaseName: "wandb-operator", ReleaseNamespace: "ops", ReleaseFound: true, ReleaseApplyMethod: "ssa", UpgradeApplyMode: "auto", ForceConflicts: true},
		},
		{
			name: "lookup failure", err: errors.New("forbidden"),
			want: operatorPreflight.HelmApplyModeContext{ReleaseName: "wandb-operator", ReleaseNamespace: "ops", UpgradeApplyMode: "auto", ForceConflicts: true, ReleaseLookupFailure: "forbidden"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotNamespace string
			original := operatorReleaseApplyMethod
			operatorReleaseApplyMethod = func(namespace string) (bool, string, error) {
				gotNamespace = namespace
				return tt.found, tt.applyMethod, tt.err
			}
			t.Cleanup(func() { operatorReleaseApplyMethod = original })

			var flags preflightReleaseFlags
			cmd := &cobra.Command{Use: "test"}
			flags.addFlags(cmd)
			if err := cmd.ParseFlags([]string{"--operator-namespace", "ops"}); err != nil {
				t.Fatalf("ParseFlags: %v", err)
			}
			got := flags.helmApplyMode()
			if gotNamespace != "ops" || *got != tt.want {
				t.Errorf("helmApplyMode() = %+v (namespace %q), want %+v", *got, gotNamespace, tt.want)
			}
		})
	}
}
