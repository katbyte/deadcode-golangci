// The deadcode-golangci command runs the deadcode analyzer standalone, outside
// golangci-lint. Unlike golang.org/x/tools/cmd/deadcode it supports -fix, which
// deletes the dead declarations in place:
//
//	deadcode-golangci -fix ./...
//
// Dead code is reported (and removed) per whole-program RTA reachability; see
// the deadcode package for details and flags.
package main

import (
	"fmt"
	"os"

	"golang.org/x/tools/go/analysis/singlechecker"

	"github.com/katbyte/deadcode-golangci/deadcode"
	"github.com/katbyte/deadcode-golangci/version"
)

func main() {
	// singlechecker owns the CLI, so handle `deadcode-golangci version` before it takes over
	if len(os.Args) > 1 && os.Args[1] == "version" {
		v := version.Version
		if v == "" {
			v = "dev"
		}
		if version.GitCommit != "" {
			v += " (" + version.GitCommit + ")"
		}
		fmt.Println("deadcode-golangci " + v)
		return
	}

	singlechecker.Main(deadcode.Analyzer)
}
