package ai_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.laravel.com"
	"go.laravel.com/ai"
	"go.laravel.com/aitest"
	"go.laravel.com/broadcast"
	"go.laravel.com/broadcasttest"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/storage"
	"go.laravel.com/web"
	"go.laravel.com/workflow"
	"go.laravel.com/workflowtest"
)

func newTestClient(t *testing.T, opts ...func(*laravel.Options)) *laraveltest.Client {
	t.Helper()
	o := laravel.Options{}
	for _, fn := range opts {
		fn(&o)
	}
	return laraveltest.New(t, o)
}

func newDBTestClient(t *testing.T, migrations ...db.Migration) *laraveltest.Client {
	t.Helper()
	migs := append([]db.Migration{
		{Name: "2026_01_01_000000_create_ai_tables", Run: ai.CreateTables},
	}, migrations...)
	dbPath := filepath.Join(t.TempDir(), "ai_test.sqlite")
	t.Setenv("DATABASE_URL", "sqlite://"+dbPath)
	client := laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver},
		Migrations: migs,
	})
	if _, err := (db.Migrator{DB: db.From(client.Context()), Migrations: migs}).Migrate(client.Context()); err != nil {
		t.Fatalf("migrating test database: %v", err)
	}
	return client
}

func TestPromptAndReusableAgent(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

	fake.Respond(aitest.Text("Hello from Laravel AI."))

	res, err := ai.Prompt("Say hello").
		Instructions("Be concise.").
		Model(ai.Cheapest).
		Run(client.Context())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Output != "Hello from Laravel AI." || res.Text != "Hello from Laravel AI." {
		t.Fatalf("got output %q / text %q", res.Output, res.Text)
	}
	if res.StoppedBy != ai.StoppedNatural || res.FinishReason != ai.FinishStop {
		t.Fatalf("unexpected stop/finish: %s / %s", res.StoppedBy, res.FinishReason)
	}
	fake.AssertPromptedCount(1)
	fake.AssertPromptedText("Say hello")
	if got := fake.Requests()[0].Request.Model; got != "claude-haiku-5-5" {
		t.Fatalf("Cheapest model = %q, want claude-haiku-5-5", got)
	}

	writer := ai.Agent("release-notes").
		Instructions("Write crisp release notes.").
		Model(ai.Smartest)
	aitest.ForAgent(fake, writer, aitest.Text("v1.0 shipped."))

	res2, err := writer.Prompt("Summarize commits").Run(client.Context())
	if err != nil {
		t.Fatalf("writer Run: %v", err)
	}
	if res2.Output != "v1.0 shipped." {
		t.Fatalf("got %q", res2.Output)
	}
	if got := fake.Requests()[1].Request.Model; got != "claude-fable-5-2" {
		t.Fatalf("Smartest model = %q, want claude-fable-5-2", got)
	}
}

type invoiceExtract struct {
	Vendor   string  `json:"vendor" description:"Merchant or vendor name" ai:"min_len=2"`
	Total    float64 `json:"total" description:"Total amount due" ai:"min=0"`
	Currency string  `json:"currency" ai:"enum=USD|EUR|GBP"`
	Code     string  `json:"code,omitempty" ai:"pattern=^INV-[0-9]+$"`
}

func TestStructuredOutputValidationAndRepair(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

	// First reply violates enum & min constraints -> single repair retry succeeds.
	fake.Respond(
		aitest.Text(`{"vendor":"Acme","total":-5,"currency":"CAD"}`),
		aitest.Structured(invoiceExtract{Vendor: "Acme Corp", Total: 42.5, Currency: "USD", Code: "INV-1042"}),
	)

	res, err := ai.Prompt("Extract invoice").
		Output[invoiceExtract]().
		Run(client.Context())
	if err != nil {
		t.Fatalf("structured Run: %v", err)
	}
	if res.Output.Vendor != "Acme Corp" || res.Output.Total != 42.5 || res.Output.Currency != "USD" || res.Output.Code != "INV-1042" {
		t.Fatalf("unexpected output: %+v", res.Output)
	}
	fake.AssertPromptedCount(2)
	if len(res.Steps) != 2 {
		t.Fatalf("steps = %d, want 2 (initial + repair)", len(res.Steps))
	}

	// Both initial and repair fail -> returns *ai.InvalidOutputError.
	fake.Respond(
		aitest.Text(`{"vendor":"A","total":10,"currency":"USD"}`),
		aitest.Text(`{"vendor":"A","total":10,"currency":"USD"}`),
	)
	_, err = ai.Structured[invoiceExtract]("Extract again").Run(client.Context())
	var invErr *ai.InvalidOutputError
	if !errors.As(err, &invErr) {
		t.Fatalf("err = %v, want *ai.InvalidOutputError", err)
	}
}

