package testjson

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"gotest.tools/v3/assert"
	"gotest.tools/v3/golden"
)

func TestExecution_Add_PackageCoverage(t *testing.T) {
	exec := newExecution()
	exec.add(TestEvent{
		Package: "mytestpkg",
		Action:  ActionOutput,
		Output:  "coverage: 33.1% of statements\n",
	})

	pkg := exec.Package("mytestpkg")
	expected := &Package{
		coverage: "coverage: 33.1% of statements",
		output: map[int][]string{
			0: {"coverage: 33.1% of statements\n"},
		},
		running: map[string]TestCase{},
	}
	assert.DeepEqual(t, pkg, expected, cmpPackage)
}

var cmpPackage = cmp.Options{
	cmp.AllowUnexported(Package{}),
	cmpopts.EquateEmpty(),
}

func TestScanTestOutput_MinimalConfig(t *testing.T) {
	in := bytes.NewReader(golden.Get(t, "input/go-test-json.out"))
	exec, err := ScanTestOutput(ScanConfig{Stdout: in})
	assert.NilError(t, err)
	// a weak check to show that all the stdout was scanned
	assert.Equal(t, exec.Total(), 59)
}

func TestScanTestOutput_CallsStopOnError(t *testing.T) {
	var called bool
	stop := func() {
		called = true
	}
	cfg := ScanConfig{
		Stdout:  bytes.NewReader(golden.Get(t, "input/go-test-json.out")),
		Handler: &handlerFails{},
		Stop:    stop,
	}
	_, err := ScanTestOutput(cfg)
	assert.Error(t, err, "something failed")
	assert.Assert(t, called)
}

type handlerFails struct {
	count int
}

func (s *handlerFails) Event(_ TestEvent, _ *Execution) error {
	if s.count > 1 {
		return fmt.Errorf("something failed")
	}
	s.count++
	return nil
}

func (s *handlerFails) Err(_ string) error {
	return nil
}

func TestParseEvent(t *testing.T) {
	//nolint:lll
	raw := `{"Time":"2018-03-22T22:33:35.168308334Z","Action":"output","Package":"example.com/good","Test": "TestOk","Output":"PASS\n"}`
	event, err := parseEvent([]byte(raw))
	assert.NilError(t, err)
	expected := TestEvent{
		Time:    time.Date(2018, 3, 22, 22, 33, 35, 168308334, time.UTC),
		Action:  "output",
		Package: "example.com/good",
		Test:    "TestOk",
		Output:  "PASS\n",
		raw:     []byte(raw),
	}
	cmpTestEvent := cmp.AllowUnexported(TestEvent{})
	assert.DeepEqual(t, event, expected, cmpTestEvent)
}

func TestPackage_AddEvent(t *testing.T) {
	type testCase struct {
		name     string
		event    string
		expected Package
	}

	run := func(t *testing.T, tc testCase) {
		te, err := parseEvent([]byte(tc.event))
		assert.NilError(t, err)

		p := newPackage()
		p.addEvent(te)
		assert.DeepEqual(t, p, &tc.expected, cmpPackage)
	}

	var testCases = []testCase{
		{
			name:  "coverage with -cover",
			event: `{"Action":"output","Package":"gotest.tools/testing","Output":"coverage: 4.2% of statements\n"}`,
			expected: Package{
				coverage: "coverage: 4.2% of statements",
				output:   pkgOutput(0, "coverage: 4.2% of statements\n"),
			},
		},
		{
			name:  "coverage with -coverpkg",
			event: `{"Action":"output","Package":"gotest.tools/testing","Output":"coverage: 7.5% of statements in ./testing\n"}`,
			expected: Package{
				coverage: "coverage: 7.5% of statements in ./testing",
				output:   pkgOutput(0, "coverage: 7.5% of statements in ./testing\n"),
			},
		},
		{
			name:     "package failed",
			event:    `{"Action":"fail","Package":"gotest.tools/testing","Elapsed":0.012}`,
			expected: Package{action: ActionFail, elapsed: 12 * time.Millisecond},
		},
		{
			name:  "package is cached",
			event: `{"Action":"output","Package":"gotest.tools/testing","Output":"ok  \tgotest.tools/testing\t(cached)\n"}`,
			expected: Package{
				cached: true,
				output: pkgOutput(0, "ok  \tgotest.tools/testing\t(cached)\n"),
			},
		},
		{
			name:     "package pass",
			event:    `{"Action":"pass","Package":"gotest.tools/testing","Elapsed":0.012}`,
			expected: Package{action: ActionPass, elapsed: 12 * time.Millisecond},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			run(t, tc)
		})
	}
}

