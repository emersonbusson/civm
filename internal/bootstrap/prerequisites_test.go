package bootstrap

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestPostgresClientRequiredByBootstrap(t *testing.T) {
	installed := false
	opts := Options{RunFn: func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name + " " + args[0] {
		case "dpkg-query -W":
			var rows strings.Builder
			for _, pkg := range args[3:] {
				if pkg != "postgresql-client" || installed {
					rows.WriteString(pkg + " install ok installed\n")
				}
			}
			return []byte(rows.String()), nil
		case "apt-get update":
		case "apt-get install":
			if installed || !slices.Contains(args, "postgresql-client") {
				t.Fatalf("unexpected apt install: %v", args)
			}
			installed = true
		default:
			t.Fatalf("unexpected command: %s", name)
		}
		return nil, nil
	}}
	for _, step := range buildSteps(opts) {
		if step.Name != "apt_base_packages" {
			continue
		}
		if ok, err := step.Check(t.Context()); err != nil || ok {
			t.Fatalf("missing client: %v, %v", ok, err)
		}
		if err := step.Apply(t.Context()); err != nil {
			t.Fatal(err)
		}
		if ok, err := step.Check(t.Context()); err != nil || !ok {
			t.Fatalf("after install: %v, %v", ok, err)
		}
		return
	}
	t.Fatal("missing package step")
}

func TestUbuntuPreflightMatchesDockerSuite(t *testing.T) {
	for _, tc := range []struct{ release, suite string }{
		{"ID=ubuntu\nVERSION_ID=\"24.04\"", "noble"},
		{"ID=ubuntu\nVERSION_ID=26.04\nUBUNTU_CODENAME=resolute", "resolute"},
		{"ID=ubuntu\nVERSION_ID=26.04\nVERSION_CODENAME=noble", ""},
		{"ID=ubuntu\nVERSION_ID=24.04\nUBUNTU_CODENAME=resolute", ""},
		{"ID=debian\nVERSION_ID=24.04", ""},
		{"ID=ubuntu\nVERSION_ID=25.10", ""},
	} {
		opts := Options{OSReader: func() (string, error) { return tc.release, nil }}
		suite, err := ubuntuCodename(opts)
		if suite != tc.suite || (err == nil) != (tc.suite != "") {
			t.Fatalf("suite for %q: %q, %v", tc.release, suite, err)
		}
		step := buildSteps(opts)[0]
		ok, err := step.Check(t.Context())
		if step.Name != "verify_os" || !step.HardFail || ok != (tc.suite != "") || ok != (err == nil) {
			t.Fatalf("preflight for %q: %v, %v", tc.release, ok, err)
		}
	}
}