func TestOutputMethodPreservesToolsOnAgentAndPending(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

	type lookupIn struct {
		ID string `json:"id"`
	}
	type summaryOut struct {
		Status string `json:"status"`
	}

	called := false
	lookup := ai.Function("lookup_order", "Look up an order", func(_ context.Context, in lookupIn) (map[string]string, error) {
		called = true
		return map[string]string{"id": in.ID, "state": "shipped"}, nil
	})

	fake.Respond(
		aitest.Call("lookup_order", map[string]any{"id": "ord_1"}),
		aitest.Structured(summaryOut{Status: "shipped"}),
	)

	agent := ai.Agent("order-checker").
		Tools(lookup).
		Output[summaryOut]()

	res, err := agent.Prompt("Check ord_1").Run(client.Context())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !called || res.Output.Status != "shipped" {
		t.Fatalf("called=%v output=%+v", called, res.Output)
	}
}

func TestToolLoopConcurrencyRepairPanicAndDBTransaction(t *testing.T) {
	client := newDBTestClient(t, db.Migration{
		Name: "2026_01_01_000001_create_notes",
		Run: func(ctx context.Context) error {
			return schema.Create(ctx, "ai_notes", func(table *schema.Blueprint) {
				table.ID()
				table.String("body")
			})
		},
	})
	fake := aitest.New(client).PreventStrayPrompts()

	type noteIn struct {
		Body string `json:"body"`
	}
	saveNote := ai.Function("save_note", "Persist a note", func(ctx context.Context, in noteIn) (map[string]any, error) {
		if err := db.Table("ai_notes").Insert(ctx, db.Values{"body": in.Body}); err != nil {
			return nil, err
		}
		return map[string]any{"saved": true}, nil
	})
	panicker := ai.Function("boom", "Panics", func(_ context.Context, _ struct{}) (string, error) {
		panic("unexpected crash")
	})

	// Test running tool inside a rolled-back DB transaction (context propagates tx!).
	fake.Respond(
		aitest.Call("save_note", map[string]any{"body": "inside tx"}),
		aitest.Text("Saved."),
	)
	txErr := db.Transaction(client.Context(), func(txCtx context.Context) error {
		res, err := ai.Prompt("Save a note").Tools(saveNote).Run(txCtx)
		if err != nil {
			return err
		}
		if res.Text != "Saved." {
			return fmt.Errorf("unexpected text %q", res.Text)
		}
		// Inside the tx, the row is visible.
		count, err := db.Table("ai_notes").Count(txCtx)
		if err != nil || count != 1 {
			return fmt.Errorf("tx count = %d, err = %v", count, err)
		}
		return errors.New("rollback intentionally")
	})
	if txErr == nil {
		t.Fatal("expected rollback error")
	}
	// After rollback, row must NOT exist — proves tool ran inside caller's transaction!
	count, err := db.Table("ai_notes").Count(client.Context())
	if err != nil || count != 0 {
		t.Fatalf("after rollback count = %d (err=%v), want 0", count, err)
	}

	// Test panic recovery + RepairToolCall fixing unknown tool name.
	fake.Respond(
		aitest.Call("sav_note", map[string]any{"body": "repaired"}).Call("boom", nil),
		aitest.Text("Recovered and saved."),
	)
	res, err := ai.Prompt("Do both").
		Tools(saveNote, panicker).
		ToolConcurrency(2).
		RepairToolCall(func(_ context.Context, rc ai.ToolRepairContext) (*ai.ToolCall, error) {
			if rc.Call.Name == "sav_note" {
				fixed := rc.Call
				fixed.Name = "save_note"
				return &fixed, nil
			}
			return nil, nil
		}).
		Run(client.Context())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Text != "Recovered and saved." {
		t.Fatalf("text = %q", res.Text)
	}
	if len(res.ToolResults) != 2 || res.ToolResults[0].IsError || !res.ToolResults[1].IsError {
		t.Fatalf("unexpected tool results: %+v", res.ToolResults)
	}
	if !strings.Contains(string(res.ToolResults[1].Output), "panicked") {
		t.Fatalf("expected panic error in tool result, got %s", res.ToolResults[1].Output)
	}
}

