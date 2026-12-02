package logtest

import (
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"
	_ "unsafe" // for go:linkname

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// TestCapture is not parallel, as it captures the process-wide logger
func TestCapture(t *testing.T) {
	t.Cleanup(func() {
		log.SetCustomLogHook(nil)
		assert.NoError(t, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
	})

	t.Run("captures each line", func(t *testing.T) {
		logged := Capture(t)
		log.Infof(log.Global, "first %d", 1)
		log.Warnln(log.Global, "second")
		assert.Equal(t, []Line{
			{Header: "[INFO]", SubLogger: "LOG", Message: "first 1"},
			{Header: "[WARN]", SubLogger: "LOG", Message: "second"},
		}, logged(), "Capture should return each line logged during the test")
	})

	t.Run("keeps a subtest written as a literal in its caller", func(t *testing.T) {
		logged := Capture(t)
		t.Run("literal", func(*testing.T) {
			log.Infoln(log.Global, "subtest")
		})
		log.Infoln(log.Global, "own")
		assert.Equal(t, []Line{
			{Header: "[INFO]", SubLogger: "LOG", Message: "subtest"},
			{Header: "[INFO]", SubLogger: "LOG", Message: "own"},
		}, logged(), "Capture should keep the line of a subtest declared in its caller")
	})

	t.Run("drops another goroutine's lines", func(t *testing.T) {
		logged := Capture(t)
		done := make(chan struct{})
		go logElsewhere(done)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "logElsewhere must log within 5 seconds")
		}
		log.Infoln(log.Global, "own")
		assert.Equal(t, []Line{{Header: "[INFO]", SubLogger: "LOG", Message: "own"}}, logged(), "Capture should keep its caller's line and drop the other goroutine's")
	})

	t.Run("drops a subtest run as a named function", func(t *testing.T) {
		logged := Capture(t)
		t.Run("named function", logInSubtest)
		log.Infoln(log.Global, "own")
		assert.Equal(t, []Line{{Header: "[INFO]", SubLogger: "LOG", Message: "own"}}, logged(), "Capture should keep its caller's line and drop the named subtest's")
	})

	t.Run("returns a copy of the lines", func(t *testing.T) {
		logged := Capture(t)
		log.Infoln(log.Global, "first")
		lines := logged()
		require.Len(t, lines, 1, "Capture must return the line logged")
		lines[0].Message = "changed"
		assert.Equal(t, "first", logged()[0].Message, "Capture should not share its lines with the caller")
	})

	// Each check below is registered before Capture's own cleanup, so it runs after it
	t.Run("removes its hook when the test ends", func(t *testing.T) {
		var logged func() []Line
		t.Cleanup(func() {
			require.NotNil(t, logged, "Capture must return its lines")
			require.NoError(t, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
			log.Infoln(log.Global, "after the test")
			assert.Empty(t, logged(), "Capture should stop capturing when the test ends")
		})
		logged = Capture(t)
	})

	t.Run("disables logging when the test ends", func(t *testing.T) {
		t.Cleanup(func() {
			var hooked bool
			log.SetCustomLogHook(func(string, string, ...any) bool {
				hooked = true
				return true
			})
			log.Infoln(log.Global, "after the test")
			assert.False(t, hooked, "Capture should leave logging disabled when the test ends")
		})
		Capture(t)
	})
}

// logElsewhere gives the capture test a named function to start with go, so that its log call has no matching frame
// of the test, like the sync workers that other tests leave running
func logElsewhere(done chan<- struct{}) {
	log.Infoln(log.Global, "elsewhere")
	close(done)
}

// logInSubtest gives the capture test a subtest that is a named function rather than one of its function literals, so
// that the subtest's goroutine has no frame named after the capturing test
func logInSubtest(*testing.T) {
	log.Infoln(log.Global, "named subtest")
}

func TestRunning(t *testing.T) {
	t.Parallel()
	self := runtime.FuncForPC(reflect.ValueOf(TestRunning).Pointer()).Name()

	t.Run("the function itself", func(t *testing.T) {
		t.Parallel()
		pc, _, _, ok := runtime.Caller(0)
		require.True(t, ok, "Caller must find this function")
		assert.True(t, running(runtime.FuncForPC(pc).Name()), "running should find the function its goroutine is running")
	})

	t.Run("closure", func(t *testing.T) {
		t.Parallel()
		assert.True(t, running(self), "running should find the function from one of its closures")
	})

	t.Run("prefix without a dot boundary", func(t *testing.T) {
		t.Parallel()
		assert.False(t, running(self[:len(self)-1]), "running should not match a prefix that ends inside the function's name")
	})

	for _, tc := range []struct {
		name    string
		report  func(string, chan<- bool)
		matches bool
	}{
		{name: "lookalike range-over-func literal", report: reportAsRangeLiteral, matches: true},
		{name: "lookalike name continued by a dot and a package path", report: reportAsDotPath},
		{name: "lookalike name continued by -range and a package path", report: reportAsRangePath},
		{name: "lookalike name continued by another hyphen", report: reportAsHyphen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			found := make(chan bool, 1)
			go tc.report(lookalikeOwner, found)
			select {
			case f := <-found:
				assert.Equalf(t, tc.matches, f, "running should report %t for a frame named %s", tc.matches, runtime.FuncForPC(reflect.ValueOf(tc.report).Pointer()).Name())
			case <-time.After(5 * time.Second):
				require.FailNow(t, "the lookalike must report within 5 seconds")
			}
		})
	}

	for name := range slices.Values([]string{"closure in a range-over-func loop"}) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.True(t, running(self), "running should find the function from a closure declared in one of its range-over-func loops")
			assert.False(t, running(self[:len(self)-1]), "running should not match a prefix that ends inside the function's name from a closure in a range-over-func loop")
		})
	}

	t.Run("deep stack", func(t *testing.T) {
		t.Parallel()
		assert.True(t, runningBelow(self, 1000), "running should find the function's closure deep in the stack")
	})

	t.Run("another goroutine", func(t *testing.T) {
		t.Parallel()
		found := make(chan bool, 1)
		go reportRunning(self, found)
		select {
		case f := <-found:
			assert.False(t, f, "running should not match a goroutine that runs neither the function nor its closures")
		case <-time.After(5 * time.Second):
			require.FailNow(t, "reportRunning must report within 5 seconds")
		}
	})
}

