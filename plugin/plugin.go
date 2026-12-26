// Package plugin registers the deadcode analyzer as a golangci-lint module plugin,
// so whole-program dead code detection (and removal, via --fix) runs inside a
// custom golangci-lint binary alongside every other linter.
package plugin

import (
	"os"
	"slices"

	"github.com/golangci/plugin-module-register/register"
	"golang.org/x/tools/go/analysis"

	"github.com/katbyte/deadcode-golangci/deadcode"
)

func init() {
	register.Plugin("deadcode", New)
}

// Settings configures the whole-program scan from .golangci.yml via
// linters.settings.custom.deadcode.settings:
//
//	settings:
//	  patterns: ["./..."]          # package patterns containing the program entry points
//	  test: false                  # include test packages and executables as entry points
//	  treat-functions-as-used: ""  # regex of function names treated as used, i.e. extra entry points (e.g. ^TestAcc); implies loading test packages; other tests are kept when any code they touch is used, and reported when they only cover dead code
//	  tags: ""                     # extra build tags for the whole-program scan
//	  generated: true              # report dead code declared in generated Go files
//	  empty-files: false           # report files containing no declarations, and let --fix delete files left with no code
//	  types: false                 # report package-level named types referenced by no surviving declaration
type Settings struct {
	Patterns             []string `json:"patterns"`
	Test                 bool     `json:"test"`
	TreatFunctionsAsUsed string   `json:"treat-functions-as-used"`
	Tags                 string   `json:"tags"`
	Generated            *bool    `json:"generated"`
	EmptyFiles           bool     `json:"empty-files"`
	Types                bool     `json:"types"`
}

func New(settings any) (register.LinterPlugin, error) {
	s, err := register.DecodeSettings[Settings](settings)
	if err != nil {
		return nil, err
	}

	return &Plugin{settings: s}, nil
}

type Plugin struct {
	settings Settings
}

func (p *Plugin) BuildAnalyzers() ([]*analysis.Analyzer, error) {
	cfg := &deadcode.Config{
		Patterns:             p.settings.Patterns,
		Test:                 p.settings.Test,
		TreatFunctionsAsUsed: p.settings.TreatFunctionsAsUsed,
		Tags:                 p.settings.Tags,
		SkipGenerated:        p.settings.Generated != nil && !*p.settings.Generated,
		EmptyFiles:           p.settings.EmptyFiles,
		Types:                p.settings.Types,
		ReportKept:           true, // golangci-lint hides these itself, and needs to see them to know a nolint comment is doing something
	}

	// golangci-lint builds every plugin to list its linters too, and nothing is linted then, so there is nothing to scan
	if listing(os.Args[1:]) {
		return []*analysis.Analyzer{deadcode.NewAnalyzer(cfg)}, nil
	}

	// golangci-lint reuses a package's reports until that package changes, but a change anywhere can make code dead or bring it back
	return deadcode.NewCacheSafeAnalyzers(cfg), nil
}

// listing reports whether golangci-lint was asked only to list its linters or formatters, going by its command line.
func listing(args []string) bool {
	return !slices.Contains(args, "run") && (slices.Contains(args, "linters") || slices.Contains(args, "formatters"))
}

func (*Plugin) GetLoadMode() string {
	// the per-package passes only match declaration positions against the scan's
	// results; the whole-program scan does its own (type-checked) load
	return register.LoadModeSyntax
}
