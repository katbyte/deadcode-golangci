// Package deadcode wraps the whole-program reachability analysis of
// golang.org/x/tools/cmd/deadcode as a go/analysis analyzer, so it can run inside
// golangci-lint (as a module plugin) or any analysis driver, and adds suggested
// fixes that delete the dead declarations so drivers can remove them with --fix.
//
// cmd/deadcode is not a per-package analyzer: it loads the complete program,
// builds SSA, and computes the set of functions reachable from every main
// package's main and init functions using rapid type analysis (RTA). To fit the
// per-package go/analysis model, this analyzer performs that whole-program scan
// itself exactly once (with its own packages.Load, independent of the driver's),
// then each per-package pass simply reports the dead functions declared in its
// own files by matching declaration positions.
//
// The reachability logic mirrors cmd/deadcode; portions are derived from
// golang.org/x/tools/cmd/deadcode (BSD-3-Clause, Copyright The Go Authors).
package deadcode

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/callgraph/rta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

const doc = `report unreachable functions determined by whole-program rapid type analysis (RTA)

Wraps golang.org/x/tools/cmd/deadcode: the program is loaded in full, and any
source-level function not reachable from a main package's main or init function
is reported. With types enabled, named types referenced by no surviving declaration
are reported too. A type used only by its own interface check (var _ I = T{}) is not
used: the check and the methods it asks for are reported. Each report carries a
suggested fix deleting the declaration.`

// Config configures the whole-program scan; the zero value scans "./..." from
// the current directory, matching how golangci-lint is normally invoked.
type Config struct {
	Dir      string   // directory to load the program from (default: current directory)
	Patterns []string // package patterns containing the program entry points (default: ["./..."])
	Test     bool     // include implicit test packages and executables as entry points
	// TreatFunctionsAsUsed is a regex of function names treated as used, i.e. as extra
	// entry points: the matched functions and everything they transitively call are live
	// (e.g. ^TestAcc). Implies loading test packages. A test it does not match is kept
	// when any of the code it touches is used, and reported when it only covers dead code.
	TreatFunctionsAsUsed string
	Tags                 string // comma-separated list of extra build tags (see: go help buildconstraint)
	SkipGenerated        bool   // leave generated Go files out of the report; a check in one then counts as a use of its type
	// EmptyFiles reports files containing no declarations — dead code that a fix
	// cannot remove by editing text. On a fix run such a file is deleted instead, and
	// so is a file whose every declaration is dead. Package documentation files and
	// files holding //go:generate directives are never reported or deleted.
	EmptyFiles bool
	// ReportKept also reports the declarations a //nolint:deadcode comment keeps. It is for a driver that hides such reports itself and needs
	// to see one to know the comment is doing something, as golangci-lint does.
	ReportKept bool
	// Fix says fixes are being applied, which lets EmptyFiles delete files. It is set automatically when --fix or -fix is on the command line.
	Fix bool
	// Types reports package-level named types (structs, interfaces, aliases, ...)
	// that no surviving declaration references: liveness is seeded from every
	// function not reported dead and every package-level var and const, then
	// propagated through the types they mention (struct fields, embedded types,
	// signatures, type arguments). Types referenced only by dead functions or only
	// by other dead types are dead too, and are reported in the same pass.
	Types bool
}

// NewAnalyzer returns a deadcode analyzer whose whole-program scan uses cfg.
// The scan runs once per analyzer instance, on the first package pass.
func NewAnalyzer(cfg *Config) *analysis.Analyzer {
	return (&detector{cfg: cfg}).analyzer()
}

// NewCacheSafeAnalyzers is NewAnalyzer for a driver that keeps each package's reports and reuses them until that package changes, as
// golangci-lint does. Whether code is dead depends on every package, so the scan runs straight away and a second analyzer, which reports
// nothing, is named after what it found: golangci-lint files what it keeps under the analyzers' names, so a different result is a fresh start.
func NewCacheSafeAnalyzers(cfg *Config) []*analysis.Analyzer {
	d := &detector{cfg: cfg}
	d.once.Do(d.scan)

	return []*analysis.Analyzer{d.analyzer(), {
		Name: "deadcode_" + d.fingerprint(),
		Doc:  "reports nothing: its name changes with what the deadcode scan found, so reports kept from an earlier scan are not reused",
		Run:  func(*analysis.Pass) (any, error) { return nil, nil },
	}}
}

