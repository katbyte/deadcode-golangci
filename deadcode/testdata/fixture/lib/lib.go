package lib

// Result is referenced only by Used's signature, which keeps it live.
type Result struct{}

func Used() Result { return Result{} }

// Unused is exported but unreachable from the main package.
func Unused() {}

// Exported is exported but referenced by nothing in the program: dead type.
type Exported struct{}
