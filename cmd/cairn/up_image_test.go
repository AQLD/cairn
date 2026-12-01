package main

import "testing"

func TestImageForVersion(t *testing.T) {
	for v, want := range map[string]string{
		"v0.3.1":                               "ghcr.io/aqld/cairnd:0.3.1",
		"v1.12.0":                              "ghcr.io/aqld/cairnd:1.12.0",
		"dev":                                  "ghcr.io/aqld/cairnd:latest",
		"v0.3.2-0.20261201031944-6a404aa2b1c3": "ghcr.io/aqld/cairnd:latest", // go install @main
		"v0.4.0-rc.1":                          "ghcr.io/aqld/cairnd:latest",
	} {
		if got := imageFor(v); got != want {
			t.Errorf("imageFor(%q) = %q, want %q", v, got, want)
		}
	}
}
