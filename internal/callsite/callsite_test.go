package callsite

import (
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

var handleLine int

type valueJob struct{}

func (valueJob) Handle() { handleLine = line() }

type pointerJob struct{}

func (*pointerJob) Handle() { handleLine = line() }

type embeddingJob struct{ valueJob }

type embeddingPointerJob struct{ *pointerJob }

func line() int {
	_, _, n, _ := runtime.Caller(1)

	return n
}

func hasLine(location string, line int) bool {
	return strings.HasSuffix(location, "callsite_test.go:"+strconv.Itoa(line))
}

func TestDeclaredIsWhereAFunctionIsDeclared(t *testing.T) {
	want := line() + 1
	fn := func() {}

	if got := Declared(fn); !hasLine(got, want) {
		t.Errorf("Declared = %q, want callsite_test.go:%d", got, want)
	}
}

func TestMethodIsWhereItsOwnTypeDeclaresIt(t *testing.T) {
	valueJob{}.Handle()
	valueLine := handleLine
	(&pointerJob{}).Handle()
	pointerLine := handleLine

	for typ, want := range map[reflect.Type]int{
		reflect.TypeFor[valueJob]():            valueLine,
		reflect.TypeFor[*valueJob]():           valueLine,
		reflect.TypeFor[*pointerJob]():         pointerLine,
		reflect.TypeFor[embeddingJob]():        valueLine,
		reflect.TypeFor[*embeddingJob]():       valueLine,
		reflect.TypeFor[embeddingPointerJob](): pointerLine,
	} {
		if got := Method(typ, "Handle"); !hasLine(got, want) {
			t.Errorf("Method(%s) = %q, want callsite_test.go:%d", typ, got, want)
		}
	}
	if got := Method(reflect.TypeFor[valueJob](), "Missing"); got != "" {
		t.Errorf("Method(Missing) = %q, want empty", got)
	}
}

func recovered(work func()) (stack []byte) {
	defer func() {
		recover()
		stack = Stack()
	}()
	work()

	return nil
}

func TestStackStartsWhereItPanicked(t *testing.T) {
	var want int
	stack := recovered(func() {
		var values []int
		want = line() + 1
		_ = values[3]
	})

	lines := strings.Split(string(stack), "\n")
	if !strings.HasPrefix(lines[0], "goroutine ") || !strings.Contains(lines[1], "TestStackStartsWhereItPanicked") {
		t.Fatalf("stack starts with %q, want the goroutine and the panicking function", lines[:2])
	}
	if got := Location(stack); !hasLine(got, want) {
		t.Errorf("Location = %q, want callsite_test.go:%d", got, want)
	}
}

func TestStackStartsWhereItFirstPanickedWhenRecoveredAndPanickedAgain(t *testing.T) {
	var want int
	stack := recovered(func() {
		defer func() {
			if value := recover(); value != nil {
				panic(value)
			}
		}()
		want = line() + 1
		panic("the first")
	})

	if got := Location(stack); !hasLine(got, want) {
		t.Errorf("Location = %q, want callsite_test.go:%d", got, want)
	}
}

func TestCallersStartsOutsideTheFramework(t *testing.T) {
	// This test and recordCallers are the framework's own, so the stack
	// starts at the testing package that called the test.
	pcs := recordCallers()
	frame, _ := runtime.CallersFrames(pcs).Next()
	if frame.Function != "testing.tRunner" {
		t.Errorf("first frame = %s, want testing.tRunner", frame.Function)
	}
}

func recordCallers() []uintptr {
	return Callers(0)
}

func TestInFrameworkIsTheFrameworksOwnPackages(t *testing.T) {
	for fn, want := range map[string]bool{
		"go.laravel.com/db.(*DB).finish":           true,
		"go.laravel.com.Report":                    true,
		"go.laravel.com/internal/callsite.Callers": true,
		"go.laravel.com/db_test.TestQuery":         false,
		"app/handlers/orders.Store":                false,
		"main.main":                                false,
		"go.laravel.company/x.Y":                   false,
	} {
		if got := inFramework(fn); got != want {
			t.Errorf("inFramework(%q) = %v, want %v", fn, got, want)
		}
	}
}