// reportRunning gives the "another goroutine" case a named function to start with go, so that running sees a stack
// without TestRunning or its subtest closures
func reportRunning(function string, found chan<- bool) {
	found <- running(function)
}

// runningBelow recurses depth times before calling running, so that the "deep stack" case can put its subtest closure
// beyond running's first read of the stack
func runningBelow(function string, depth int) bool {
	if depth == 0 {
		return running(function)
	}
	return runningBelow(function, depth-1)
}

// lookalikeOwner is the function name that go:linkname names the reporters below after, so that TestRunning can give
// running frames whose names continue a function's name with a package path or with a hyphen other than "-range",
// which no function in this module has
const lookalikeOwner = "example.com/owner.TestOwner"

//go:linkname reportAsRangeLiteral example.com/owner.TestOwner-range1.func1
func reportAsRangeLiteral(function string, found chan<- bool) {
	found <- running(function)
}

//go:linkname reportAsDotPath example.com/owner.TestOwner.x/child.report
func reportAsDotPath(function string, found chan<- bool) {
	found <- running(function)
}

//go:linkname reportAsRangePath example.com/owner.TestOwner-ranger/child.report
func reportAsRangePath(function string, found chan<- bool) {
	found <- running(function)
}

//go:linkname reportAsHyphen example.com/owner.TestOwner-worker
func reportAsHyphen(function string, found chan<- bool) {
	found <- running(function)
}
