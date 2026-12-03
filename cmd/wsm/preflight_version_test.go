package main

import "testing"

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
