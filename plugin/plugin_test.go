package plugin

import (
	"strings"
	"testing"

	"github.com/golangci/plugin-module-register/register"
)

func TestBuildAnalyzers(t *testing.T) {
	t.Parallel()

	p, err := New(map[string]any{"patterns": []string{"./cmd/..."}, "test": true, "treat-functions-as-used": "^TestAcc", "tags": "integration", "generated": false, "empty-files": true, "types": true})
	if err != nil {
		t.Fatal(err)
	}

	analyzers, err := p.BuildAnalyzers()
	if err != nil {
		t.Fatal(err)
	}
	// a second analyzer, named after what the scan found, keeps golangci-lint from reusing reports once that changes
	if len(analyzers) != 2 || analyzers[0].Name != "deadcode" || !strings.HasPrefix(analyzers[1].Name, "deadcode_") {
		t.Fatalf("expected the deadcode analyzer and one named after the scan, got %v", analyzers)
	}
}

func TestListing(t *testing.T) {
	t.Parallel()

	for args, want := range map[string]bool{
		"run":                    false,
		"run ./...":              false,
		"-v run --fix ./...":     false,
		"run ./linters":          false,
		"run linters":            false,
		"":                       false,
		"linters":                true,
		"--color always linters": true,
		"formatters --json":      true,
	} {
		if got := listing(strings.Fields(args)); got != want {
			t.Errorf("listing(%q) = %v, want %v", args, got, want)
		}
	}
}

func TestBuildAnalyzersDefaults(t *testing.T) {
	t.Parallel()

	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.BuildAnalyzers(); err != nil {
		t.Fatal(err)
	}
}

func TestBadSettings(t *testing.T) {
	t.Parallel()

	if _, err := New(map[string]any{"patterns": "not-a-list"}); err == nil {
		t.Fatal("expected an error decoding malformed settings")
	}
}

func TestLoadMode(t *testing.T) {
	t.Parallel()

	p, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	plug, ok := p.(*Plugin)
	if !ok {
		t.Fatalf("New returned %T, want *Plugin", p)
	}
	if mode := plug.GetLoadMode(); mode != register.LoadModeSyntax {
		t.Fatalf("load mode = %q, want %q", mode, register.LoadModeSyntax)
	}
}