func pkgOutput(id int, line string) map[int][]string {
	return map[int][]string{id: {line}}
}

func TestScanTestOutput_WithMissingEvents(t *testing.T) {
	source := golden.Get(t, "go-test-json-missing-test-events.out")
	handler := &captureHandler{}
	cfg := ScanConfig{
		Stdout:  bytes.NewReader(source),
		Handler: handler,
	}
	_, err := ScanTestOutput(cfg)
	assert.NilError(t, err)

	var cmpTestEventShallow = cmp.Options{
		cmp.Comparer(func(x, y TestEvent) bool {
			return x.Test == y.Test && x.Action == y.Action && x.Elapsed == y.Elapsed
		}),
		cmpopts.SortSlices(func(x, y TestEvent) bool {
			return x.Test < y.Test
		}),
	}

	// the package end event should come immediately before the artificial events
	expected := []TestEvent{
		{Action: ActionPass},
		{Action: ActionFail, Test: "TestMissing", Elapsed: -1},
		{Action: ActionFail, Test: "TestMissing/a", Elapsed: -1},
		{Action: ActionFail, Test: "TestMissingEvent", Elapsed: -1},
		{Action: ActionFail, Test: "TestFailed/a", Elapsed: -1},
		{Action: ActionFail, Test: "TestFailed/a/sub", Elapsed: -1},
	}
	assert.Assert(t, len(handler.events) > len(expected))
	start := len(handler.events) - len(expected)
	assert.DeepEqual(t, expected, handler.events[start:], cmpTestEventShallow)
}

func TestScanTestOutput_WithInterruptedRun(t *testing.T) {
	// Simulates a test run that ended before all tests reported a result
	// (ex: the process was interrupted, or killed, before 'go test'
	// completed). The "partial" and "panicked" packages never reported a
	// result, and TestRunning never reported a terminal event.
	source := `{"Package":"example.com/done","Action":"run"}
{"Package":"example.com/done","Test":"TestPassed","Action":"run"}
{"Package":"example.com/done","Test":"TestPassed","Action":"pass","Elapsed":0.1}
{"Package":"example.com/done","Action":"pass","Elapsed":0.1}
{"Package":"example.com/concluded","Action":"run"}
{"Package":"example.com/concluded","Test":"TestMissing","Action":"run"}
{"Package":"example.com/concluded","Action":"fail","Elapsed":0.2}
{"Package":"example.com/panicked","Action":"run"}
{"Package":"example.com/panicked","Test":"TestTimeout","Action":"run"}
{"Package":"example.com/panicked","Test":"TestTimeout","Action":"output","Output":"panic: test timed out\n"}
{"Package":"example.com/partial","Action":"run"}
{"Package":"example.com/partial","Test":"TestFailed","Action":"run"}
{"Package":"example.com/partial","Test":"TestFailed","Action":"fail","Elapsed":0.3}
{"Package":"example.com/partial","Test":"TestRunning","Action":"run"}
{"Package":"example.com/partial","Test":"TestRunning","Action":"output","Output":"some diagnostic output\n"}
`
	handler := &captureHandler{}
	exec, err := ScanTestOutput(ScanConfig{
		Stdout:  strings.NewReader(source),
		Handler: handler,
	})
	assert.NilError(t, err)

	// results received before the interruption are preserved
	done := exec.Package("example.com/done")
	assert.Equal(t, len(done.Passed), 1)
	assert.Equal(t, done.Passed[0].Test.Name(), "TestPassed")

	partial := exec.Package("example.com/partial")
	assert.Equal(t, len(partial.Failed), 1)
	assert.Equal(t, partial.Failed[0].Test.Name(), "TestFailed")

	// a test in a package that reported a fail result is still considered
	// failed, to mitigate 'go test' not sending fail events in some cases
	concluded := exec.Package("example.com/concluded")
	assert.Equal(t, len(concluded.Failed), 1)
	assert.Equal(t, concluded.Failed[0].Test.Name(), "TestMissing")
	assert.Equal(t, len(concluded.Unfinished), 0)

	// a test in a package with panic output is still considered failed, even
	// though the package never reported a result
	panicked := exec.Package("example.com/panicked")
	assert.Equal(t, len(panicked.Failed), 1)
	assert.Equal(t, panicked.Failed[0].Test.Name(), "TestTimeout")
	assert.Equal(t, len(panicked.Unfinished), 0)

	// a test in a package that never reported a result is unfinished, not
	// failed, and its output is retained
	assert.Equal(t, len(partial.Unfinished), 1)
	tc := partial.Unfinished[0]
	assert.Equal(t, tc.Test.Name(), "TestRunning")
	assert.Equal(t, tc.Elapsed, neverFinished)
	assert.DeepEqual(t, partial.OutputLines(tc),
		[]string{"some diagnostic output\n"})

	unfinished := exec.Unfinished()
	assert.Equal(t, len(unfinished), 1)
	assert.Equal(t, unfinished[0].Test.Name(), "TestRunning")

	// no artificial events are emitted for unfinished tests
	for _, event := range handler.events {
		assert.Assert(t, event.Test != "TestRunning" || event.Action == ActionRun || event.Action == ActionOutput,
			"unexpected event for unfinished test: %+v", event)
	}
}

