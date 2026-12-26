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

// accTests is the treat-functions-as-used regex the tests use: acceptance tests are entry points, other tests are weighed.
const accTests = "^TestAcc"

// collect runs the analyzer over every package of the testdata fixture module,
// driving the per-package passes by hand (the analyzer only needs Files, Fset and
// Report), and returns the reported diagnostics keyed by dead function name, dead
// type name (prefixed "type "), the type of a dead interface check (prefixed "check "),
// the name of a test that only covers dead code (prefixed "test ") or, for empty-file
// reports, file name.
func collect(t *testing.T, cfg *deadcode.Config, loadTests bool) (map[string]analysis.Diagnostic, *token.FileSet) {
	t.Helper()

	dir, err := filepath.Abs(filepath.Join("testdata", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	return collectIn(t, dir, cfg, loadTests)
}

// collectIn is collect over the copy of the fixture in dir.
func collectIn(t *testing.T, dir string, cfg *deadcode.Config, loadTests bool) (map[string]analysis.Diagnostic, *token.FileSet) {
	t.Helper()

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
					} else if typeName, isCheck := strings.CutPrefix(d.Message, "unused interface check: "); isCheck {
						name = "check " + typeName
					} else if testName, isTest := strings.CutPrefix(d.Message, "test only covers dead code: "); isTest {
						name = "test " + testName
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
	// and gadget.deadHelper are reported despite their types' interface checks: only the
	// methods a check's interface asks for are kept. cat.meow and kitten.meow are kept for
	// the checks on their used types. stray and strayPtr are used only by their own checks,
	// so the checks and the methods they ask for are reported
	want := []string{"Unused", "acceptanceHelper", "cat.purr", "check stray", "check strayPtr", "deadChainA", "deadChainB", "gadget.deadHelper", "genDead", "generated_husk.go", "husk.go", "initOnlyHelper", "scaffold", "staleHelper", "stray.meow", "strayPtr.meow", "unitOnlyHelper", "unusedTopLevel", "widget.deadMethod"}
	names := slices.Sorted(maps.Keys(got))
	if !slices.Equal(names, want) {
		t.Fatalf("dead functions = %v, want %v", names, want)
	}

	// every unreachable-func and interface-check report carries exactly one fix with one
	// edit deleting the declaration; the husk-file report is unfixable by design and carries none
	for name, d := range got {
		if !strings.HasPrefix(d.Message, "unreachable func: ") && !strings.HasPrefix(d.Message, "unused interface check: ") {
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

	deletedBy := func(name string) string {
		t.Helper()
		edit := got[name].SuggestedFixes[0].TextEdits[0]
		return string(src[fset.Position(edit.Pos).Offset:fset.Position(edit.End).Offset])
	}

	// a check on its own is deleted whole, doc comment included
	if text := deletedBy("check stray"); text != "// this check is dead along with stray, and its fix deletes this comment too.\nvar _ meower = stray{}" {
		t.Fatalf("lone check fix should delete the documented declaration, deletes:\n%q", text)
	}
	// a check sharing a group with a live var loses only its own line
	if text := deletedBy("check strayPtr"); text != "_       meower = (*strayPtr)(nil)" {
		t.Fatalf("grouped check fix should delete just its own line, deletes:\n%q", text)
	}
}

func TestDeadcodeSkipGenerated(t *testing.T) {
	t.Parallel()

	got, _ := collect(t, &deadcode.Config{SkipGenerated: true, Types: true}, false)

	if _, ok := got["genDead"]; ok {
		t.Fatalf("generated: false should hide dead functions in generated files, got %v", slices.Sorted(maps.Keys(got)))
	}
	if _, ok := got["type genDeadType"]; ok {
		t.Fatalf("generated: false should hide dead types in generated files, got %v", slices.Sorted(maps.Keys(got)))
	}
}

func TestDeadcodeTypes(t *testing.T) {
	t.Parallel()

	got, fset := collect(t, &deadcode.Config{Types: true}, false)

	// Types never mentioned by a surviving declaration are dead: deadOnlyType is used only
	// by the dead unusedTopLevel, widget only by its dead method, unusedInner only by the
	// dead unusedStruct (cascade), unitOnlyType only by a unit test that is not loaded,
	// and marker is an interface nothing refers to (its marker method is exempt, the
	// interface is not). stray and strayPtr are used only by their own interface checks,
	// which are reported dead and so no longer count. Live: speaker/thing, cat and gadget
	// (main), meower (the checks that stay), kitten (cat.meow, kept for cat's check),
	// container and embedded (embedded field), list (instantiated), groupLive, lib.Result
	// (Used's signature). genDeadType is in a generated file, which is reported by default.
	wantTypes := []string{"type Exported", "type deadAlias", "type deadOnlyType", "type genDeadType", "type groupDeadA", "type groupDeadB", "type groupDeadC", "type marker", "type stray", "type strayPtr", "type unitOnlyType", "type unusedGeneric", "type unusedInner", "type unusedStruct", "type widget"}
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

	got, _ := collect(t, &deadcode.Config{TreatFunctionsAsUsed: accTests, Types: true}, true)

	// types: unitOnlyType goes with TestUnitHelper, the only thing mentioning it, and
	// testFileType is reported even though it is declared in a _test.go file
	for _, name := range []string{"type unitOnlyType", "type testFileType", "type deadOnlyType"} {
		if _, ok := got[name]; !ok {
			t.Fatalf("%s should be reported under treat-functions-as-used, got %v", name, slices.Sorted(maps.Keys(got)))
		}
	}
	maps.DeleteFunc(got, func(name string, _ analysis.Diagnostic) bool { return strings.HasPrefix(name, "type ") })

	// acceptanceHelper is live via the TestAccFixture_basic root, and initOnlyHelper via
	// the package's initialiser. TestUnitHelper and TestOrphan cover only dead code, so
	// they are reported along with unitOnlyHelper and staleHelper. TestUsed tests live
	// code, so it stays and scaffold is kept for it; TestNothing touches no code outside
	// the test files and stays with its helper. deadTestHelper has no callers. husk.go and
	// generated_husk.go are absent: empty files are only reported with empty-files: true
	want := []string{"Unused", "cat.purr", "check stray", "check strayPtr", "deadChainA", "deadChainB", "deadTestHelper", "gadget.deadHelper", "genDead", "staleHelper", "stray.meow", "strayPtr.meow", "test TestOrphan", "test TestUnitHelper", "unitOnlyHelper", "unusedTopLevel", "widget.deadMethod"}
	names := slices.Sorted(maps.Keys(got))
	if !slices.Equal(names, want) {
		t.Fatalf("dead functions = %v, want %v", names, want)
	}
}

func TestNolintKeeps(t *testing.T) {
	t.Parallel()

	// by default the declarations a nolint comment keeps are not reported at all: the exact lists in the other tests cover that. A driver
	// that hides such reports itself asks to see them, and gets them with no fix
	got, _ := collect(t, &deadcode.Config{Types: true, ReportKept: true}, false)

	for _, name := range []string{"keptHelper", "keptByDoc", "type keptAlias", "type keptStruct", "check keptCheck"} {
		d, ok := got[name]
		if !ok {
			t.Fatalf("%s is kept by a nolint comment and should be reported with report-kept, got %v", name, slices.Sorted(maps.Keys(got)))
		}
		if len(d.SuggestedFixes) != 0 {
			t.Fatalf("%s is kept by a nolint comment and should carry no fix, got %+v", name, d.SuggestedFixes)
		}
	}
	// what a kept declaration needs counts as used, so it is not reported even here
	for _, name := range []string{"keptCallee", "type keptField", "keptCheck.meow", "type keptCheck"} {
		if _, ok := got[name]; ok {
			t.Fatalf("%s is needed by a kept declaration and should not be reported, got %v", name, slices.Sorted(maps.Keys(got)))
		}
	}
}

func TestFixDeletesFiles(t *testing.T) {
	t.Parallel()

	fixture, err := filepath.Abs(filepath.Join("testdata", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}

	got, fset := collectIn(t, dir, &deadcode.Config{TreatFunctionsAsUsed: accTests, EmptyFiles: true, Fix: true}, true)

	// stale.go and orphan_test.go hold nothing but dead code, and the two husks hold no code at all: a fix run deletes them rather than
	// report what is in them. directives.go holds a generate directive and main.go still has live code, so both stay
	for file, wantGone := range map[string]bool{"stale.go": true, "orphan_test.go": true, "husk.go": true, "generated_husk.go": true, "directives.go": false, "main.go": false, "main_test.go": false} {
		_, err := os.Stat(filepath.Join(dir, file))
		if gone := os.IsNotExist(err); gone != wantGone {
			t.Fatalf("%s: deleted = %v, want %v", file, gone, wantGone)
		}
	}
	// nothing in a deleted file is reported as well
	for name, d := range got {
		if _, err := os.Stat(fset.Position(d.Pos).Filename); err != nil {
			t.Fatalf("%s is reported in a file that was deleted, got %v", name, slices.Sorted(maps.Keys(got)))
		}
	}
	if _, ok := got["test TestUnitHelper"]; !ok {
		t.Fatalf("dead code in files that stay should still be reported, got %v", slices.Sorted(maps.Keys(got)))
	}
}

func TestTreatFunctionsAsUsedAndTest(t *testing.T) {
	t.Parallel()

	// test: true alongside treat-functions-as-used keeps the whole test harness as entry
	// points, so even unit-test-only code is live
	got, _ := collect(t, &deadcode.Config{TreatFunctionsAsUsed: accTests, Test: true}, true)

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

func TestCacheSafeAnalyzers(t *testing.T) {
	t.Parallel()

	fixture, err := filepath.Abs(filepath.Join("testdata", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(fixture)); err != nil {
		t.Fatal(err)
	}

	// the second analyzer's name stands for what a scan of the copy finds
	scan := func() string {
		t.Helper()

		analyzers := deadcode.NewCacheSafeAnalyzers(&deadcode.Config{Dir: dir, Types: true})
		if err := analysis.Validate(analyzers); err != nil {
			t.Fatal(err)
		}
		if len(analyzers) != 2 || analyzers[0].Name != "deadcode" || !strings.HasPrefix(analyzers[1].Name, "deadcode_") {
			t.Fatalf("expected the deadcode analyzer and one named after the scan, got %v", analyzers)
		}
		if _, err := analyzers[1].Run(&analysis.Pass{Analyzer: analyzers[1]}); err != nil {
			t.Fatalf("the analyzer named after the scan should do nothing, got %v", err)
		}
		return analyzers[1].Name
	}
	write := func(file, src string) {
		t.Helper()

		if err := os.WriteFile(filepath.Join(dir, file), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	before := scan()
	if again := scan(); again != before {
		t.Fatalf("nothing changed, so the name should be the same: %s then %s", before, again)
	}

	// new code that is used changes nothing about what is dead, so reports kept under the name are still right
	write("extra.go", "package main\n\nfunc init() {}\n")
	if extra := scan(); extra != before {
		t.Fatalf("the same dead code was found, so the name should be the same: %s then %s", before, extra)
	}

	// a caller in the main package brings lib.Unused to life with nothing in lib touched, so reports kept for lib are now wrong
	write("caller.go", "package main\n\nimport \"fixture/lib\"\n\nfunc init() { lib.Unused() }\n")
	if called := scan(); called == before {
		t.Fatalf("lib.Unused is now called, so the name should have changed from %s", before)
	}

	// and with the caller gone it is dead again
	if err := os.Remove(filepath.Join(dir, "caller.go")); err != nil {
		t.Fatal(err)
	}
	if after := scan(); after != before {
		t.Fatalf("the caller is gone again, so the name should be back to %s, got %s", before, after)
	}
}

func TestCacheSafeAnalyzersScanFailure(t *testing.T) {
	t.Parallel()

	dir, err := filepath.Abs(filepath.Join("testdata", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	failed := deadcode.NewCacheSafeAnalyzers(&deadcode.Config{Dir: dir, Patterns: []string{"./lib/..."}})
	worked := deadcode.NewCacheSafeAnalyzers(&deadcode.Config{Dir: dir})

	// a scan that failed found nothing, which must not pass for a scan that found nothing dead
	if failed[1].Name == worked[1].Name {
		t.Fatalf("a failed scan and a working one should not share the name %s", failed[1].Name)
	}

	// the failure is still reported by the first package pass
	pass := &analysis.Pass{Analyzer: failed[0], Fset: token.NewFileSet(), Report: func(analysis.Diagnostic) {}}
	if _, err := failed[0].Run(pass); err == nil || !strings.Contains(err.Error(), "no main packages") {
		t.Fatalf("expected a no-main-packages error, got %v", err)
	}
}