func TestClientToolAndAgentTool(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

	uiTool := ai.Client("open_modal", "Open a UI modal", ai.Schema{
		Raw: map[string]any{
			"type":       "object",
			"properties": map[string]any{"title": map[string]any{"type": "string"}},
		},
	})
	fake.Respond(aitest.Call("open_modal", map[string]any{"title": "Confirm"}))

	res, err := ai.Prompt("Ask user").Tools(uiTool).Run(client.Context())
	if err != nil {
		t.Fatalf("client tool Run: %v", err)
	}
	if res.StoppedBy != ai.StoppedToolWithoutExecute || len(res.ToolCalls) != 1 || res.ToolCalls[0].Name != "open_modal" {
		t.Fatalf("unexpected client tool result: stopped=%s calls=%+v", res.StoppedBy, res.ToolCalls)
	}

	// Sub-agent exposed via AgentTool.
	researcher := ai.Agent("researcher").Instructions("Return concise facts.")
	aitest.ForAgent(fake, researcher, aitest.Text("Go 1.27 supports generic methods."))
	fake.Respond(
		aitest.Call("research", map[string]any{"prompt": "Go 1.27 feature"}),
		aitest.Text("Summary: Go 1.27 supports generic methods."),
	)

	res2, err := ai.Prompt("Research Go 1.27").
		Tools(ai.AgentTool("research", "Delegate research", researcher)).
		Run(client.Context())
	if err != nil {
		t.Fatalf("AgentTool Run: %v", err)
	}
	if res2.Text != "Summary: Go 1.27 supports generic methods." {
		t.Fatalf("got %q", res2.Text)
	}
}

func TestLoopControlPrepareStepMiddlewareSteeringAndMaxSteps(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

	ping := ai.Function("ping", "Ping", func(_ context.Context, _ struct{}) (string, error) {
		return "pong", nil
	})

	// Steering + PrepareStep + StepMiddleware + ToolMiddleware + StopWhen.
	steering := ai.NewSteering()
	var stepMWCount, toolMWCount int
	var modelsUsed []string

	fake.Respond(
		aitest.Call("ping", nil),
		aitest.Call("ping", nil),
		aitest.Text("Done."),
	)

	res, err := ai.Prompt("Start").
		Tools(ping).
		Steering(steering).
		PrepareStep(func(_ context.Context, ps *ai.PendingStep) error {
			if ps.StepNumber == 1 {
				ps.Model = ai.Cheapest
			} else {
				ps.Model = ai.Smartest
			}
			ps.Messages = ai.PruneMessages(ps.Messages, ai.PruneOptions{KeepLastMessages: 10})
			return nil
		}).
		OnStepFinish(func(_ context.Context, step ai.Step) error {
			modelsUsed = append(modelsUsed, step.Model)
			if step.Number == 1 {
				steering.Push("Please stop after the next ping.")
			}
			return nil
		}).
		Use(ai.Middleware{
			Step: func(ctx context.Context, ps *ai.PendingStep, next ai.NextStep) (ai.StepOutcome, error) {
				stepMWCount++
				return next(ctx, ps)
			},
			Tool: func(ctx context.Context, call ai.ToolCall, next ai.NextTool) (ai.ToolResult, error) {
				toolMWCount++
				return next(ctx, call)
			},
		}).
		StopWhen(ai.StepCountIs(2)).
		Run(client.Context())
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.StoppedBy != ai.StoppedCondition {
		t.Fatalf("stoppedBy = %s, want stop_condition", res.StoppedBy)
	}
	if stepMWCount != 2 || toolMWCount != 2 {
		t.Fatalf("middleware counts step=%d tool=%d, want 2/2", stepMWCount, toolMWCount)
	}
	if !slices.Equal(modelsUsed, []string{"claude-haiku-5-5", "claude-fable-5-2"}) {
		t.Fatalf("modelsUsed = %v", modelsUsed)
	}
	// Steering message must appear in step 2's messages.
	if got := fake.Requests()[1].LastUserText(); got != "Please stop after the next ping." {
		t.Fatalf("step 2 last user text = %q, want steered message", got)
	}

	// MaxSteps exceeded returns *ai.TooManyStepsError.
	client2 := newTestClient(t)
	fake2 := aitest.New(client2).PreventStrayPrompts()
	fake2.Respond(aitest.Call("ping", nil), aitest.Call("ping", nil))
	_, err = ai.Prompt("Loop forever").Tools(ping).MaxSteps(1).Run(client2.Context())
	var tooMany *ai.TooManyStepsError
	if !errors.As(err, &tooMany) {
		t.Fatalf("err = %v, want *ai.TooManyStepsError", err)
	}
}

