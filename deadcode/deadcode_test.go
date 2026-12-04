package deadcode_test

import (
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/packages"

	"github.com/katbyte/deadcode-golangci/deadcode"
)

// collect runs the analyzer over every package of the testdata fixture module,
// driving the per-package passes by hand (the analyzer only needs Files, Fset and
// Report), and returns the reported diagnostics keyed by dead function name, dead
// type name (prefixed "type ") or, for empty-file reports, file name.
func collect(t *testing.T, cfg *deadcode.Config, loadTests bool) (map[string]analysis.Diagnostic, *token.FileSet) {
	t.Helper()

	dir, err := filepath.Abs(filepath.Join("testdata", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Dir = dir
	a := deadcode.NewAnalyzer(cfg)

	pkgs, err := packages.Load(&packages.Config{
		Mode:  packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax,
		Dir:   dir,
		Tests: loadTests,
	}, "./...")
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]analysis.Diagnostic{}
	var fset *token.FileSet
	for _, p := range pkgs {
		fset = p.Fset // one Fset is shared by all packages of a Load call
		pass := &analysis.Pass{
			Analyzer: a,
			Fset:     p.Fset,
			Files:    p.Syntax,
			Report: func(d analysis.Diagnostic) {
				name, ok := strings.CutPrefix(d.Message, "unreachable func: ")
				if !ok {
					if typeName, isType := strings.CutPrefix(d.Message, "unused type: "); isType {
						name = "type " + typeName
					} else {
						// file-level reports (husks) key by file name
						name = filepath.Base(p.Fset.Position(d.Pos).Filename)
					}
				}
				got[name] = d
			},
		}
		if _, err := a.Run(pass); err != nil {
			t.Fatal(err)
		}
	}
	return got, fset
}

func TestDeadcode(t *testing.T) {
	t.Parallel()

	got, fset := collect(t, &deadcode.Config{EmptyFiles: true}, false)

	// husk.go and generated_husk.go have no declarations, reported via empty-files:
	// true; directives.go holds a generate directive, so it is not reported. cat.purr
	// and gadget.deadHelper are reported despite their types' interface-satisfaction
	// assertions: only the methods an assertion's interface requires are rooted
	want := []string{"Unused", "acceptanceHelper", "cat.purr", "deadChainA", "deadChainB", "gadget.deadHelper", "generated_husk.go", "husk.go", "initOnlyHelper", "unitOnlyHelper", "unusedTopLevel", "widget.deadMethod"}
	names := slices.Sorted(maps.Keys(got))
	if !slices.Equal(names, want) {
		t.Fatalf("dead functions = %v, want %v", names, want)
	}

	// every unreachable-func report carries exactly one fix with one edit deleting the
	// declaration; the husk-file report is unfixable by design and carries none
	for name, d := range got {
		if !strings.HasPrefix(d.Message, "unreachable func: ") {
			if len(d.SuggestedFixes) != 0 {
				t.Fatalf("%s: expected no fix on a non-function report, got %+v", name, d.SuggestedFixes)
			}
			continue
		}
		if len(d.SuggestedFixes) != 1 || len(d.SuggestedFixes[0].TextEdits) != 1 {
			t.Fatalf("%s: expected exactly one fix with one edit, got %+v", name, d.SuggestedFixes)
		}
	}

	// the fix for a documented function must delete the doc comment too
	edit := got["deadChainA"].SuggestedFixes[0].TextEdits[0]
	start, end := fset.Position(edit.Pos), fset.Position(edit.End)
	src, err := os.ReadFile(start.Filename)
	if err != nil {
		t.Fatal(err)
	}
	deleted := string(src[start.Offset:end.Offset])
	if !strings.HasPrefix(deleted, "// deadChainA and deadChainB") {
		t.Fatalf("fix should start at the doc comment, deletes:\n%s", deleted)
	}
	if !strings.HasSuffix(deleted, "func deadChainA() { deadChainB() }") {
		t.Fatalf("fix should delete the whole declaration, deletes:\n%s", deleted)
	}
}

func TestDeadcodeGenerated(t *testing.T) {
	t.Parallel()

	got, _ := collect(t, &deadcode.Config{Generated: true, Types: true}, false)

	if _, ok := got["genDead"]; !ok {
		t.Fatalf("generated: true should report dead functions in generated files, got %v", slices.Sorted(maps.Keys(got)))
	}
	if _, ok := got["type genDeadType"]; !ok {
		t.Fatalf("generated: true should report dead types in generated files, got %v", slices.Sorted(maps.Keys(got)))
	}
}

func TestDeadcodeTypes(t *testing.T) {
	t.Parallel()

	got, fset := collect(t, &deadcode.Config{Types: true}, false)

	// Types never mentioned by a surviving declaration are dead: deadOnlyType is used only
	// by the dead unusedTopLevel, widget only by its dead method, unusedInner only by the
	// dead unusedStruct (cascade), unitOnlyType only by a unit test that is not loaded,
	// and marker is an interface nothing refers to (its marker method is exempt, the
	// interface is not). Live: speaker/thing (main), cat/meower and gadget (assertions),
	// container and embedded (embedded field), list (instantiated), groupLive, lib.Result
	// (Used's signature); genDeadType is hidden without generated: true.
	wantTypes := []string{"type Exported", "type deadAlias", "type deadOnlyType", "type groupDeadA", "type groupDeadB", "type groupDeadC", "type marker", "type unitOnlyType", "type unusedGeneric", "type unusedInner", "type unusedStruct", "type widget"}
	var types []string
	for name := range got {
		if strings.HasPrefix(name, "type ") {
			types = append(types, name)
		}
	}
	slices.Sort(types)
	if !slices.Equal(types, wantTypes) {
		t.Fatalf("dead types = %v, want %v", types, wantTypes)
	}
	// the function reports are unchanged by the option
	if _, ok := got["unusedTopLevel"]; !ok {
		t.Fatalf("types: true must not suppress function reports, got %v", slices.Sorted(maps.Keys(got)))
	}

	deleted := func(name string) string {
		t.Helper()
		fixes := got[name].SuggestedFixes
		if len(fixes) != 1 || len(fixes[0].TextEdits) != 1 {
			t.Fatalf("%s: expected exactly one fix with one edit, got %+v", name, fixes)
		}
		edit := fixes[0].TextEdits[0]
		start, end := fset.Position(edit.Pos), fset.Position(edit.End)
		src, err := os.ReadFile(start.Filename)
		if err != nil {
			t.Fatal(err)
		}
		return string(src[start.Offset:end.Offset])
	}

	// a lone declaration is deleted whole, doc comment included
	if text := deleted("type deadOnlyType"); !strings.HasPrefix(text, "// deadOnlyType is referenced only") || !strings.HasSuffix(text, "type deadOnlyType struct{}") {
		t.Fatalf("lone type fix should delete the documented declaration, deletes:\n%s", text)
	}
	// an all-dead group is deleted whole by the first type's fix; the rest carry none
	if text := deleted("type groupDeadA"); !strings.HasPrefix(text, "// groupDeadA and groupDeadB") || !strings.HasSuffix(text, ")") {
		t.Fatalf("all-dead group fix should delete the whole group, deletes:\n%s", text)
	}
	if fixes := got["type groupDeadB"].SuggestedFixes; len(fixes) != 0 {
		t.Fatalf("second type of an all-dead group should carry no fix (deleted with the group), got %+v", fixes)
	}
	// a dead type in a partly live group loses only its own spec, doc and line comment included
	if text := deleted("type groupDeadC"); text != "// groupDeadC has a doc comment the fix must delete too.\n\tgroupDeadC struct{} // and a line comment" {
		t.Fatalf("mixed group fix should delete just the spec with its comments, deletes:\n%q", text)
	}
}

func TestDeadcodeTypesOff(t *testing.T) {
	t.Parallel()

	got, _ := collect(t, &deadcode.Config{}, false)

	for name := range got {
		if strings.HasPrefix(name, "type ") {
			t.Fatalf("types are only reported with types: true, got %v", slices.Sorted(maps.Keys(got)))
		}
	}
}

func TestTreatFunctionsAsUsed(t *testing.T) {
	t.Parallel()

	got, _ := collect(t, &deadcode.Config{TreatFunctionsAsUsed: "^TestAcc", Types: true}, true)

	// types: unitOnlyType is live because the unit test mentioning it is exempt from
	// reporting and so stays; testFileType is declared in a _test.go file and exempt
	for _, name := range []string{"type unitOnlyType", "type testFileType"} {
		if _, ok := got[name]; ok {
			t.Fatalf("%s should not be reported under treat-functions-as-used, got %v", name, slices.Sorted(maps.Keys(got)))
		}
	}
	if _, ok := got["type deadOnlyType"]; !ok {
		t.Fatalf("dead types should still be reported under treat-functions-as-used, got %v", slices.Sorted(maps.Keys(got)))
	}
	maps.DeleteFunc(got, func(name string, _ analysis.Diagnostic) bool { return strings.HasPrefix(name, "type ") })

	// acceptanceHelper is live via the TestAccFixture_basic root, and initOnlyHelper via
	// the rooted package's initialiser; unitOnlyHelper stays dead because unit tests are
	// not entry points; TestUnitHelper and deadTestHelper live in a _test.go file and are
	// exempt from reporting. husk.go and generated_husk.go are absent: empty files are
	// only reported with empty-files: true
	want := []string{"Unused", "cat.purr", "deadChainA", "deadChainB", "gadget.deadHelper", "unitOnlyHelper", "unusedTopLevel", "widget.deadMethod"}
	names := slices.Sorted(maps.Keys(got))
	if !slices.Equal(names, want) {
		t.Fatalf("dead functions = %v, want %v", names, want)
	}
}

func TestTreatFunctionsAsUsedAndTest(t *testing.T) {
	t.Parallel()

	// test: true alongside treat-functions-as-used keeps the whole test harness as entry
	// points, so even unit-test-only code is live
	got, _ := collect(t, &deadcode.Config{TreatFunctionsAsUsed: "^TestAcc", Test: true}, true)

	if _, ok := got["unitOnlyHelper"]; ok {
		t.Fatalf("test: true should keep unit-test-only code live, got %v", slices.Sorted(maps.Keys(got)))
	}
}

func TestBadTreatFunctionsAsUsedRegex(t *testing.T) {
	t.Parallel()

	dir, err := filepath.Abs(filepath.Join("testdata", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	a := deadcode.NewAnalyzer(&deadcode.Config{Dir: dir, TreatFunctionsAsUsed: "("})

	pass := &analysis.Pass{Analyzer: a, Fset: token.NewFileSet(), Report: func(analysis.Diagnostic) {}}
	if _, err := a.Run(pass); err == nil || !strings.Contains(err.Error(), "invalid treat-functions-as-used regex") {
		t.Fatalf("expected an invalid-regex error, got %v", err)
	}
}

func TestNoMainPackages(t *testing.T) {
	t.Parallel()

	dir, err := filepath.Abs(filepath.Join("testdata", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	a := deadcode.NewAnalyzer(&deadcode.Config{Dir: dir, Patterns: []string{"./lib/..."}})

	pass := &analysis.Pass{Analyzer: a, Fset: token.NewFileSet(), Report: func(analysis.Diagnostic) {}}
	if _, err := a.Run(pass); err == nil || !strings.Contains(err.Error(), "no main packages") {
		t.Fatalf("expected a no-main-packages error, got %v", err)
	}
	// the scan failure is returned once, not repeated for every package pass
	if _, err := a.Run(pass); err != nil {
		t.Fatalf("expected subsequent passes to stay quiet after the error was reported, got %v", err)
	}
}
