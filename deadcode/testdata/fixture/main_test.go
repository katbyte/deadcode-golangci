package main

import "testing"

func init() { initOnlyHelper() }

func TestAccFixture_basic(t *testing.T) { acceptanceHelper() }

// TestUnitHelper covers only dead code, so under treat-functions-as-used it is removed along with it.
func TestUnitHelper(t *testing.T) { unitOnlyHelper(); _ = unitOnlyType{} }

// TestUsed tests live code, so it is kept, along with the scaffold it needs.
func TestUsed(t *testing.T) { used(); scaffold() }

// TestKept covers keptCallee, which is used only by a function a nolint comment keeps: that counts, so the test stays.
func TestKept(t *testing.T) { keptCallee() }

// TestNothing touches no code outside the test files, so there is nothing to remove it with and it is kept.
func TestNothing(t *testing.T) { keptTestHelper() }

func keptTestHelper() {}

// deadTestHelper has no callers at all: under treat-functions-as-used, dead code in a test file is reported like any other.
func deadTestHelper() {}

// testFileType is unreferenced: with types, it is reported even though it is in a test file.
type testFileType struct{}
