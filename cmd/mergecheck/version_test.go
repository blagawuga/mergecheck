package main

import "testing"

// TestPickVersion covers every build path we ship, because a wrong version string
// is a false claim in a public release. This bug shipped in agentscan: `go install`
// applies no ldflags, so the hardcoded default was printed instead of the tag.
func TestPickVersion(t *testing.T) {
	cases := []struct {
		name          string
		ldflags       string
		moduleVersion string
		want          string
	}{
		{
			name:          "goreleaser stamps ldflags, build info is devel",
			ldflags:       "0.1.0",
			moduleVersion: "(devel)",
			want:          "0.1.0",
		},
		{
			name:          "go install pkg@v0.1.0 applies no ldflags",
			ldflags:       "0.1.0", // hardcoded default
			moduleVersion: "v0.1.0",
			want:          "0.1.0",
		},
		{
			name:          "go install of a later tag beats the stale default",
			ldflags:       "0.1.0",
			moduleVersion: "v0.2.1",
			want:          "0.2.1",
		},
		{
			name:          "local go build is dirty, must fall back",
			ldflags:       "0.1.0",
			moduleVersion: "0.1.0+dirty",
			want:          "0.1.0",
		},
		{
			name:          "local go build with commits past the tag",
			ldflags:       "0.1.0",
			moduleVersion: "0.1.0-4-gabc123",
			want:          "0.1.0",
		},
		{
			name:          "no build info at all",
			ldflags:       "0.1.0",
			moduleVersion: "",
			want:          "0.1.0",
		},
		{
			name:          "module version without the v prefix",
			ldflags:       "0.1.0",
			moduleVersion: "0.3.0",
			want:          "0.3.0",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := pickVersion(c.ldflags, c.moduleVersion); got != c.want {
				t.Errorf("pickVersion(%q, %q) = %q, want %q",
					c.ldflags, c.moduleVersion, got, c.want)
			}
		})
	}
}