// Analyzer is a ready-made instance for standalone drivers (e.g. singlechecker), configured
// via -patterns, -roots-test, -treat-functions-as-used, -buildtags and -generated flags.
// (-test and -tags are taken by the analysis driver itself, whose flags apply to
// the driver's own package load, not this analyzer's whole-program scan.)
var Analyzer = func() *analysis.Analyzer {
	cfg := &Config{}
	a := NewAnalyzer(cfg)
	a.Flags.Func("patterns", "comma-separated package `patterns` containing the program entry points (default ./...)", func(s string) error {
		cfg.Patterns = strings.Split(s, ",")
		return nil
	})
	a.Flags.BoolVar(&cfg.Test, "roots-test", false, "include implicit test packages and executables as entry points")
	a.Flags.StringVar(&cfg.TreatFunctionsAsUsed, "treat-functions-as-used", "", "treat functions whose name matches this `regex` as used, i.e. as extra entry points (e.g. ^TestAcc); implies loading test packages; other tests are kept when any code they touch is used, and reported when they only cover dead code")
	a.Flags.StringVar(&cfg.Tags, "buildtags", "", "comma-separated list of extra build `tags` for the whole-program scan")
	a.Flags.BoolFunc("generated", "report dead code declared in generated Go files (default true)", func(s string) error {
		report, err := strconv.ParseBool(s)
		cfg.SkipGenerated = !report
		return err
	})
	a.Flags.BoolVar(&cfg.EmptyFiles, "empty-files", false, "report files containing no declarations, and on a fix run delete files left with no code")
	a.Flags.BoolVar(&cfg.Types, "types", false, "report package-level named types referenced by no surviving declaration")
	return a
}()

// position keys functions by the source position of their declared name, the
// only identity shared between the scan's FileSet and each driver pass's FileSet.
type position struct {
	file      string
	line, col int
}

type detector struct {
	cfg         *Config
	once        sync.Once
	err         error               // whole-program scan failure, reported by one pass only
	errReported atomic.Bool         // whether a pass has reported err yet
	dead        map[position]string // dead functions, keyed by the position of their name
	deadTypes   map[position]string // dead named types, keyed by the position of their name
	deadChecks  map[position]string // interface checks on types nothing else uses, keyed by the position of their blank name, holding the type's name
	deadTests   map[position]bool   // the dead functions that are tests covering only dead code, which changes the wording of their report
	kept        map[position]string // declarations a //nolint:deadcode comment keeps, holding the report they would otherwise get
	fixing      bool                // fixes are being applied
	deleteMu    sync.Mutex          // passes run side by side and the same file can come up in more than one, so deleting takes turns
	deleted     map[string]bool     // the files a fix run has deleted
}

// posKey is where pos sits in its file, in the form the scan and the driver's passes can both look up.
func posKey(fset *token.FileSet, pos token.Pos) position {
	posn := fset.Position(pos)
	return position{posn.Filename, posn.Line, posn.Column}
}

func (d *detector) analyzer() *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "deadcode",
		Doc:  doc,
		URL:  "https://github.com/katbyte/deadcode-golangci",
		Run:  d.run,
	}
}

// fingerprint is a short name for what the scan found: the same for the same findings in the same places, and different for any others.
func (d *detector) fingerprint() string {
	var found []string
	if d.err != nil {
		found = append(found, "error "+d.err.Error())
	}

	for kind, names := range map[string]map[position]string{"func": d.dead, "type": d.deadTypes, "check": d.deadChecks} {
		for at, name := range names {
			found = append(found, fmt.Sprintf("%s %s:%d:%d %s %t", kind, at.file, at.line, at.col, name, d.deadTests[at]))
		}
	}
	slices.Sort(found)

	sum := sha256.Sum256([]byte(strings.Join(found, "\n")))
	return hex.EncodeToString(sum[:16])
}

func (d *detector) run(pass *analysis.Pass) (any, error) {
	d.once.Do(d.scan)
	if d.err != nil {
		// return the scan failure from a single pass rather than repeating it for
		// every package in the program
		if d.errReported.CompareAndSwap(false, true) {
			return nil, d.err
		}
		return nil, nil
	}

	for _, file := range pass.Files {
		filename := pass.Fset.Position(file.Package).Filename

		// a fix run deletes a file that would be left with no code, rather than leave its shell behind for someone to remove by hand
		if d.cfg.EmptyFiles && d.fixing && d.allDead(pass, file) && d.remove(filename) {
			continue
		}

		// a file with no declarations is itself dead code — whether it was checked in
		// empty or is the husk left behind once a fix removed its last declaration —
		// so report it rather than leave it to linger silently. If the file is
		// generated, deleting it just means the next 'go generate' recreates it and
		// the report returns — the cue to delete the //go:generate directive producing
		// it instead. Package documentation files (a doc comment on the package
		// clause), side-effect imports, and files holding //go:generate directives (no
		// declarations by design) are deliberate and stay quiet.
		if len(file.Decls) == 0 && file.Doc == nil {
			if d.cfg.EmptyFiles && !hasGenerateDirectives(filename) {
				pass.Report(analysis.Diagnostic{
					Pos:     file.Name.Pos(),
					End:     file.Name.End(),
					Message: "empty file - dead code, remove it (a fix run deletes it)",
				})
			}
			continue
		}

		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				if genDecl, ok := decl.(*ast.GenDecl); ok {
					d.reportDeadSpecs(pass, genDecl)
				}
				continue
			}

			key := posKey(pass.Fset, fn.Name.Pos())
			d.reportKept(pass, fn.Name)
			name, isDead := d.dead[key]
			if !isDead {
				continue
			}

			message, fix := "unreachable func: "+name, "Remove unreachable func "+name
			if d.deadTests[key] {
				message, fix = "test only covers dead code: "+name, "Remove test "+name
			}

			// the fix deletes the entire declaration, doc comment included
			start := fn.Pos()
			if fn.Doc != nil {
				start = fn.Doc.Pos()
			}

			pass.Report(analysis.Diagnostic{
				Pos:     fn.Name.Pos(),
				End:     fn.Name.End(),
				Message: message,
				SuggestedFixes: []analysis.SuggestedFix{{
					Message:   fix,
					TextEdits: []analysis.TextEdit{{Pos: start, End: fn.End()}},
				}},
			})
		}
	}

	return nil, nil
}

