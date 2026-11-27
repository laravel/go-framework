package callsite

import (
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

type valueJob struct{}

func (valueJob) Handle() {}

var handleLine = line() - 2

func line() int {
	_, _, n, _ := runtime.Caller(1)

	return n
}

func TestDeclaredIsWhereAFunctionIsDeclared(t *testing.T) {
	want := line() + 1
	fn := func() {}

	if got := Declared(fn); !strings.HasSuffix(got, "callsite_test.go:"+strconv.Itoa(want)) {
		t.Errorf("Declared = %q, want callsite_test.go:%d", got, want)
	}
}

func TestMethodSkipsThePointerWrapperOfAValueMethod(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeFor[valueJob](), reflect.TypeFor[*valueJob]()} {
		if got := Method(typ, "Handle"); !strings.HasSuffix(got, "callsite_test.go:"+strconv.Itoa(handleLine)) {
			t.Errorf("Method(%s) = %q, want callsite_test.go:%d", typ, got, handleLine)
		}
	}
	if got := Method(reflect.TypeFor[valueJob](), "Missing"); got != "" {
		t.Errorf("Method(Missing) = %q, want empty", got)
	}
}

func TestStackStartsWhereItPanicked(t *testing.T) {
	var stack []byte
	var want int
	func() {
		defer func() {
			recover()
			stack = Stack()
		}()
		var values []int
		want = line() + 1
		_ = values[3]
	}()

	lines := strings.Split(string(stack), "\n")
	if !strings.HasPrefix(lines[0], "goroutine ") || !strings.Contains(lines[1], "TestStackStartsWhereItPanicked") {
		t.Fatalf("stack starts with %q, want the goroutine and the panicking function", lines[:2])
	}
	if got := Location(stack); !strings.HasSuffix(got, "callsite_test.go:"+strconv.Itoa(want)) {
		t.Errorf("Location = %q, want callsite_test.go:%d", got, want)
	}
}