func TestApprovalsPreflightRecheckAfterRepairAndResume(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

	type refundIn struct {
		OrderID string  `json:"order_id"`
		Amount  float64 `json:"amount"`
	}
	var executed []refundIn
	refund := ai.Function("refund", "Refund an order", func(_ context.Context, in refundIn) (map[string]any, error) {
		executed = append(executed, in)
		return map[string]any{"refunded": in.Amount}, nil
	}).NeedsApprovalWhen(func(_ context.Context, call ai.ToolCall) (bool, error) {
		var in refundIn
		if err := json.Unmarshal(call.Arguments, &in); err != nil {
			return true, nil
		}
		return in.Amount >= 100, nil
	})

	agent := ai.Agent("billing").
		Tools(refund).
		RepairToolCall(func(_ context.Context, rc ai.ToolRepairContext) (*ai.ToolCall, error) {
			// Repair bad JSON into a high-value refund ($250) -> MUST recheck approval after repair!
			fixed := rc.Call
			fixed.Arguments = jsontext.Value(`{"order_id":"ord_9","amount":250}`)
			return &fixed, nil
		})

	// Model emits two tool calls: one invalid JSON repaired to $250 (needs approval), one $150 (needs approval).
	fake.Respond(
		aitest.Reply{}.
			CallWithID("c1", "refund", `{"order_id":"ord_9","amount":"bad"}`).
			CallWithID("c2", "refund", map[string]any{"order_id": "ord_10", "amount": 150}),
	)

	paused, err := agent.Prompt("Refund both").Run(client.Context())
	if err != nil {
		t.Fatalf("initial Run: %v", err)
	}
	if !paused.AwaitingApproval() || len(paused.PendingApprovals) != 2 || paused.ApprovalToken.IsZero() {
		t.Fatalf("expected 2 pending approvals + token, got %+v", paused)
	}
	if len(executed) != 0 {
		t.Fatalf("tool ran before approval! executed=%+v", executed)
	}

	// Safety tightening #2: supplying only c1 (missing c2) MUST fail preflight with 409 and ZERO tool executions!
	_, err = agent.ContinueWith(paused.ApprovalToken, ai.Approve("c1")).Run(client.Context())
	var mismatch *ai.ApprovalMismatchError
	if !errors.As(err, &mismatch) || mismatch.StatusCode() != 409 {
		t.Fatalf("err = %v, want *ai.ApprovalMismatchError (409)", err)
	}
	if len(executed) != 0 {
		t.Fatalf("partial tool executed despite preflight failure! executed=%+v", executed)
	}

	// Now approve c1 with modified amount ($50) and deny c2, then model makes a second refund call
	// while AlwaysApprove skips approval on the subsequent step!
	fake.Respond(
		aitest.Call("refund", map[string]any{"order_id": "ord_11", "amount": 500}),
		aitest.Text("All handled."),
	)
	decisions := ai.AlwaysApprove("c1").Deny("c2", "Order already shipped")

	resumed, err := agent.ContinueWith(paused.ApprovalToken, decisions).Run(client.Context())
	if err != nil {
		t.Fatalf("ContinueWith: %v", err)
	}
	if resumed.Text != "All handled." {
		t.Fatalf("resumed text = %q", resumed.Text)
	}
	if len(executed) != 2 || executed[0].Amount != 250 || executed[1].Amount != 500 {
		t.Fatalf("expected c1 ($250) and auto-approved ord_11 ($500), got %+v", executed)
	}
}