func TestScanTestOutput_InterruptedPackageFailure(t *testing.T) {
	// Simulates a run interrupted by a signal (ex: Ctrl+C), where 'go test'
	// reports a failure for the package that was running when the signal was
	// received. TestRunning never reported a result, so it must be
	// categorized as unfinished, not failed.
	source := `{"Package":"example.com/partial","Action":"run"}
{"Package":"example.com/partial","Test":"TestFailed","Action":"run"}
{"Package":"example.com/partial","Test":"TestFailed","Action":"fail","Elapsed":0.3}
{"Package":"example.com/partial","Test":"TestRunning","Action":"run"}
{"Package":"example.com/partial","Test":"TestRunning","Action":"output","Output":"some diagnostic output\n"}
{"Package":"example.com/partial","Action":"output","Output":"signal: interrupt\n"}
{"Package":"example.com/partial","Action":"fail","Elapsed":6.5}
`
	exec, err := ScanTestOutput(ScanConfig{
		Stdout:      strings.NewReader(source),
		Interrupted: func() bool { return true },
	})
	assert.NilError(t, err)

	pkg := exec.Package("example.com/partial")
	assert.Equal(t, len(pkg.Failed), 1)
	assert.Equal(t, pkg.Failed[0].Test.Name(), "TestFailed")

	assert.Equal(t, len(pkg.Unfinished), 1)
	assert.Equal(t, pkg.Unfinished[0].Test.Name(), "TestRunning")
	assert.Equal(t, len(exec.Unfinished()), 1)

	// the package failure was caused by the interruption, not by TestMain,
	// so it must not be reported as a package level failure
	assert.Assert(t, !pkg.TestMainFailed())
	assert.Equal(t, len(exec.Failed()), 1)
}

func TestScanTestOutput_WithNonJSONLines(t *testing.T) {
	source := golden.Get(t, "go-test-json-with-nonjson-stdout.out")
	nonJSONLine := "|||This line is not valid test2json output.|||"

	// Test that when we ignore non-JSON lines, scanning completes, and test
	// that when we don't ignore non-JSON lines, scanning fails.
	for _, ignore := range []bool{true, false} {
		t.Run(fmt.Sprintf("ignore-non-json=%v", ignore), func(t *testing.T) {
			handler := &captureHandler{}
			cfg := ScanConfig{
				Stdout:                   bytes.NewReader(source),
				Handler:                  handler,
				IgnoreNonJSONOutputLines: ignore,
			}
			_, err := ScanTestOutput(cfg)
			if ignore {
				assert.DeepEqual(t, handler.errs, []string{nonJSONLine})
				assert.NilError(t, err)
				return
			}
			assert.DeepEqual(t, handler.errs, []string{}, cmpopts.EquateEmpty())
			expected := "failed to parse test output: " +
				nonJSONLine + ": invalid character '|' looking for beginning of value"
			assert.Error(t, err, expected)
		})
	}
}

func TestScanTestOutput_WithGODEBUG(t *testing.T) {
	goDebugSource := `HASH[moduleIndex]
HASH[moduleIndex]: "go1.20.4"
HASH /usr/lib/go/src/runtime/debuglog_off.go: d6f147198
testcache: package: input list not found: ...`

	handler := &captureHandler{}
	cfg := ScanConfig{
		Stdout:  bytes.NewReader(nil),
		Stderr:  strings.NewReader(goDebugSource),
		Handler: handler,
	}
	exec, err := ScanTestOutput(cfg)
	assert.NilError(t, err)
	assert.DeepEqual(t, handler.errs, strings.Split(goDebugSource, "\n"))
	assert.DeepEqual(t, exec.Errors(), []string(nil))
}

