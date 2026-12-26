## v0.1.1 (2026-12-25)

- **Reports no longer go stale.** A change in another package is now seen without clearing golangci-lint's cache.
- **The licence is now AGPL-3.0.** Anyone who runs a changed copy for others over a network must share their changes.
- **Built with Go 1.27.5, which closes a hole that let a forged certificate pass as real.**

## v0.1.0 (2026-12-05)

- golangci-lint module plugin and standalone binary that find dead code across the whole program, wrapping `golang.org/x/tools/cmd/deadcode`
- suggested fixes: `--fix` deletes dead declarations, doc comments included
- `patterns`, `test`, `tags` and `generated` settings mirroring the upstream flags, except `generated` defaults to true
- `treat-functions-as-used`: regex of function names treated as entry points (e.g. `^TestAcc`); other tests are kept when any code they touch is used, and removed along with code only they cover
- `types`: also report package-level types that nothing left standing mentions
- `empty-files`: report files with no declarations; a `--fix` run deletes them, along with files whose every declaration is dead
- an interface check (`var _ I = T{}`) is not a use: a type used only by its own check is reported, together with the check and the methods it asks for
- `//nolint:deadcode` keeps a declaration and counts it as used, so what it needs and the tests covering it stay