func TestConversationPersistenceOwnershipAndResume(t *testing.T) {
	client := newDBTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

	alice := ai.OwnerFor("user-alice")
	bob := ai.OwnerFor("user-bob")

	fake.Respond(
		aitest.Text("Hi Alice!"),
		aitest.Text("Your name is Alice."),
	)

	turn1, err := ai.Prompt("My name is Alice.").
		ForUser(alice).
		ConversationTitle("Intro chat").
		Run(client.Context())
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if turn1.ConversationID == "" {
		t.Fatal("expected ConversationID")
	}

	// Bob cannot read or continue Alice's conversation -> 404 ConversationNotFoundError.
	_, err = ai.Prompt("Spy").Continue(turn1.ConversationID, bob).Run(client.Context())
	var notFound *ai.ConversationNotFoundError
	if !errors.As(err, &notFound) || notFound.StatusCode() != 404 {
		t.Fatalf("bob err = %v, want *ai.ConversationNotFoundError (404)", err)
	}

	// Alice continues and model receives prior history.
	turn2, err := ai.Prompt("What is my name?").
		Continue(turn1.ConversationID, alice).
		Run(client.Context())
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}
	if turn2.Text != "Your name is Alice." {
		t.Fatalf("turn 2 text = %q", turn2.Text)
	}
	if got := len(fake.Requests()[1].Request.Messages); got != 3 {
		t.Fatalf("turn 2 messages = %d, want 3 (user1, assistant1, user2)", got)
	}

	convs, err := ai.Conversations().ListFor(client.Context(), alice, 10)
	if err != nil || len(convs) != 1 || convs[0].Title != "Intro chat" {
		t.Fatalf("ListFor = %+v, err = %v", convs, err)
	}

	// Database-backed approval pause & Resume by ConversationID.
	deploy := ai.Function("deploy", "Deploy app", func(_ context.Context, _ struct{}) (string, error) {
		return "deployed", nil
	}).NeedsApproval()
	deployer := ai.Agent("deployer").Tools(deploy)
	fake.Respond(
		aitest.Reply{}.CallWithID("dep_1", "deploy", nil),
		aitest.Text("Deployment live."),
	)

	paused, err := deployer.Prompt("Deploy now").ForUser(alice).Run(client.Context())
	if err != nil || !paused.AwaitingApproval() {
		t.Fatalf("expected paused conversation, err=%v paused=%+v", err, paused)
	}
	resumed, err := deployer.Resume(paused.ConversationID, ai.Approve("dep_1"), alice).Run(client.Context())
	if err != nil || resumed.Text != "Deployment live." {
		t.Fatalf("Resume: err=%v text=%q", err, resumed.Text)
	}

	// PruneConversations deletes expired rows when olderThan <= 0.
	deleted, err := ai.PruneConversations(client.Context(), -time.Minute)
	if err != nil || deleted != 2 {
		t.Fatalf("PruneConversations = %d, err = %v, want 2", deleted, err)
	}
}

func TestFailoverStopsAfterToolExecution(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

	// Step 1: anthropic rate-limited -> fails over to openai cleanly.
	fake.ForProvider("anthropic", aitest.RateLimited())
	fake.ForProvider("openai", aitest.Text("Served by OpenAI"))

	res, err := ai.Prompt("Hello").
		Failover(ai.Provider("anthropic"), ai.Provider("openai")).
		Run(client.Context())
	if err != nil {
		t.Fatalf("failover Run: %v", err)
	}
	if res.Provider != "openai" || res.Text != "Served by OpenAI" {
		t.Fatalf("got provider=%q text=%q", res.Provider, res.Text)
	}

	// Safety tightening #1: once a local tool executes on step 1, step 2 MUST NOT fail over to openai!
	stepTool := ai.Function("charge", "Charge card", func(_ context.Context, _ struct{}) (string, error) {
		return "charged", nil
	})
	fake.ForProvider("anthropic", aitest.Call("charge", nil), aitest.Overloaded())
	fake.ForProvider("openai", aitest.Text("Should never run"))

	_, err = ai.Prompt("Charge now").
		Tools(stepTool).
		Failover(ai.Provider("anthropic"), ai.Provider("openai")).
		Run(client.Context())
	var overloaded *ai.OverloadedError
	if !errors.As(err, &overloaded) {
		t.Fatalf("expected OverloadedError without mid-loop failover, got %v", err)
	}
}

