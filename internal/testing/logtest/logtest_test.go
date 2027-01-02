package logtest

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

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

	// logFromSiblingLiteral is a function literal of TestCapture, as the subtests' are, so that the literal it starts with
	// go in a range-over-func loop logs from a frame named after TestCapture that belongs to no subtest
	logFromSiblingLiteral := func(t *testing.T) {
		t.Helper()
		done := make(chan struct{})
		for range slices.Values([]int{0}) {
			go func() {
				log.Infoln(log.Global, "elsewhere")
				close(done)
			}()
		}
		waitForLiteral(t, done)
	}

	t.Run("keeps a literal its caller starts with go in a range-over-func loop", func(t *testing.T) {
		logged := Capture(t)
		done := make(chan struct{})
		for range slices.Values([]int{0}) {
			go func() {
				log.Infoln(log.Global, "started with go")
				close(done)
			}()
		}
		waitForLiteral(t, done)
		logFromSiblingLiteral(t)
		assertStartedWithGo(t, logged)
	})

	t.Run("keeps a literal a named caller starts with go in a range-over-func loop", func(t *testing.T) {
		captureFromRange(t, logFromSiblingLiteral)
	})

	t.Run("keeps a literal a pointer method caller starts with go in a range-over-func loop", func(t *testing.T) {
		new(methodCaller).captureFromRange(t, logFromSiblingLiteral)
	})

	t.Run("keeps a literal a value method caller starts with go in a range-over-func loop", func(t *testing.T) {
		valueMethodCaller{}.captureFromRange(t, logFromSiblingLiteral)
	})

	t.Run("keeps a literal its caller starts with go in its second range-over-func loop", func(t *testing.T) {
		logged := Capture(t)
		for range slices.Values([]int{0}) {
			logFromSiblingLiteral(t)
		}
		done := make(chan struct{})
		for range slices.Values([]int{0}) {
			go func() {
				log.Infoln(log.Global, "started with go")
				close(done)
			}()
		}
		waitForLiteral(t, done)
		assertStartedWithGo(t, logged)
	})

	t.Run("drops a subtest run as a named function", func(t *testing.T) {
		logged := Capture(t)
		t.Run("named function", logInSubtest)
		log.Infoln(log.Global, "own")
		assert.Equal(t, []Line{{Header: "[INFO]", SubLogger: "LOG", Message: "own"}}, logged(), "Capture should keep its caller's line and drop the named subtest's")
	})

	t.Run("keeps a named caller's lines around other goroutines' lines", captureFromNamedFunction)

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