// reportKept reports a declaration that a //nolint:deadcode comment keeps, with no fix, when the driver has asked to see those.
func (d *detector) reportKept(pass *analysis.Pass, name *ast.Ident) {
	if message, ok := d.kept[posKey(pass.Fset, name.Pos())]; ok && d.cfg.ReportKept {
		pass.Report(analysis.Diagnostic{Pos: name.Pos(), End: name.End(), Message: message})
	}
}

// allDead reports whether a fix run would leave no code in the file: it has no declarations at all, or every one of them is dead. A file that
// imports a package only for its side effects never counts, as deleting the file would drop that import too.
func (d *detector) allDead(pass *analysis.Pass, file *ast.File) bool {
	code := false
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			if _, dead := d.dead[posKey(pass.Fset, decl.Name.Pos())]; !dead {
				return false
			}
			code = true
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.ImportSpec:
					if spec.Name != nil && spec.Name.Name == "_" {
						return false
					}
				case *ast.TypeSpec:
					if _, dead := d.deadTypes[posKey(pass.Fset, spec.Name.Pos())]; !dead {
						return false
					}
					code = true
				case *ast.ValueSpec:
					if _, dead := d.deadChecks[posKey(pass.Fset, spec.Names[0].Pos())]; !dead {
						return false
					}
					code = true
				}
			}
		default:
			return false
		}
	}
	return code || len(file.Decls) == 0
}

// remove deletes a file with no live code and reports whether it is gone, by this pass or an earlier one.
func (d *detector) remove(filename string) bool {
	d.deleteMu.Lock()
	defer d.deleteMu.Unlock()

	if d.deleted[filename] {
		return true
	}
	if !removable(filename) || os.Remove(filename) != nil {
		return false
	}

	if d.deleted == nil {
		d.deleted = make(map[string]bool)
	}
	d.deleted[filename] = true
	fmt.Fprintf(os.Stderr, "deadcode: deleted %s - nothing in it is used\n", filename)
	return true
}

// removable reports whether a file with no live code may be deleted outright. Two kinds are left alone: package documentation and files
// holding //go:generate directives. The source is read rather than the syntax
// tree because golangci-lint hands analyzers comment-free files.
func removable(filename string) bool {
	src, err := os.ReadFile(filename) //nolint:gosec // the path comes from the driver's FileSet, not user input
	if err != nil {
		return false
	}
	if strings.Contains(string(src), "//go:generate") {
		return false
	}

	file, err := parser.ParseFile(token.NewFileSet(), filename, src, parser.PackageClauseOnly|parser.ParseComments)
	return err == nil && file.Doc == nil
}

// deadSpec is one dead entry of a type or var declaration, with the wording of its report.
type deadSpec struct {
	spec    ast.Spec
	name    *ast.Ident
	doc     *ast.CommentGroup
	comment *ast.CommentGroup
	message string
	fix     string
}