func TestStreamingProtocolsProgressAndBroadcast(t *testing.T) {
	client := newTestClient(t, func(o *laravel.Options) {
		o.Routes = laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/sse", func(r *web.Request) *web.Response {
					return ai.Prompt("Stream SSE").Stream(r).Response()
				})
				route.Get("/vercel", func(r *web.Request) *web.Response {
					return ai.Prompt("Stream Vercel").Stream(r).Vercel()
				})
				route.Get("/agui", func(r *web.Request) *web.Response {
					return ai.Prompt("Stream AG-UI").Stream(r).AGUI()
				})
			},
		}
	})
	fake := aitest.New(client).PreventStrayPrompts()
	bc := broadcasttest.New(client)

	// Lazy stream: creating the stream must NOT call the model yet.
	lazy := ai.Prompt("Lazy test").Stream(client.Context())
	fake.AssertNothingPrompted()

	// Tool progress + OnFinish + Text streaming.
	slow := ai.Function("analyze", "Analyze data", func(ctx context.Context, _ struct{}) (string, error) {
		if err := ai.Progress(ctx, map[string]any{"percent": 50}); err != nil {
			return "", err
		}
		return "complete", nil
	})
	fake.Respond(
		aitest.Call("analyze", nil),
		aitest.Text("Final answer!").WithChunkSize(5),
	)
	var sawProgress, sawFinish bool
	stream := ai.Prompt("Run slow tool").Tools(slow).Stream(client.Context()).
		OnFinish(func(_ context.Context, r *ai.Response[string]) error {
			sawFinish = r.Text == "Final answer!"
			return nil
		})
	var collected strings.Builder
	for ev, err := range stream.Events() {
		if err != nil {
			t.Fatalf("stream event error: %v", err)
		}
		if ev.Kind == ai.StreamEventToolProgress && strings.Contains(string(ev.Data), "50") {
			sawProgress = true
		}
		if ev.Kind == ai.StreamEventTextDelta {
			collected.WriteString(ev.Delta)
		}
	}
	if !sawProgress || !sawFinish || collected.String() != "Final answer!" {
		t.Fatalf("sawProgress=%v sawFinish=%v collected=%q", sawProgress, sawFinish, collected.String())
	}

	// Consume lazy stream with early break -> triggers OnAbort.
	fake.Respond(aitest.Text("A very long streaming text response").WithChunkSize(3))
	aborted := false
	lazy.OnAbort(func() { aborted = true })
	for ev, err := range lazy.Events() {
		if err != nil {
			t.Fatalf("lazy err: %v", err)
		}
		if ev.Kind == ai.StreamEventTextDelta {
			break
		}
	}
	if !aborted {
		t.Fatal("expected OnAbort to fire on early break")
	}

	// HTTP Laravel SSE endpoint.
	fake.Respond(aitest.Text("Hello SSE").WithChunkSize(5))
	sseRes := client.Get("/sse")
	sseRes.AssertStatus(http.StatusOK)
	if !strings.Contains(sseRes.Body, "event: text_delta") || !strings.Contains(sseRes.Body, "event: stream_end") {
		t.Fatalf("unexpected Laravel SSE body:\n%s", sseRes.Body)
	}

	// HTTP Vercel AI UI v1 endpoint (data-only frames + header + [DONE]).
	fake.Respond(aitest.Text("Hello Vercel").WithChunkSize(6))
	vRes := client.Get("/vercel")
	vRes.AssertStatus(http.StatusOK).AssertHeader("x-vercel-ai-ui-message-stream", "v1")
	if strings.Contains(vRes.Body, "event: ") {
		t.Fatalf("Vercel SSE should omit event names, got:\n%s", vRes.Body)
	}
	if !strings.Contains(vRes.Body, `"type":"text-delta"`) || !strings.Contains(vRes.Body, "data: [DONE]") {
		t.Fatalf("unexpected Vercel SSE body:\n%s", vRes.Body)
	}

	// HTTP AG-UI endpoint.
	fake.Respond(aitest.Text("Hello AGUI").WithChunkSize(5))
	agRes := client.Get("/agui")
	agRes.AssertStatus(http.StatusOK)
	if !strings.Contains(agRes.Body, `"type":"RUN_STARTED"`) ||
		!strings.Contains(agRes.Body, `"type":"TEXT_MESSAGE_CONTENT"`) ||
		!strings.Contains(agRes.Body, `"type":"RUN_FINISHED"`) {
		t.Fatalf("unexpected AG-UI body:\n%s", agRes.Body)
	}

	// Broadcast stream.
	fake.Respond(aitest.Text("Broadcast hi").WithChunkSize(6))
	ch := broadcast.Private("chat.1")
	bResp, err := ai.Prompt("Broadcast").Stream(client.Context()).Broadcast(client.Context(), ch)
	if err != nil || bResp.Text != "Broadcast hi" {
		t.Fatalf("Broadcast err=%v resp=%+v", err, bResp)
	}
	if len(bc.Named("ai.text_delta")) == 0 || len(bc.Named("ai.stream_end")) == 0 {
		t.Fatalf("expected broadcast events ai.text_delta and ai.stream_end, got %+v", bc.Broadcasts())
	}
}