// TestCaptureText is not parallel, as it captures the process-wide logger
func TestCaptureText(t *testing.T) {
	t.Run("keeps the lines whose message contains the text", func(t *testing.T) {
		logged := CaptureText(t, "Captured ")
		assert.Empty(t, logged(), "CaptureText should return nothing before a line is logged")
		log.Warnf(log.ExchangeSys, "%s warning", "Captured")
		log.Infoln(log.ExchangeSys, "another message")
		log.Infoln(log.ExchangeSys, "captured in another case")
		log.Infoln(log.ExchangeSys, "Captured: without the space")
		log.Errorln(log.WebsocketMgr, errors.New("error Captured midway"))
		for range 2 {
			log.Infoln(log.ExchangeSys, " Captured 50%% ")
		}
		log.Infoln(log.ExchangeSys, "Captur", "ed over\ntwo lines")
		assert.Equal(t, []Line{
			{Header: "[WARN]", SubLogger: "EXCHANGE", Message: "Captured warning"},
			{Header: "[ERROR]", SubLogger: "WEBSOCKET", Message: "error Captured midway"},
			{Header: "[INFO]", SubLogger: "EXCHANGE", Message: " Captured 50%% "},
			{Header: "[INFO]", SubLogger: "EXCHANGE", Message: " Captured 50%% "},
			{Header: "[INFO]", SubLogger: "EXCHANGE", Message: "Captured over\ntwo lines"},
		}, logged(), "CaptureText should return each line whose message contains the text as it was logged")
	})

	t.Run("keeps every line for an empty text", func(t *testing.T) {
		logged := CaptureText(t, "")
		log.Infoln(log.Global, "first")
		log.Infoln(log.Global)
		assert.Equal(t, []Line{
			{Header: "[INFO]", SubLogger: "LOG", Message: "first"},
			{Header: "[INFO]", SubLogger: "LOG"},
		}, logged(), "CaptureText should keep each line, as every message contains no text")
	})

	for part, text := range map[string]string{"header": "ERROR", "sublogger": "WEBSOCKET"} {
		t.Run("does not look for the text in the "+part, func(t *testing.T) {
			logged := CaptureText(t, text)
			log.Errorln(log.WebsocketMgr, "message")
			assert.Empty(t, logged(), "CaptureText should drop a line whose message is without the text")
		})
	}

	t.Run("keeps every goroutine's lines", func(t *testing.T) {
		logged := CaptureText(t, "elsewhere")
		var wg sync.WaitGroup
		want := make([]Line, 64)
		for i := range want {
			want[i] = Line{Header: "[INFO]", SubLogger: "LOG", Message: fmt.Sprintf("elsewhere %d", i)}
			wg.Add(1)
			go logNumberElsewhere(&wg, i)
		}
		assert.LessOrEqual(t, len(logged()), len(want), "CaptureText should return the lines so far while others are being logged")
		wg.Wait()
		assert.ElementsMatch(t, want, logged(), "CaptureText should keep each line logged at the same time once")
	})
}

// TestCaptureLines is not parallel, as it captures the process-wide logger
func TestCaptureLines(t *testing.T) {
	var asked, formatted int
	logged := captureLines(t, func() bool {
		asked++
		return asked > 1
	}, "kept")
	log.Infoln(log.Global, "kept", stringer(func() string {
		assert.Fail(t, "a line keep refuses should not be formatted")
		return ""
	}))
	log.Warnf(log.Global, "kept %d", 2)
	log.Infoln(log.Global, "dropped", 3)
	log.Infoln(log.Global, "kept", stringer(func() string {
		formatted++
		return " and formatted"
	}))
	// The logger's worker would format a line that the hook lets through, so wait for it
	require.NoError(t, log.CloseLogger(), "CloseLogger must not error")
	assert.Equal(t, 4, asked, "captureLines should ask keep about each line")
	assert.Equal(t, 1, formatted, "captureLines should format a line once")
	assert.Equal(t, []Line{
		{Header: "[WARN]", SubLogger: "LOG", Message: "kept 2"},
		{Header: "[INFO]", SubLogger: "LOG", Message: "kept and formatted"},
	}, logged(), "captureLines should return the lines keep accepts whose message contains the text")
}

// TestCaptureFromTopLevelTest is not parallel, as it captures the process-wide logger. It runs the case of TestCapture's
// captureFromNamedFunction subtest as a top-level test, as the tests that use Capture call it in their top-level test
// function with that test's T
func TestCaptureFromTopLevelTest(t *testing.T) {
	logAroundWorkers(t, Capture(t))
}

// stringer is part of a line that tells when it is formatted
type stringer func() string

func (s stringer) String() string { return s() }

// logElsewhere gives the capture test a named function to start with go, so that its log call has no matching frame
// of the test, like the sync workers that other tests leave running
func logElsewhere(done chan<- struct{}) {
	log.Infoln(log.Global, "elsewhere")
	close(done)
}

// logNumberElsewhere is logElsewhere with a line for each goroutine, so that one lost or kept twice shows
func logNumberElsewhere(wg *sync.WaitGroup, n int) {
	defer wg.Done()
	log.Infof(log.Global, "elsewhere %d", n)
}

