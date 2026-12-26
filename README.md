# deadcode-golangci

[![GitHub release](https://img.shields.io/github/v/release/katbyte/deadcode-golangci?color=blueviolet)](https://github.com/katbyte/deadcode-golangci/releases/latest)
[![Go Version](https://img.shields.io/github/go-mod/go-version/katbyte/deadcode-golangci?label=go&color=00ADD8)](https://github.com/katbyte/deadcode-golangci/blob/main/go.mod)
[![License](https://img.shields.io/github/license/katbyte/deadcode-golangci?color=blue)](https://github.com/katbyte/deadcode-golangci/blob/main/LICENSE)
![build](https://github.com/katbyte/deadcode-golangci/actions/workflows/build.yaml/badge.svg)
![tests](https://github.com/katbyte/deadcode-golangci/actions/workflows/pr-tests.yaml/badge.svg)
![lint](https://github.com/katbyte/deadcode-golangci/actions/workflows/pr-golangci-lint.yaml/badge.svg)
![CodeQL](https://github.com/katbyte/deadcode-golangci/actions/workflows/codeql-analysis.yml/badge.svg)
[![coverage](https://img.shields.io/endpoint?url=https://raw.githubusercontent.com/katbyte/deadcode-golangci/badges/coverage.json)](https://github.com/katbyte/deadcode-golangci/actions/workflows/coverage.yaml)

A [golangci-lint](https://golangci-lint.run/) module plugin wrapping [`golang.org/x/tools/cmd/deadcode`](https://pkg.go.dev/golang.org/x/tools/cmd/deadcode)'s whole-program dead code detection, plus what upstream doesn't have: **suggested fixes**, so `golangci-lint run --fix` (or the standalone binary's `-fix`) deletes the dead declarations for you.

`cmd/deadcode` is not a per-package analyzer: it loads the complete program, builds SSA, and computes the functions reachable from every `main` package's `main` and `init` via rapid type analysis (RTA) — which is exactly why it catches what per-package linters like `unused` cannot (unreachable call cycles, exported-but-dead API, functions only called by other dead functions). To fit golangci-lint's per-package model, the analyzer performs that whole-program scan itself once per run, then each per-package pass reports the dead functions declared in its files.

The reachability logic mirrors `cmd/deadcode` (same RTA roots, generated-file and marker-method handling); portions are derived from it (BSD-3-Clause, Copyright The Go Authors).

## Installation

Add to your `.custom-gcl.yml`:

```yaml
version: v2.12.2
plugins:
  - module: "github.com/katbyte/deadcode-golangci"
    import: "github.com/katbyte/deadcode-golangci/plugin"
    version: v0.1.0
```

Build the custom binary:

```bash
golangci-lint custom
```

Then enable in `.golangci.yml`:

```yaml
linters:
  enable:
    - deadcode
  settings:
    custom:
      deadcode:
        type: module
```

## Removing Dead Code

Every report carries a suggested fix deleting the whole declaration, doc comment included:

```bash
./custom-gcl run --fix ./...
```

Three things to know (a fix run also prints a reminder to stderr when it removes anything):

- **Removal cascades.** Deleting a dead function can make the functions only it called newly dead — the scan is a snapshot, so rerun until clean.
- **Imports may be orphaned.** A deleted function's imports are not removed; run `goimports` (or let golangci-lint's `goimports` formatter fix it in the same run).
- **Tests go with the code they cover.** With `treat-functions-as-used`, a test the regex does not match is kept when any of the code it touches is used, and everything else it needs is kept for it. A test that only covers dead code is reported and removed with that code, so what a fix leaves behind still compiles, tests included. Without the setting (and without `test: true`) tests are not loaded at all: a test of removed code is left behind and breaks `go test`.
- **Types are reported separately.** Functions are the only thing RTA reasons about, so a type left behind once its last user is deleted is not reported unless `types: true` is set — see "Removing Dead Types" below.
- **An interface check is not a use.** A type whose only mention is its own `var _ I = T{}` is dead: the check and the methods it asks for are reported and removed together, and the type itself with `types: true`. Once anything else uses the type, the check stays and those methods are kept. A check that is never reported (in a generated file with `generated: false`) counts as a use.
- **Empty files are dead code.** With `empty-files: true`, a file with no declarations is reported, and a `--fix` run deletes it from disk. A fix run also deletes a file whose every declaration is dead, instead of emptying it and leaving the shell (comments + package clause + imports) behind; each deletion is printed to stderr. It applies regardless of the `generated` setting: if a deleted file was generated, the next `go generate` recreates it — that's the cue to delete the `//go:generate` directive producing it instead. Files left alone: package documentation (doc comment on the package clause), files holding `//go:generate` directives, and files importing a package only for its side effects.

## Removing Dead Types

RTA computes reachable *functions*; types are outside its model, which is why removing dead functions routinely strands the structs, interfaces and aliases only they referred to (and why `unused` then complains about the unexported ones, while exported ones linger forever). `types: true` closes that gap:

```yaml
settings:
  types: true
```

A package-level named type is dead when no surviving declaration mentions it. Liveness is seeded from every function *not* reported dead — reachable ones, and exempt ones the fix leaves alone such as test-file, generated-file and marker-method functions — plus every package-level `var` and `const` (their initialisers run at package init) except interface checks reported dead, then propagated through each live type's own declaration: struct fields, embedded types, interface method signatures, type arguments, alias targets. Everything else is reported with a fix deleting the declaration, doc comment included. Because liveness is computed from what will remain, a type referenced only by dead functions is reported in the *same* pass as those functions, and so is a whole cluster of types that only reference each other — no extra fix rounds for the type cascade. Local types, struct fields, vars and consts are not covered; `unused` handles those.

Two details about fixes: when every type in a parenthesised `type ( ... )` group is dead, the fix on the first one deletes the whole group and the others carry no fix (edits never overlap); in a partly live group each dead type loses just its own spec. As with functions, `generated` gates reporting inside generated files, and `//nolint:deadcode` on the `type` line (or the spec's line inside a group) keeps the type and whatever its declaration mentions.

## Settings

```yaml
linters:
  settings:
    custom:
      deadcode:
        type: module
        settings:
          patterns: ["./..."]  # package patterns containing the program entry points
          test: false          # include test packages and executables as entry points
          treat-functions-as-used: ""  # regex of function names treated as used, i.e. extra entry points (e.g. ^TestAcc)
          tags: ""             # extra build tags for the whole-program scan
          generated: true      # report dead code declared in generated Go files
          empty-files: false   # report files containing no declarations, and let --fix delete files left with no code
          types: false         # report package-level named types referenced by no surviving declaration
```

`patterns` defaults to `./...` relative to the directory golangci-lint runs from, which is right for a module linted from its root. The scan needs program entry points: if the patterns contain no `main` package (a pure library), the linter fails with an explanatory error — set `test: true` to use test executables as entry points instead, which treats anything reachable from the module's tests as live.

`test`, `tags` and `generated` correspond to `cmd/deadcode`'s `-test`, `-tags` and `-generated` flags, except that `generated` is on by default: dead generated code is reported, and regenerating afterwards shows what the generator still produces. Set `generated: false` to leave generated files alone. golangci-lint hides reports in generated files on its own, so pair the two: either turn its filter off (`linters.exclusions.generated: disable`) or set `generated: false` here. Left mismatched, `--fix` can delete hand-written code that a generated file it skipped still needs. Upstream's `-filter` is unnecessary here: reports are inherently limited to the packages golangci-lint is linting.

`empty-files` (no upstream equivalent) reports files containing no declarations as dead code, and lets `--fix` delete files left with no code — see "Empty files are dead code" above. Recommended alongside `--fix`, which otherwise leaves such files behind.

`types` (no upstream equivalent) also reports package-level named types no surviving declaration references — see "Removing Dead Types" above.

`treat-functions-as-used` treats functions whose name matches a regex as used — note this makes them *entry points*, not a suppression list: the matched functions and everything they transitively call become live (e.g. `^TestAcc` for terraform provider acceptance tests). Test packages are loaded, but unlike `test: true` the test harness itself is not a root: production code kept alive only by its own unit tests is still reported dead, and those tests are reported with it. A test that also touches live code is kept, with everything it needs — see "Tests go with the code they cover" above. Dead helpers and types in `_test.go` files are reported like any other. If golangci-lint is set to skip test files, the tests are not removed and `go test` breaks.

## Standalone Binary

The module root builds a standalone `singlechecker` driver — upstream `deadcode` with `-fix` support:

```bash
go install github.com/katbyte/deadcode-golangci@latest
deadcode-golangci -fix ./...
```

Its analyzer flags are `-patterns`, `-roots-test`, `-treat-functions-as-used`, `-buildtags`, `-generated`, `-empty-files` and `-types` (`-test` and `-tags` are taken by the analysis driver itself, whose flags apply to the driver's own package load, not the whole-program scan).

## Caveats

- **Second package load.** The whole-program scan cannot reuse golangci-lint's package load (it needs SSA of the full program including dependencies), so the program is loaded twice. On large repos expect the linter to take roughly as long as a `cmd/deadcode` run.
- **A scan on every run.** golangci-lint reuses a package's results until that package changes, but whether code is dead depends on every package. So the scan runs each time, and when it finds something different every package is linted afresh, by all linters.
- **Reflection.** Like `cmd/deadcode`, RTA conservatively treats all methods of any type converted to an interface as reachable (they may be called via reflection), and code reached *only* through `reflect` or `go:linkname` may still be reported dead — use `//nolint:deadcode` for those.

## Ignoring Reports

A `//nolint:deadcode` comment on the `func`, `type` or interface check line, or in the declaration's doc comment, keeps that declaration. Combined lists such as `//nolint:staticcheck,deadcode` and a bare `//nolint` work too, and the standalone binary honours them as well as golangci-lint. A kept declaration counts as used: what it calls or mentions stays, and so do the tests covering it.
