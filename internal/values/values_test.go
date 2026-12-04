package values

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestValuesSurviveTheirJSON(t *testing.T) {
	type plan struct {
		Name  string `json:"name"`
		Seats int    `json:"seats"`
	}
	ctx := WithLogged(context.Background(),
		slog.String("tenant", "acme"),
		slog.Int("user", 7),
		slog.Float64("ratio", 0.5),
		slog.Group("team", slog.String("slug", "core")),
	)
	ctx = WithHidden(ctx, "plan", plan{"pro", 5})
	ctx = WithHidden(ctx, "region", "eu")
	ctx = WithEntry(ctx, slog.String("command", "posts:prune"))

	logged, hidden, err := Encode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"tenant":"acme","user":7,"ratio":0.5,"team":{"slug":"core"}}`; string(logged) != want {
		t.Errorf("Encode returned %s, want %s", logged, want)
	}

	restored, err := Restore(WithLogged(context.Background(), slog.String("stale", "x")), logged, hidden)
	if err != nil {
		t.Fatal(err)
	}
	got := slog.GroupValue(Logged(restored)...).String()
	if want := "[tenant=acme user=7 ratio=0.5 team=[slug=core]]"; got != want {
		t.Errorf("the restored values are %s, want %s", got, want)
	}
	if Logged(restored)[1].Value.Kind() != slog.KindInt64 {
		t.Errorf("the whole number came back as %s", Logged(restored)[1].Value.Kind())
	}
	if p, ok := Hidden[plan](restored, "plan"); !ok || p != (plan{"pro", 5}) {
		t.Errorf("the hidden value came back as %+v, %t", p, ok)
	}
	if region, ok := Hidden[any](restored, "region"); !ok || region != "eu" {
		t.Errorf("the hidden region came back as %T %v, want the string eu", region, region)
	}
	if len(Entry(restored)) != 0 {
		t.Error("the entry attributes crossed into the restored context")
	}

	again, hiddenAgain, err := Encode(restored)
	if err != nil || string(again) != string(logged) || string(hiddenAgain) != string(hidden) {
		t.Errorf("encoding the restored values returned %s, %s, %v", again, hiddenAgain, err)
	}
}

func TestAHiddenValueThatIsntJSONNamesItsKey(t *testing.T) {
	ctx := WithHidden(context.Background(), "callback", func() {})
	if _, _, err := Encode(ctx); err == nil || !strings.HasPrefix(err.Error(), "the hidden context value `callback` can't") {
		t.Errorf("Encode returned %v", err)
	}
}

type nilReceiverError struct{ msg string }

func (e *nilReceiverError) Error() string { return e.msg }

func TestLoggedValuesThatArentJSONTravelAsTheirText(t *testing.T) {
	var typedNilErr *nilReceiverError
	ctx := WithLogged(context.Background(),
		slog.Duration("elapsed", 1500*time.Millisecond),
		slog.Any("cause", errors.New("connection reset")),
		slog.Uint64("big", 1<<63),
		slog.Any("nil_err", typedNilErr),
	)

	logged, _, err := Encode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"elapsed":"1.5s","cause":"connection reset","big":9223372036854775808,"nil_err":"<nil>"}`; string(logged) != want {
		t.Errorf("Encode returned %s, want %s", logged, want)
	}

	restored, err := Restore(context.Background(), logged, nil)
	if err != nil {
		t.Fatal(err)
	}
	if big := Logged(restored)[2].Value; big.Kind() != slog.KindUint64 || big.Uint64() != 1<<63 {
		t.Errorf("the uint64 came back as %s %v", big.Kind(), big)
	}
}

func TestLoggedValuesThatArentValidJSONTextStillTravel(t *testing.T) {
	ctx := WithLogged(context.Background(),
		slog.String("user_agent", "Mozilla\xff"),
		slog.String("k\xff", "v"),
		slog.Any("cause", errors.New("bad \xff")),
		slog.Group("req", slog.Int("id", 1), slog.Int("id", 2)),
	)

	logged, _, err := Encode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := "{\"user_agent\":\"Mozilla\uFFFD\",\"k\uFFFD\":\"v\",\"cause\":\"bad \uFFFD\",\"req\":{\"id\":2}}"; string(logged) != want {
		t.Errorf("Encode returned %s, want %s", logged, want)
	}
	if _, err := Restore(context.Background(), logged, nil); err != nil {
		t.Errorf("Restore returned %v", err)
	}
}