// logInSubtest gives the capture test a subtest that is a named function rather than one of its function literals, so
// that the subtest's goroutine has no frame named after the capturing test
func logInSubtest(*testing.T) {
	log.Infoln(log.Global, "named subtest")
}

// captureWorker gives the capture test's other goroutines a pointer method on their stacks, like the sync workers that
// other tests leave running
type captureWorker struct{}

// run recurses depth times and then waits for stop, logging its shutdown from a deferred function literal as the sync
// workers do
func (w *captureWorker) run(depth int, stop <-chan struct{}, done chan<- struct{}) {
	if depth > 0 {
		w.run(depth-1, stop, done)
		return
	}
	shutdown := func() {
		log.Infoln(log.Global, "elsewhere")
		close(done)
	}
	defer shutdown()
	<-stop
}

// stopWorker starts a captureWorker depth calls deep and stops it, so that the capture test can place the worker's
// shutdown line among its own
func stopWorker(t *testing.T, depth int) {
	t.Helper()
	stop, done := make(chan struct{}), make(chan struct{})
	go new(captureWorker).run(depth, stop, done)
	close(stop)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "captureWorker must log its shutdown within 5 seconds")
	}
}

// captureFromNamedFunction gives Capture a caller that is a named function, as the tests that use it are
func captureFromNamedFunction(t *testing.T) {
	logAroundWorkers(t, Capture(t))
}

// captureFromRange runs the range-over-func literal case from a named caller, as the tests outside logtest call
// Capture, with the loop and its go statement in the caller, as they give the literal's frame its name. It logs the
// sibling literal's line first, where the literal subtest logs it last, so that each order starts on a fresh capture,
// and starts its own literal from one called in the loop, so that the literal's frame continues the loop body's name
// past one literal: captureFromRange-range1.1.1, or captureFromRange-range1.func1.1 when the loop body is inlined, which
// renames the literal called in it, where the subtest's is TestCapture.funcN-range1.1
func captureFromRange(t *testing.T, logElsewhere func(*testing.T)) {
	t.Helper()
	logged := Capture(t)
	logElsewhere(t)
	done := make(chan struct{})
	for range slices.Values([]int{0}) {
		func() {
			go func() {
				log.Infoln(log.Global, "started with go")
				close(done)
			}()
		}()
	}
	waitForLiteral(t, done)
	assertStartedWithGo(t, logged)
}

// methodCaller gives the range-over-func literal case a pointer method as Capture's caller, whose name holds its
// receiver's type, (*methodCaller), where a function's does not
type methodCaller struct{}

func (*methodCaller) captureFromRange(t *testing.T, logElsewhere func(*testing.T)) {
	t.Helper()
	logged := Capture(t)
	logElsewhere(t)
	done := make(chan struct{})
	for range slices.Values([]int{0}) {
		go func() {
			log.Infoln(log.Global, "started with go")
			close(done)
		}()
	}
	waitForLiteral(t, done)
	assertStartedWithGo(t, logged)
}

// valueMethodCaller gives the range-over-func literal case a method with a value receiver as Capture's caller, whose
// name holds its receiver's type without the parentheses and star of a pointer method's
type valueMethodCaller struct{}

func (valueMethodCaller) captureFromRange(t *testing.T, logElsewhere func(*testing.T)) {
	t.Helper()
	logged := Capture(t)
	logElsewhere(t)
	done := make(chan struct{})
	for range slices.Values([]int{0}) {
		go func() {
			log.Infoln(log.Global, "started with go")
			close(done)
		}()
	}
	waitForLiteral(t, done)
	assertStartedWithGo(t, logged)
}

func waitForLiteral(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the literal must log within 5 seconds")
	}
}

func assertStartedWithGo(t *testing.T, logged func() []Line) {
	t.Helper()
	assert.Equal(t, []Line{{Header: "[INFO]", SubLogger: "LOG", Message: "started with go"}}, logged(), "Capture should keep the line of a literal its caller starts with go in a range-over-func loop and drop the other literal's")
}

