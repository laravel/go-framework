package web

import (
	"net/url"
	"testing"
)

func TestBuiltInHooksDoNotCaptureAStack(t *testing.T) {
	for name, res := range map[string]*Response{
		"Back":         Back(),
		"With":         Redirect("").With("status", "saved"),
		"WithInput":    Redirect("").WithInput(),
		"WithQuery":    Redirect("").WithQuery(url.Values{"page": {"2"}}),
		"WithFragment": Redirect("").WithFragment("top"),
	} {
		if res.origin[0] != 0 {
			t.Errorf("%s captured a stack, which only a hook that can fail needs", name)
		}
	}

	if RedirectRoute("home").origin[0] == 0 {
		t.Error("RedirectRoute did not capture a stack, so a failed route would have no location")
	}
	if Text("").Then(func(*Request, *Response) error { return nil }).origin[0] == 0 {
		t.Error("Then did not capture a stack")
	}
}
