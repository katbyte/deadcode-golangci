package main

// acceptanceHelper is called only by TestAccFixture_basic: dead by default, live when
// treat-functions-as-used roots ^TestAcc.
func acceptanceHelper() {}

// unitOnlyHelper is called only by the TestUnitHelper unit test, which tests nothing else: dead by default, and under treat-functions-as-used
// ^TestAcc it is dead together with that test. Live only with test: true.
func unitOnlyHelper() {}

// scaffold is called only by the TestUsed unit test, which also tests live code: dead by default, but under treat-functions-as-used the test
// is kept and scaffold is kept for it.
func scaffold() {}

// initOnlyHelper is called only from main_test.go's init: a rooted test function implies
// its package was initialised, so treat-functions-as-used must keep this live (the VCR
// environment-setup pattern).
func initOnlyHelper() {}

// unitOnlyType is used only by the TestUnitHelper unit test: like unitOnlyHelper it is dead by default, and under treat-functions-as-used
// it is dead together with that test.
type unitOnlyType struct{}