// reportDeadSpecs reports the dead types and dead interface checks in a declaration. When everything in a parenthesised group is dead the fix on
// the first entry deletes the whole declaration and the rest carry no fix, so edits never overlap; otherwise each fix deletes its own entry,
// doc and trailing line comment included.
func (d *detector) reportDeadSpecs(pass *analysis.Pass, decl *ast.GenDecl) {
	var dead []deadSpec
	for _, spec := range decl.Specs {
		switch spec := spec.(type) {
		case *ast.TypeSpec:
			d.reportKept(pass, spec.Name)
			if name, ok := d.deadTypes[posKey(pass.Fset, spec.Name.Pos())]; ok {
				dead = append(dead, deadSpec{spec, spec.Name, spec.Doc, spec.Comment, "unused type: " + name, "Remove unused type " + name})
			}
		case *ast.ValueSpec:
			d.reportKept(pass, spec.Names[0])
			if name, ok := d.deadChecks[posKey(pass.Fset, spec.Names[0].Pos())]; ok {
				dead = append(dead, deadSpec{spec, spec.Names[0], spec.Doc, spec.Comment, "unused interface check: " + name, "Remove unused interface check on " + name})
			}
		default:
		}
	}
	wholeDecl := len(dead) == len(decl.Specs)

	for i, ds := range dead {
		diag := analysis.Diagnostic{Pos: ds.name.Pos(), End: ds.name.End(), Message: ds.message}

		start, end := ds.spec.Pos(), ds.spec.End()
		if ds.doc != nil {
			start = ds.doc.Pos()
		}
		if ds.comment != nil {
			end = ds.comment.End()
		}
		if wholeDecl {
			start, end = decl.Pos(), decl.End()
			if decl.Doc != nil {
				start = decl.Doc.Pos()
			}
		}

		// in an all-dead group only the first entry carries the fix, which deletes the group
		if !wholeDecl || i == 0 {
			diag.SuggestedFixes = []analysis.SuggestedFix{{Message: ds.fix, TextEdits: []analysis.TextEdit{{Pos: start, End: end}}}}
		}
		pass.Report(diag)
	}
}