func TestAttachmentsAndEvents(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APP_BASE_PATH", dir)
	sampleFile := filepath.Join(dir, "doc.txt")
	if err := os.WriteFile(sampleFile, []byte("hello attachment"), 0o644); err != nil {
		t.Fatal(err)
	}

	var promptingCount, promptedCount atomic.Int32
	client := newTestClient(t, func(o *laravel.Options) {
		o.Listeners = []laravel.Listener{
			laravel.Listen(func(_ context.Context, _ ai.Prompting) error {
				promptingCount.Add(1)
				return nil
			}),
			laravel.Listen(func(_ context.Context, _ ai.Prompted) error {
				promptedCount.Add(1)
				return nil
			}),
		}
	})
	fake := aitest.New(client).PreventStrayPrompts()
	fake.Respond(aitest.Text("Read attachments."))

	if err := storage.From(client.Context()).Put(client.Context(), "notes/a.txt", []byte("from storage")); err != nil {
		t.Fatalf("storage Put: %v", err)
	}

	_, err := ai.Prompt("Inspect these").
		Attach(
			ai.FromPath(sampleFile),
			ai.FromStorage("notes/a.txt"),
			ai.FromBytes([]byte{1, 2, 3}, "image/png").Name("pixel.png"),
		).
		Run(client.Context())
	if err != nil {
		t.Fatalf("Run with attachments: %v", err)
	}

	req := fake.Requests()[0].Request
	var attCount int
	for _, part := range req.Messages[0].Parts {
		if part.Kind == ai.PartAttachment && part.Attachment != nil {
			if part.Attachment.Kind != ai.AttachmentBase64 || part.Attachment.Data == "" {
				t.Fatalf("expected resolved base64 attachment, got %+v", part.Attachment)
			}
			attCount++
		}
	}
	if attCount != 3 {
		t.Fatalf("resolved attachments = %d, want 3", attCount)
	}
	if promptingCount.Load() != 1 || promptedCount.Load() != 1 {
		t.Fatalf("events prompting=%d prompted=%d, want 1/1", promptingCount.Load(), promptedCount.Load())
	}
}

type workflowApprovalDecision struct {
	Approved bool   `json:"approved"`
	Reason   string `json:"reason,omitempty"`
}

func refundApprovalToken(orderID string) workflow.Token[workflowApprovalDecision] {
	return workflow.Token[workflowApprovalDecision]("ai-refund:" + orderID)
}

type refundStepOutput struct {
	Text   string           `json:"text"`
	Token  ai.ApprovalToken `json:"token"`
	CallID string           `json:"call_id"`
}

type refundAgentWorkflow struct {
	OrderID string `json:"order_id"`
}

var wfBillingAgent = ai.Agent("wf-billing").Tools(
	ai.Function("issue_refund", "Issue a refund", func(_ context.Context, in struct {
		OrderID string `json:"order_id"`
	}) (map[string]any, error) {
		return map[string]any{"refunded": in.OrderID}, nil
	}).NeedsApproval(),
)