type captureHandler struct {
	events []TestEvent
	errs   []string
}

func (s *captureHandler) Event(event TestEvent, _ *Execution) error {
	s.events = append(s.events, event)
	return nil
}

func (s *captureHandler) Err(text string) error {
	s.errs = append(s.errs, text)
	return nil
}

func TestFilterFailedUnique_MultipleNested(t *testing.T) {
	source := []byte(`{"Package": "pkg", "Action": "run"}
	{"Package": "pkg", "Test": "TestParent", "Action": "run"}
	{"Package": "pkg", "Test": "TestParent/TestNested", "Action": "run"}
	{"Package": "pkg", "Test": "TestParent/TestNested/TestOne", "Action": "run"}
	{"Package": "pkg", "Test": "TestParent/TestNested/TestOne", "Action": "fail"}
	{"Package": "pkg", "Test": "TestParent/TestNested/TestOnePrefix", "Action": "run"}
	{"Package": "pkg", "Test": "TestParent/TestNested/TestOnePrefix", "Action": "fail"}
	{"Package": "pkg", "Test": "TestParent/TestNested", "Action": "fail"}
	{"Package": "pkg", "Test": "TestParent", "Action": "fail"}
	{"Package": "pkg", "Test": "TestTop", "Action": "run"}
	{"Package": "pkg", "Test": "TestTop", "Action": "fail"}
	{"Package": "pkg", "Test": "TestTopPrefix", "Action": "run"}
	{"Package": "pkg", "Test": "TestTopPrefix", "Action": "fail"}
	{"Package": "pkg", "Action": "fail"}
	{"Package": "pkg2", "Action": "run"}
	{"Package": "pkg2", "Test": "TestParent", "Action": "run"}
	{"Package": "pkg2", "Test": "TestParent/TestNested", "Action": "run"}
	{"Package": "pkg2", "Test": "TestParent/TestNested", "Action": "fail"}
	{"Package": "pkg2", "Test": "TestParent/TestNestedPrefix", "Action": "run"}
	{"Package": "pkg2", "Test": "TestParent/TestNestedPrefix", "Action": "fail"}
	{"Package": "pkg2", "Test": "TestParent", "Action": "fail"}
	{"Package": "pkg2", "Test": "TestParentPrefix", "Action": "run"}
	{"Package": "pkg2", "Test": "TestParentPrefix", "Action": "fail"}
	{"Package": "pkg2", "Action": "fail"}`)

	handler := &captureHandler{}
	cfg := ScanConfig{
		Stdout:  bytes.NewReader(source),
		Handler: handler,
	}
	exec, err := ScanTestOutput(cfg)
	assert.NilError(t, err)
	actual := FilterFailedUnique(exec.Failed())

	expected := []TestCase{
		{ID: 3, Package: "pkg", Test: TestName("TestParent/TestNested/TestOne")},
		{ID: 4, Package: "pkg", Test: TestName("TestParent/TestNested/TestOnePrefix")},
		{ID: 5, Package: "pkg", Test: TestName("TestTop")},
		{ID: 6, Package: "pkg", Test: TestName("TestTopPrefix")},
		{ID: 2, Package: "pkg2", Test: TestName("TestParent/TestNested")},
		{ID: 3, Package: "pkg2", Test: TestName("TestParent/TestNestedPrefix")},
		{ID: 4, Package: "pkg2", Test: TestName("TestParentPrefix")},
	}
	cmpTestCase := cmp.AllowUnexported(TestCase{})
	assert.DeepEqual(t, expected, actual, cmpTestCase)
}

func TestFilterFailedUnique_NestedWithGaps(t *testing.T) {
	input := []TestCase{
		{ID: 1, Package: "pkg", Test: "TestParent/foo/bar/baz"},
		{ID: 2, Package: "pkg", Test: "TestParent"},
		{ID: 3, Package: "pkg", Test: "TestParent1/foo/bar"},
		{ID: 4, Package: "pkg", Test: "TestParent1"},
	}
	actual := FilterFailedUnique(input)

	expected := []TestCase{
		{ID: 1, Package: "pkg", Test: "TestParent/foo/bar/baz"},
		{ID: 3, Package: "pkg", Test: "TestParent1/foo/bar"},
	}
	cmpTestCase := cmp.AllowUnexported(TestCase{})
	assert.DeepEqual(t, expected, actual, cmpTestCase)
}