// scan runs the whole-program analysis of cmd/deadcode: load the complete
// program, build SSA, compute RTA reachability from every main package's main
// and init, and record the declaration positions of unreachable source functions.
func (d *detector) scan() {
	patterns := d.cfg.Patterns
	if len(patterns) == 0 {
		patterns = []string{"./..."}
	}

	var rootFuncs *regexp.Regexp
	if d.cfg.TreatFunctionsAsUsed != "" {
		re, err := regexp.Compile(d.cfg.TreatFunctionsAsUsed)
		if err != nil {
			d.err = fmt.Errorf("invalid treat-functions-as-used regex %q: %w", d.cfg.TreatFunctionsAsUsed, err)
			return
		}
		rootFuncs = re
	}

	cfg := &packages.Config{
		Mode:  packages.LoadAllSyntax | packages.NeedModule,
		Tests: d.cfg.Test || rootFuncs != nil,
		Dir:   d.cfg.Dir,
	}
	if d.cfg.Tags != "" {
		cfg.BuildFlags = []string{"-tags=" + d.cfg.Tags}
	}
	initial, err := packages.Load(cfg, patterns...)
	if err != nil {
		d.err = fmt.Errorf("loading program %v: %w", patterns, err)
		return
	}
	if len(initial) == 0 {
		d.err = fmt.Errorf("no packages match %v", patterns)
		return
	}
	for _, p := range initial {
		if len(p.Errors) > 0 {
			d.err = fmt.Errorf("packages contain errors, e.g. %w", p.Errors[0])
			return
		}
	}

	prog, pkgs := ssautil.AllPackages(initial, ssa.InstantiateGenerics)
	prog.Build()

	mains := ssautil.MainPackages(pkgs)
	if rootFuncs != nil && !d.cfg.Test {
		// drop synthesised test binaries ("pkg.test" main packages): in
		// treat-functions-as-used mode only the explicitly matched test functions are
		// roots, not the whole test harness - otherwise every test would count as an
		// entry point and nothing test-reachable could ever be reported
		mains = slices.DeleteFunc(mains, func(m *ssa.Package) bool {
			return strings.HasSuffix(m.Pkg.Path(), ".test")
		})
	}
	if len(mains) == 0 && rootFuncs == nil {
		d.err = fmt.Errorf("no main packages match %v: deadcode needs program entry points; point patterns at a module containing a main package, or set test: true to use test executables as entry points", patterns)
		return
	}
	roots := make([]*ssa.Function, 0, 2*len(mains))
	for _, main := range mains {
		roots = append(roots, main.Func("init"), main.Func("main"))
	}

	// with treat-functions-as-used, tests the regex does not match are weighed one by one (below) rather than all kept or all ignored
	weighTests := rootFuncs != nil && !d.cfg.Test

	// Gather all source-level functions declared in the initial (module) packages —
	// dependencies are loaded for reachability but never reported, as the driver
	// only runs passes over the module being linted. Synthetic wrappers and nested
	// functions are ignored, as in cmd/deadcode: an unreachable function literal is
	// invariably unreachable because its parent is.
	type srcFunc struct {
		fn   *ssa.Function
		decl *ast.FuncDecl
		pkg  *types.Package
	}
	var (
		sourceFuncs    []srcFunc
		generated      = make(map[string]bool)
		interfaceTypes = make(map[*types.Package][]*types.Interface)
		src            = &source{fset: prog.Fset, funcAt: make(map[position]int), types: make(map[position]typeDecl)}
		checks         = make(map[position]*check)
		tests          = make(map[position]*unitTest)
		seen           = make(map[position]bool)
	)
	d.kept = make(map[position]string)
	for i, p := range initial {
		// the test runner go test writes for each package is generated outside the module and is never ours to report
		if strings.HasSuffix(p.PkgPath, ".test") {
			continue
		}

		// collect the package's named interface types for marker method identification
		var interfaces []*types.Interface
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			if typeName, ok := scope.Lookup(name).(*types.TypeName); ok {
				if iface, ok := typeName.Type().Underlying().(*types.Interface); ok {
					interfaces = append(interfaces, iface)
				}
			}
		}
		interfaceTypes[p.Types] = interfaces

		pkgRooted := false
		for _, file := range p.Syntax {
			filename := p.Fset.File(file.Pos()).Name()
			inTestFile := strings.HasSuffix(filename, "_test.go")
			if ast.IsGenerated(file) {
				generated[filename] = true
			}

			// whatever its tests end up needing, a package with tests is set up to run them, and what its package-level vars and init
			// functions use is not removed with a test
			if weighTests && inTestFile {
				pkgRooted = true
			}

			// nothing is reported in these files, so a check in one of them stays and counts as a use of its type
			unreported := generated[filename] && d.cfg.SkipGenerated

			// a //nolint:deadcode comment keeps the declaration it sits on, and a kept declaration counts as used: what it needs stays too
			nolint := keepLines(p.Fset, file)
			keep := func(pos token.Pos, docs ...*ast.CommentGroup) bool {
				if nolint[p.Fset.Position(file.Package).Line] || nolint[p.Fset.Position(pos).Line] {
					return true
				}
				for _, doc := range docs {
					if doc != nil && slices.ContainsFunc(doc.List, func(c *ast.Comment) bool { return nolint[p.Fset.Position(c.Pos()).Line] }) {
						return true
					}
				}
				return false
			}

			for _, decl := range file.Decls {
				if genDecl, ok := decl.(*ast.GenDecl); ok {
					for _, spec := range genDecl.Specs {
						switch spec := spec.(type) {
						case *ast.TypeSpec:
							key := posKey(p.Fset, spec.Name.Pos())
							if !seen[key] {
								seen[key] = true
								src.types[key] = typeDecl{spec, p.TypesInfo, filename, inTestFile}
							}
							if keep(spec.Name.Pos(), spec.Doc, genDecl.Doc) || keep(genDecl.Pos()) {
								src.keptTypes = append(src.keptTypes, key)
								d.kept[key] = "unused type: " + spec.Name.Name
							}
						case *ast.ValueSpec:
							key := posKey(p.Fset, spec.Names[0].Pos())
							if !seen[key] {
								seen[key] = true
								src.specs = append(src.specs, walk{key, spec, p.TypesInfo, inTestFile})
							}
							if genDecl.Tok != token.VAR {
								continue
							}

							// the methods a check asks for are kept only while the check is: straight away when it cannot be removed, otherwise
							// once its type turns out to be used (below)
							methods, checked := interfaceMethods(prog, p.TypesInfo, spec)
							kept := checked != nil && (keep(spec.Names[0].Pos(), spec.Doc, genDecl.Doc) || keep(genDecl.Pos()))
							if kept {
								d.kept[key] = "unused interface check: " + checked.Name()
							}
							if checked == nil || unreported || kept {
								roots = append(roots, methods...)
								continue
							}
							if checks[key] == nil {
								checks[key] = &check{typeKey: posKey(p.Fset, checked.Pos()), name: checked.Name()}
							}
							checks[key].methods = append(checks[key].methods, methods...)
						default:
						}
					}
					continue
				}

				fnDecl, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				key := posKey(p.Fset, fnDecl.Name.Pos())
				if !seen[key] {
					seen[key] = true
					src.funcAt[key] = len(src.funcs)
					src.funcs = append(src.funcs, walk{key, fnDecl, p.TypesInfo, inTestFile})
				}

				obj, ok := p.TypesInfo.Defs[fnDecl.Name].(*types.Func)
				if !ok {
					continue
				}
				fn := prog.FuncValue(obj)
				if fn == nil {
					continue
				}
				switch {
				case keep(fnDecl.Name.Pos(), fnDecl.Doc):
					roots = append(roots, fn)
					pkgRooted = true
					d.kept[key] = "unreachable func: " + prettyName(fn)
				case rootFuncs != nil && rootFuncs.MatchString(fnDecl.Name.Name):
					roots = append(roots, fn)
					pkgRooted = true
				case weighTests && inTestFile && fnDecl.Recv == nil && fnDecl.Name.Name == "TestMain":
					roots = append(roots, fn)
				case weighTests && inTestFile && fnDecl.Recv == nil && isTestName(fnDecl.Name.Name):
					tests[key] = &unitTest{fn: fn}
				}
				sourceFuncs = append(sourceFuncs, srcFunc{fn, fnDecl, p.Types})
			}
		}

		// a rooted function implies its package was initialised, so root the package's
		// synthetic initialiser too (which transitively runs every imported package's
		// inits) - otherwise init-only code like test environment setup is falsely dead
		if pkgRooted && pkgs[i] != nil {
			if pkgInit := pkgs[i].Func("init"); pkgInit != nil {
				roots = append(roots, pkgInit)
			}
		}
	}

	// a check on a type declared outside the scanned packages says nothing about dead code here, so it is kept
	for key, c := range checks {
		if _, ok := src.types[c.typeKey]; !ok {
			roots = append(roots, c.methods...)
			delete(checks, key)
		}
	}

	// A test that touches nothing outside the test files has nothing to lose, so it is kept. The rest wait to see whether any of what they
	// touch is used (below).
	for key, t := range tests {
		t.touches = src.touches(key)
		if len(t.touches) == 0 {
			roots = append(roots, t.fn)
			delete(tests, key)
		}
	}

	if len(roots) == 0 {
		d.err = fmt.Errorf("no entry points: no main packages match %v and no functions match treat-functions-as-used %q", patterns, d.cfg.TreatFunctionsAsUsed)
		return
	}

	// With Tests enabled the same source declaration appears in multiple package
	// variants ("p" and "p [p.test]") as distinct ssa.Functions; de-duplicate by
	// position, treating a declaration as live if any variant is live.
	reachablePosn := make(map[position]bool)

	// A check is kept once something else uses its type: a reachable function or another package-level var or const mentions it, or a value of
	// it can reach an interface at run time. Keeping a check keeps the methods it asks for, which can bring more types into use, so look again
	// until nothing changes. Checks still waiting at the end are dead, and their methods with them.
	//
	// A test is kept once any of the code it touches is used: it is then testing something real, and everything else it needs is kept for
	// it. Tests still waiting at the end only cover dead code and are removed with it, so what a fix leaves behind still compiles.
	for {
		res := rta.Analyze(roots, false)
		for fn := range res.Reachable {
			if fn.Pos().IsValid() || fn.Name() == "init" {
				reachablePosn[posKey(prog.Fset, fn.Pos())] = true
			}
		}

		before := len(roots)
		for key, t := range tests {
			if slices.ContainsFunc(t.touches, func(fn position) bool { return reachablePosn[fn] }) {
				roots = append(roots, t.fn)
				delete(tests, key)
			}
		}
		for kept := true; kept && len(checks) > 0; {
			live := src.liveTypes(func(fn position) bool { return reachablePosn[fn] }, func(spec position) bool { return checks[spec] == nil })
			res.RuntimeTypes.Iterate(func(t types.Type, _ any) {
				if named := namedType(t); named != nil {
					live[posKey(prog.Fset, named.Pos())] = true
				}
			})

			kept = false
			for key, c := range checks {
				if live[c.typeKey] {
					roots = append(roots, c.methods...)
					delete(checks, key)
					kept = true
				}
			}
		}

		// only newly kept methods and tests can change what is reachable
		if len(roots) == before {
			break
		}
	}

	d.deadChecks = make(map[position]string)
	for key, c := range checks {
		d.deadChecks[key] = c.name
	}

	d.deadTests = make(map[position]bool)
	for key := range tests {
		d.deadTests[key] = true
	}

	d.dead = make(map[position]string)
	for _, sf := range sourceFuncs {
		posn := prog.Fset.Position(sf.fn.Pos())
		key := position{posn.Filename, posn.Line, posn.Column}
		if reachablePosn[key] {
			continue
		}
		reachablePosn[key] = true // suppress duplicates with the same position

		if generated[posn.Filename] && d.cfg.SkipGenerated {
			continue
		}
		if isMarkerMethod(sf.fn, sf.decl, interfaceTypes[sf.pkg]) {
			continue
		}

		d.dead[key] = prettyName(sf.fn)
	}

	if d.cfg.Types {
		d.scanTypes(src, generated)
	}

	// warn fix runs that one pass is not enough: the scan is a snapshot, and deleting a
	// dead function can make the functions only it called newly dead. There is no
	// analyzer API to know fixes will be applied (the driver does that afterwards), so
	// sniff the command line (golangci-lint run --fix / standalone -fix).
	d.fixing = d.cfg.Fix || slices.ContainsFunc(os.Args[1:], func(arg string) bool {
		return arg == "--fix" || arg == "-fix" || arg == "--fix=true" || arg == "-fix=true"
	})
	if len(d.dead)+len(d.deadTypes)+len(d.deadChecks) > 0 && d.fixing {
		fmt.Fprintf(os.Stderr, "deadcode: removing %d unreachable functions, %d unused types and %d unused interface checks - removals cascade (deleting a function can make its callees newly dead), so rerun the fix until it reports nothing, then delete any test files still referencing removed declarations\n", len(d.dead), len(d.deadTypes), len(d.deadChecks))
	}
}

