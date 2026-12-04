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
		_ = recover()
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