func (w refundAgentWorkflow) Handle(run *workflow.Run) (string, error) {
	first, err := run.Step("propose", func(ctx context.Context) (refundStepOutput, error) {
		res, err := wfBillingAgent.Prompt("Refund " + w.OrderID).Run(ctx)
		if err != nil {
			return refundStepOutput{}, err
		}
		callID := ""
		if len(res.PendingApprovals) > 0 {
			callID = res.PendingApprovals[0].CallID
		}
		return refundStepOutput{Text: res.Text, Token: res.ApprovalToken, CallID: callID}, nil
	})
	if err != nil || first.Token.IsZero() {
		return first.Text, err
	}

	decision, err := run.WaitFor(refundApprovalToken(w.OrderID))
	if err != nil {
		return "", err
	}

	return run.Step("finish", func(ctx context.Context) (string, error) {
		decisions := ai.Deny(first.CallID, decision.Reason)
		if decision.Approved {
			decisions = ai.Approve(first.CallID)
		}
		res, err := wfBillingAgent.ContinueWith(first.Token, decisions).Run(ctx)
		if err != nil {
			return "", err
		}
		return res.Text, nil
	})
}

func TestWorkflowWithToolApproval(t *testing.T) {
	client := newTestClient(t, func(o *laravel.Options) {
		o.Workflows = []any{refundAgentWorkflow{}}
	})
	fake := aitest.New(client).PreventStrayPrompts()

	fake.Respond(
		aitest.Reply{}.CallWithID("wf_call_1", "issue_refund", map[string]any{"order_id": "ord_77"}),
		aitest.Text("Refund ord_77 completed."),
	)

	run := workflowtest.Start(client, refundAgentWorkflow{OrderID: "ord_77"})
	run.AssertWaitingFor(refundApprovalToken("ord_77"))

	run.Resume(refundApprovalToken("ord_77"), workflowApprovalDecision{Approved: true})
	run.AssertCompletedWith("Refund ord_77 completed.")
}

type staticProvider struct {
	name string
	text string
}

func (p staticProvider) Name() string                 { return p.name }
func (p staticProvider) DefaultModel(ai.Model) string { return p.name + "-default" }
func (p staticProvider) GenerateText(_ context.Context, req ai.TextRequest) (ai.TextStep, error) {
	return ai.TextStep{Text: p.text, Provider: p.name, Model: req.Model, FinishReason: ai.FinishStop}, nil
}
func (p staticProvider) StreamText(_ context.Context, req ai.TextRequest) iter.Seq2[ai.StreamChunk, error] {
	return func(yield func(ai.StreamChunk, error) bool) {
		yield(ai.StreamChunk{Kind: ai.ChunkTextDelta, Delta: p.text}, nil)
		yield(ai.StreamChunk{Kind: ai.ChunkFinish, FinishReason: ai.FinishStop, Model: req.Model}, nil)
	}
}

func TestCustomProviderDriverAndBYOK(t *testing.T) {
	client := newTestClient(t, func(o *laravel.Options) {
		o.AIProviders = map[string]ai.TextProvider{
			"bedrock": staticProvider{name: "bedrock", text: "from bedrock"},
		}
		o.AIDrivers = map[string]ai.DriverFactory{
			"tenant-driver": func(cfg map[string]any) (ai.TextProvider, error) {
				return staticProvider{name: "tenant-driver", text: fmt.Sprintf("tenant=%v", cfg["tenant"])}, nil
			},
		}
	})

	r1, err := ai.Prompt("hi").Provider(ai.Provider("bedrock")).Run(client.Context())
	if err != nil || r1.Text != "from bedrock" {
		t.Fatalf("named custom provider: err=%v resp=%+v", err, r1)
	}

	r2, err := ai.Prompt("hi").Provider(ai.Driver("tenant-driver", map[string]any{"tenant": "acme"})).Run(client.Context())
	if err != nil || r2.Text != "tenant=acme" {
		t.Fatalf("custom driver: err=%v resp=%+v", err, r2)
	}

	r3, err := ai.Prompt("hi").Provider(ai.Custom(staticProvider{name: "inline", text: "inline ok"})).Run(client.Context())
	if err != nil || r3.Text != "inline ok" {
		t.Fatalf("inline custom provider: err=%v resp=%+v", err, r3)
	}
}