// typeDecl is a package-level named type declared in one of the module's packages.
type typeDecl struct {
	spec       *ast.TypeSpec
	info       *types.Info
	file       string
	inTestFile bool
}

// walk is a declaration to search for the names it uses, with the type information that resolves them.
type walk struct {
	key    position // the declared name
	node   ast.Node
	info   *types.Info
	inTest bool // declared in a _test.go file
}

// source is the module's own declarations, which type liveness is worked out from. Each is held once, keyed by position, however many
// package variants (with tests loaded) it was seen in.
type source struct {
	fset   *token.FileSet
	funcs  []walk                // function declarations
	funcAt map[position]int      // where each function sits in funcs
	specs  []walk                // package-level var and const entries
	types  map[position]typeDecl // package-level named types

	keptTypes []position // the types a //nolint:deadcode comment keeps, which are live whatever mentions them
}

// unitTest is a test that treat-functions-as-used does not name. It is kept when any of the code it touches is used.
type unitTest struct {
	fn      *ssa.Function
	touches []position // the non-test functions it mentions, directly or through helpers in test files
}

// touches returns the module's non-test functions that the function at key mentions, directly or through other functions in test files.
func (s *source) touches(key position) []position {
	var touched []position
	seen := map[position]bool{key: true}
	work := []walk{s.funcs[s.funcAt[key]]}
	for len(work) > 0 {
		item := work[len(work)-1]
		work = work[:len(work)-1]
		ast.Inspect(item.node, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			obj, ok := item.info.Uses[id].(*types.Func)
			if !ok {
				return true
			}

			k := posKey(s.fset, obj.Origin().Pos())
			i, declared := s.funcAt[k]
			if !declared || seen[k] {
				return true
			}
			seen[k] = true
			if s.funcs[i].inTest {
				work = append(work, s.funcs[i])
			} else {
				touched = append(touched, k)
			}
			return true
		})
	}
	return touched
}