// logAroundWorkers stops one worker before Capture's caller logs and one on each side of a read of the lines, as the
// sync workers that other tests leave running can log at any point of the engine tests that use Capture, which read a
// baseline before each check. The first worker's stack is shallow, as the sync workers' are, and the others' go beyond
// running's first read
func logAroundWorkers(t *testing.T, logged func() []Line) {
	t.Helper()
	stopWorker(t, 0)
	log.Infoln(log.Global, "before")
	stopWorker(t, 1000)
	require.Equal(t, []Line{{Header: "[INFO]", SubLogger: "LOG", Message: "before"}}, logged(), "Capture must keep its caller's first line and drop the first two workers'")
	stopWorker(t, 1000)
	log.Infoln(log.Global, "after")
	assert.Equal(t, []Line{
		{Header: "[INFO]", SubLogger: "LOG", Message: "before"},
		{Header: "[INFO]", SubLogger: "LOG", Message: "after"},
	}, logged(), "Capture should keep its caller's lines and drop every worker's")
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

func TestBelongsTo(t *testing.T) {
	t.Parallel()
	const function = "example.com/owner.TestOwner"
	for _, tc := range []struct {
		name    string
		owner   string
		frame   string
		belongs bool
	}{
		{name: "the function itself", frame: function, belongs: true},
		{name: "function literal", frame: function + ".func1", belongs: true},
		{name: "range-over-func loop body", frame: function + "-range1", belongs: true},
		{name: "function literal in a range-over-func loop", frame: function + "-range1.1", belongs: true},
		{name: "second range-over-func loop body", frame: function + "-range2", belongs: true},
		{name: "tenth range-over-func loop body", frame: function + "-range10", belongs: true},
		{name: "range-over-func loop body nested in another", frame: function + "-range1-range1", belongs: true},
		{name: "range-over-func loop body in a function literal", frame: function + ".func1-range1", belongs: true},
		{name: "range-over-func loop body in a function literal in a range-over-func loop", frame: function + "-range1.1-range1", belongs: true},
		{name: "another function", frame: "example.com/owner.TestOther"},
		{name: "frame without a name", frame: ""},
		{name: "literal's suffix without a function name", frame: ".func1"},
		{name: "name in another letter case", frame: "example.com/owner.testOwner"},
		{name: "name continued by an underscore", frame: function + "_worker"},
		{name: "name continued by func without a dot", frame: function + "func1"},
		{name: "name continued by range without a hyphen", frame: function + "range1"},
		{name: "name continued by range in another letter case", frame: function + "-Range1"},
		{name: "prefix without a dot boundary", frame: function + "s"},
		{name: "tenth function literal with the first as the owner", owner: function + ".func1", frame: function + ".func10"},
		{name: "name continued by a dot and a package path", frame: function + ".x/child.report"},
		{name: "name continued by a dot and a nested package path", frame: function + ".x/child/grandchild.report"},
		{name: "name continued by two dotted segments and a package path", frame: function + ".x.y/child.report"},
		{name: "name continued by -range and a package path", frame: function + "-ranger/child.report"},
		{name: "function literal's name continued by a package path", frame: function + ".func1/child.report"},
		{name: "function literal's name continued by a package path and a function literal in it", frame: function + ".func1/child.report.func1"},
		{name: "range-over-func loop body's name continued by a package path", frame: function + "-range1/child.report"},
		{name: "range-over-func loop body's name continued by a package path and a loop body in it", frame: function + "-range1/child.report-range1"},
		{name: "name continued by another hyphen", frame: function + "-worker"},
		{name: "name inside a longer package path", frame: "example.com/vendor/" + function},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owner := cmp.Or(tc.owner, function)
			assert.Equalf(t, tc.belongs, belongsTo(tc.frame, owner), "belongsTo should report %t for a frame named %s and the function %s", tc.belongs, tc.frame, owner)
		})
	}
}
