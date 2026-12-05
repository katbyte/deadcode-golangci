package main

import "testing"

// TestOrphan is all this file holds and covers only dead code, so under treat-functions-as-used with empty-files a fix run deletes the
// whole file.
func TestOrphan(t *testing.T) { staleHelper() }