// keepLines returns the lines of the file that carry a nolint comment covering this linter: a bare one, or one whose list of linters
// names deadcode or all, on its own or among others.
func keepLines(fset *token.FileSet, file *ast.File) map[int]bool {
	lines := make(map[int]bool)
	for _, group := range file.Comments {
		for _, comment := range group.List {
			text, ok := strings.CutPrefix(strings.TrimLeft(strings.TrimPrefix(comment.Text, "//"), " "), "nolint")
			if !ok || !strings.HasPrefix(comment.Text, "//") {
				continue
			}

			list, named := strings.CutPrefix(text, ":")
			if !named && text != "" && !strings.HasPrefix(text, " ") {
				continue // some other word, such as nolintlint
			}
			list, _, _ = strings.Cut(list, "//")
			if !named || slices.ContainsFunc(strings.Split(list, ","), func(linter string) bool {
				return strings.EqualFold(strings.TrimSpace(linter), "deadcode") || strings.EqualFold(strings.TrimSpace(linter), "all")
			}) {
				lines[fset.Position(comment.Pos()).Line] = true
			}
		}
	}
	return lines
}

// isTestName reports whether go test runs a function with this name: Test, Benchmark, Fuzz or Example, not followed by a lower-case letter.
func isTestName(name string) bool {
	for _, prefix := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			r, _ := utf8.DecodeRuneInString(rest)
			return rest == "" || !unicode.IsLower(r)
		}
	}
	return false
}

// check is a package-level `var _ I = T{}`. It only confirms that T has I's methods, so on its own it does not make T used.
type check struct {
	typeKey position        // where T is declared
	name    string          // T's name, for the report
	methods []*ssa.Function // I's methods on T, kept for as long as the check is
}

// liveTypes returns the types mentioned by the functions and var or const entries the two filters accept, and by the declarations of those
// types in turn: struct fields, embedded types, signatures, type arguments.
func (s *source) liveTypes(keepFunc, keepSpec func(position) bool) map[position]bool {
	var work []walk
	for _, fn := range s.funcs {
		if keepFunc(fn.key) {
			work = append(work, fn)
		}
	}
	for _, spec := range s.specs {
		if keepSpec(spec.key) {
			work = append(work, spec)
		}
	}

	live := make(map[position]bool)
	for _, k := range s.keptTypes {
		live[k] = true
		work = append(work, walk{k, s.types[k].spec, s.types[k].info, s.types[k].inTestFile})
	}

	for len(work) > 0 {
		item := work[len(work)-1]
		work = work[:len(work)-1]
		ast.Inspect(item.node, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			// Uses resolves every mention of a named type, embedded fields included
			obj, ok := item.info.Uses[id].(*types.TypeName)
			if !ok {
				return true
			}

			k := posKey(s.fset, obj.Pos())
			if live[k] {
				return true
			}
			live[k] = true
			if td, ok := s.types[k]; ok {
				work = append(work, walk{k, td.spec, td.info, td.inTestFile})
			}
			return true
		})
	}
	return live
}

