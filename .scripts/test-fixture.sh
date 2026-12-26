#!/usr/bin/env bash
#
# Runs the plugin over the test fixture inside a golangci-lint built with it, and
# checks the reports it gives and what its fixes leave behind. This is the one
# test of the plugin as golangci-lint actually loads it.
#
# Usage: ./.scripts/test-fixture.sh /path/to/golangci-with-modules
set -euo pipefail

gcl="${1:?give the path to a golangci-lint built with the deadcode plugin}"
fixture="$(cd "$(dirname "$0")/../deadcode/testdata/fixture" && pwd)"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

# a copy of the fixture with a golangci-lint config whose deadcode settings are the first argument
copy() {
  cp -R "$fixture" "$tmp/$2"
  cat > "$tmp/$2/.golangci.yml" <<YAML
version: "2"
linters:
  default: none
  enable: [deadcode]
  # golangci-lint hides reports in generated files unless told not to
  exclusions:
    generated: disable
  settings:
    custom:
      deadcode: {type: module, settings: {$1}}
YAML
  cd "$tmp/$2"
}

# the number of report lines holding the first argument must be the second
expect() {
  local got
  got="$(grep -c "$1" report.txt || true)"
  if [ "$got" != "$2" ]; then
    echo "expected $2 reports of '$1', got $got:" >&2
    cat report.txt >&2
    exit 1
  fi
}

echo "==> default settings: the known-dead functions and the checks on unused types"
copy '' plain
"$gcl" run --allow-parallel-runners ./... > report.txt 2>&1 || true
expect 'unreachable func' 15
expect 'unused interface check' 2
expect 'unused type' 0

echo "==> types: the known-dead types are reported alongside"
copy 'types: true' types
"$gcl" run --allow-parallel-runners ./... > report.txt 2>&1 || true
expect 'unreachable func' 15
expect 'unused interface check' 2
expect 'unused type' 15

echo "==> fix: everything is removed and the program still compiles"
"$gcl" run --allow-parallel-runners --fix ./... > /dev/null 2>&1 || true
go build ./...

echo "==> fix with tests weighed: the tests still compile, and files left with no code are deleted"
copy 'types: true, empty-files: true, treat-functions-as-used: "^TestAcc"' tests
"$gcl" run --allow-parallel-runners --fix ./... > /dev/null 2>&1 || true
go vet ./...
for file in stale.go orphan_test.go; do
  if [ -e "$file" ]; then
    echo "$file holds only dead code and should have been deleted" >&2
    exit 1
  fi
done

echo "==> kept results: a change in another package is seen without clearing golangci-lint's cache"
copy '' kept
# its own empty cache, so the first run starts from nothing and the next two have its results to reuse
lint() { GOLANGCI_LINT_CACHE="$tmp/cache" "$gcl" run --allow-parallel-runners ./... > report.txt 2>&1 || true; }
lint
expect 'unreachable func: Unused' 1
# a caller in the main package brings lib.Unused to life, with nothing in lib touched
printf 'package main\n\nimport "fixture/lib"\n\nfunc init() { lib.Unused() }\n' > caller.go
lint
expect 'unreachable func: Unused' 0
# and with the caller gone it is dead again
rm caller.go
lint
expect 'unreachable func: Unused' 1

echo "==> fixture ok"
