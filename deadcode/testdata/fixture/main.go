package main

import "fixture/lib"

func main() {
	used()
	lib.Used()
	var s speaker = thing{}
	s.speak()
	_ = container{}
	_ = list[int]{}
	_ = groupLive{}
	_ = cat{}
	_ = gadget{}
}

func used() {}

// unusedTopLevel is never called and should be reported dead.
func unusedTopLevel() { _ = deadOnlyType{} }

// deadChainA and deadChainB call each other, so each has a caller — but the
// cycle is unreachable from main, which only whole-program analysis can see.
func deadChainA() { deadChainB() }

func deadChainB() { deadChainA() }

type speaker interface{ speak() }

type thing struct{}

// speak is only ever called dynamically through the speaker interface; RTA
// must keep it live.
func (thing) speak() {}

// unusedMethod is never called, but thing is converted to an interface so RTA
// conservatively keeps all its methods (reflection-callable) — not reported,
// matching cmd/deadcode.
func (thing) unusedMethod() {}

type widget struct{}

// deadMethod is never called and widget never escapes to an interface, so it
// is reported dead.
func (widget) deadMethod() {}

type marker interface{ isMarker() }

// isMarker is a marker method: dead, but deliberately not reported.
func (thing) isMarker() {}

type meower interface{ meow() }

type cat struct{}

// meow is called by nothing, but main uses cat, so the check below stays and meow is kept for it (deleting it would break the check).
func (cat) meow() { _ = kitten{} }

// purr is dead: the meower assertion only requires meow, so cat's other
// methods stay reportable (deleting purr cannot break the assertion). It has a
// body so the marker-method exemption does not apply.
func (cat) purr() { println("purr") }

var _ meower = cat{}

type gadget struct{}

// deadHelper is dead: main uses gadget so the check below stays, but any asks for no methods, so nothing is kept for it.
func (gadget) deadHelper() {}

var _ any = gadget{}

// kitten is used only by cat.meow, which is itself kept only for cat's check, so kitten's check is found to be needed on the second look.
type kitten struct{}

func (kitten) meow() {}

var _ meower = kitten{}

// stray is used only by its own check, which is not a use: the check, the method it asks for and (with types) stray itself are all dead.
type stray struct{}

// meow has a body so the marker-method exemption does not apply.
func (stray) meow() { println("stray") }

// this check is dead along with stray, and its fix deletes this comment too.
var _ meower = stray{}

// strayPtr is the same again with the check written against a pointer.
type strayPtr struct{}

func (*strayPtr) meow() { println("strayPtr") }

var (
	_       meower = (*strayPtr)(nil)
	liveVar        = 1 // keeps the group, so only the check's own line is deleted
)

// container is used by main; embedded is referenced only as its embedded field,
// which must count as a use (types option).
type container struct{ embedded }

type embedded struct{}

// list is used by main as list[int]; the generic declaration must be live.
type list[T any] struct{ items []T }

// unusedGeneric is never instantiated: dead type.
type unusedGeneric[T any] struct{ item T }

// unusedStruct is referenced by nothing; unusedInner only by unusedStruct, so both
// are dead and reported in the same pass (type liveness cascades).
type unusedStruct struct{ inner unusedInner }

type unusedInner struct{}

// deadOnlyType is referenced only by the dead unusedTopLevel: dead type.
type deadOnlyType struct{}

// deadAlias is an unused alias: dead type.
type deadAlias = int

// groupDeadA and groupDeadB are both dead, so the fix on groupDeadA deletes the
// whole group and groupDeadB carries no fix.
type (
	groupDeadA struct{}
	groupDeadB struct{}
)

// groupLive is used by main; groupDeadC is dead, so its fix deletes just its spec.
type (
	groupLive struct{}
	// groupDeadC has a doc comment the fix must delete too.
	groupDeadC struct{} // and a line comment
)

// keptHelper is called by nothing, but the comment on its line keeps it, and a kept function counts as used: keptCallee stays for it.
func keptHelper() { keptCallee() } //nolint:deadcode // kept on purpose

func keptCallee() {}

// keptByDoc is kept by a comment in its doc instead.
//
//nolint:deadcode // kept on purpose
func keptByDoc() {}

// keptAlias is kept by a comment that also names another linter; keptField is used only by keptStruct, which is kept, so it stays too.
type (
	keptAlias  = int                     //nolint:staticcheck,deadcode // kept on purpose
	keptStruct struct{ field keptField } //nolint:deadcode // kept on purpose
	keptField  struct{}
)

// keptCheck is used only by its own check, but the comment keeps the check, so the method it asks for stays.
type keptCheck struct{}

func (keptCheck) meow() { println("keptCheck") }

var _ meower = keptCheck{} //nolint:deadcode // kept on purpose