// scanTypes computes the dead package-level named types. A type is live when a declaration that will remain mentions it: every function not
// reported dead (reachable, or left alone like marker methods and skipped generated files), every package-level var and const except the
// interface checks reported dead, and the declarations of live types in turn. Everything else is dead, including types mentioned only by
// dead functions or by each other, so a whole dead cluster is reported in one pass.
func (d *detector) scanTypes(src *source, generated map[string]bool) {
	live := src.liveTypes(func(fn position) bool { return d.dead[fn] == "" }, func(spec position) bool { return d.deadChecks[spec] == "" })

	d.deadTypes = make(map[position]string)
	for k, td := range src.types {
		if live[k] {
			continue
		}
		if generated[td.file] && d.cfg.SkipGenerated {
			continue
		}
		d.deadTypes[k] = td.spec.Name.Name
	}
}

// interfaceMethods returns the methods a package-level var declared with an interface type asks of the values given to its blank names. When
// the entry is a lone check (`var _ I = T{}`, one name) it also returns the named type being checked. The scan has to find these itself: a
// value given to a blank name is never turned into the interface, so the reachability analysis does not see the methods as needed.
func interfaceMethods(prog *ssa.Program, info *types.Info, vs *ast.ValueSpec) ([]*ssa.Function, *types.TypeName) {
	if vs.Type == nil {
		return nil, nil
	}
	ifaceType := info.TypeOf(vs.Type)
	if ifaceType == nil {
		return nil, nil
	}
	iface, ok := ifaceType.Underlying().(*types.Interface)
	if !ok {
		return nil, nil
	}

	var (
		methods []*ssa.Function
		checked *types.TypeName
	)
	for vi, name := range vs.Names {
		if name.Name != "_" || vi >= len(vs.Values) {
			continue
		}
		concrete := info.TypeOf(vs.Values[vi])
		if concrete == nil || types.IsInterface(concrete) {
			continue
		}
		if len(vs.Names) == 1 {
			checked = namedType(concrete)
		}

		// only the methods the interface asks for: the check says nothing about the rest of the type's methods
		mset := types.NewMethodSet(concrete)
		for im := range iface.Methods() {
			sel := mset.Lookup(im.Pkg(), im.Name())
			if sel == nil {
				continue
			}
			if f, ok := sel.Obj().(*types.Func); ok {
				if mfn := prog.FuncValue(f); mfn != nil {
					methods = append(methods, mfn)
				}
			}
		}
	}
	return methods, checked
}

// namedType returns the declared type behind t or, for a pointer, behind what it points to; nil when there is none.
func namedType(t types.Type) *types.TypeName {
	t = types.Unalias(t)
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	if named, ok := t.(*types.Named); ok {
		return named.Origin().Obj()
	}
	return nil
}

// hasGenerateDirectives reports whether the file holds //go:generate directives:
// such files (e.g. terraform-provider-azurerm's resourceids.go) have no declarations
// by design and must not be reported. Directives are read from the source rather
// than the AST because golangci-lint hands analyzers comment-free files; this only
// runs for files with no declarations, so the read is rare.
func hasGenerateDirectives(filename string) bool {
	src, err := os.ReadFile(filename) //nolint:gosec // the path comes from the driver's FileSet, not user input
	if err != nil {
		return false
	}
	for line := range strings.Lines(string(src)) {
		if strings.HasPrefix(line, "//go:generate") {
			return true
		}
	}
	return false
}

// prettyName reduces go/ssa's fussy punctuation as cmd/deadcode does,
// e.g. "(*pkg.T).F" -> "T.F". Only top-level functions and methods occur here.
func prettyName(fn *ssa.Function) string {
	name := fn.Name()
	if recv := fn.Signature.Recv(); recv != nil {
		if named := namedType(recv.Type()); named != nil {
			name = named.Name() + "." + name
		}
	}
	return name
}

// isMarkerMethod reports whether fn is a marker method: an unexported,
// empty-bodied method with no parameters or results that implements some named
// interface type in the same package. Such methods exist only to mark the type
// and are never called, so cmd/deadcode does not report them.
func isMarkerMethod(fn *ssa.Function, decl *ast.FuncDecl, interfaceTypes []*types.Interface) bool {
	if fn.Signature.Recv() == nil ||
		ast.IsExported(fn.Name()) ||
		fn.Signature.Params() != nil ||
		fn.Signature.Results() != nil {
		return false
	}

	if decl.Body == nil || len(decl.Body.List) > 0 {
		return false
	}

	return slices.ContainsFunc(interfaceTypes, func(iface *types.Interface) bool {
		return types.Implements(fn.Signature.Recv().Type(), iface)
	})
}
