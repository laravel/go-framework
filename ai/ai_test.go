package ai_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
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
	if got := fake.Requests()[0].Request.Model; got != "anthropic/claude-haiku-5-5" {
		t.Fatalf("Cheapest model = %q, want anthropic/claude-haiku-5-5", got)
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
	if got := fake.Requests()[1].Request.Model; got != "anthropic/claude-fable-5-2" {
		t.Fatalf("Smartest model = %q, want anthropic/claude-fable-5-2", got)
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

func TestRememberedStructuredOutputRepair(t *testing.T) {
	client := newDBTestClient(t)
	ctx := client.Context()
	lookup := ai.Function("lookup", "Look up the invoice", func(context.Context, struct{}) (string, error) {
		return "Acme, $42.50", nil
	})
	call := aitest.Call("lookup", struct{}{})
	rejected := aitest.Text(`{"vendor":"Acme","total":-5,"currency":"USD"}`)
	accepted := aitest.Structured(invoiceExtract{Vendor: "Acme", Total: 42.5, Currency: "USD"}).
		WithReasoning("The total is positive.")
	aitest.New(client).PreventStrayPrompts().Respond(call, rejected, accepted)

	res, err := ai.Structured[invoiceExtract]("Extract invoice").Tools(lookup).Remember().Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Steps) != 3 || res.Steps[1].Text != rejected.Text || res.Steps[2].Text != accepted.Text {
		t.Fatalf("expected the tool call and both attempts, got %+v", res.Steps)
	}
	if len(res.Messages) != 4 || res.Messages[3].Text() != accepted.Text || res.Messages[3].Reasoning() != accepted.Reasoning {
		t.Errorf("expected only the accepted answer after the tool result, got %+v", res.Messages)
	}

	rows, err := db.Table("agent_conversation_messages").
		WhereEq("role", "assistant").OrderBy("created_at").OrderBy("id").Get[ai.ConversationMessage](ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[1].Content != accepted.Text || rows[1].Usage == nil {
		t.Fatalf("expected the tool call and the accepted answer with usage, got %+v", rows)
	}

	var usage ai.Usage
	if err := json.Unmarshal([]byte(*rows[1].Usage), &usage); err != nil {
		t.Fatal(err)
	}
	answerUsage := rejected.Usage.Add(accepted.Usage)
	if usage != answerUsage || res.Usage != call.Usage.Add(answerUsage) {
		t.Fatalf("stored answer usage = %+v, run usage = %+v", usage, res.Usage)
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

	fake.Respond(
		aitest.Call("save_note", map[string]any{"body": "inside tx"}),
		aitest.Text("Saved."),
	)
	rollback := errors.New("rollback intentionally")
	txErr := db.Transaction(client.Context(), func(txCtx context.Context) error {
		res, err := ai.Prompt("Save a note").Tools(saveNote).Run(txCtx)
		if err != nil {
			return err
		}
		if res.Text != "Saved." {
			return fmt.Errorf("unexpected text %q", res.Text)
		}
		count, err := db.Table("ai_notes").Count(txCtx)
		if err != nil || count != 1 {
			return fmt.Errorf("tx count = %d, err = %v", count, err)
		}
		return rollback
	})
	if !errors.Is(txErr, rollback) {
		t.Fatalf("expected intentional rollback, got %v", txErr)
	}
	count, err := db.Table("ai_notes").Count(client.Context())
	if err != nil || count != 0 {
		t.Fatalf("after rollback count = %d (err=%v), want 0", count, err)
	}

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
	if !slices.Equal(modelsUsed, []string{"anthropic/claude-haiku-5-5", "anthropic/claude-fable-5-2"}) {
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
	}).NeedsApprovalWhen(func(_ context.Context, in refundIn) (bool, error) {
		return in.Amount >= 100, nil
	})

	agent := ai.Agent("billing").
		Tools(refund).
		RepairToolCall(func(_ context.Context, rc ai.ToolRepairContext) (*ai.ToolCall, error) {
			fixed := rc.Call
			fixed.Arguments = jsontext.Value(`{"order_id":"ord_9","amount":250}`)
			return &fixed, nil
		})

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

	_, err = agent.ContinueWith(paused.ApprovalToken, ai.Approve("c1")).Run(client.Context())
	var mismatch *ai.ApprovalMismatchError
	if !errors.As(err, &mismatch) || mismatch.StatusCode() != 409 {
		t.Fatalf("err = %v, want *ai.ApprovalMismatchError (409)", err)
	}
	if len(executed) != 0 {
		t.Fatalf("partial tool executed despite preflight failure! executed=%+v", executed)
	}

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

func TestFailedRunsPreserveCompletedAndPendingReplies(t *testing.T) {
	client := newDBTestClient(t)
	ctx := client.Context()
	alice := ai.OwnerFor("alice")
	refund := ai.Function("refund", "Refund an order", func(context.Context, struct{}) (string, error) {
		return "refunded", nil
	}).NeedsApproval()
	agent := ai.Agent("billing").Tools(refund)
	aitest.New(client).PreventStrayPrompts().Respond(
		aitest.Text("Your order hasn't shipped."),
		aitest.Overloaded(),
		aitest.Reply{}.CallWithID("call_1", "refund", nil),
	)

	first, err := agent.Prompt("Where is my order?").ForUser(alice).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = agent.Prompt("When will it ship?").Continue(first.ConversationID, alice).Run(ctx)
	var overloaded *ai.OverloadedError
	if !errors.As(err, &overloaded) {
		t.Fatalf("Continue: got %v, want *ai.OverloadedError", err)
	}

	if _, err := agent.Prompt("Refund it").Continue(first.ConversationID, alice).Run(ctx); err != nil {
		t.Fatal(err)
	}
	_, err = agent.Resume(first.ConversationID, ai.Approve("unknown"), alice).Run(ctx)
	var mismatch *ai.ApprovalMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("Resume: got %v, want *ai.ApprovalMismatchError", err)
	}

	statuses, err := db.Table("agent_conversation_messages").
		WhereEq("role", string(ai.RoleAssistant)).
		OrderBy("created_at").OrderBy("id").
		Pluck[ai.MessageStatus](ctx, "status")
	want := []ai.MessageStatus{ai.MessageStatusCompleted, ai.MessageStatusAwaitingApproval}
	if err != nil || !slices.Equal(statuses, want) {
		t.Fatalf("assistant statuses = %v, err = %v, want %v", statuses, err, want)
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

func TestPruningStepMessagesPreservesConversationHistory(t *testing.T) {
	client := newDBTestClient(t)
	ctx := client.Context()
	owner := ai.OwnerFor("alice")
	fake := aitest.New(client).PreventStrayPrompts()
	fake.Respond(aitest.Text("Shipped"), aitest.Text("Tomorrow"))

	first, err := ai.Prompt("Where is my order?").ForUser(owner).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}

	second, err := ai.Prompt("When will it arrive?").
		Continue(first.ConversationID, owner).
		PrepareStep(func(_ context.Context, step *ai.PendingStep) error {
			step.Messages = ai.PruneMessages(step.Messages, ai.PruneOptions{KeepLastMessages: 1})
			return nil
		}).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if sent := fake.Requests()[1].Request.Messages; len(sent) != 1 || sent[0].Text() != "When will it arrive?" {
		t.Fatalf("provider received %v, want only the second question", sent)
	}

	saved, err := ai.Conversations().Messages(ctx, first.ConversationID, owner)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 4 || saved[3].Role != ai.RoleAssistant || saved[3].Text() != second.Text {
		t.Fatalf("stored %v, want both turns ending with %q", saved, second.Text)
	}
}

func TestConversationTitlesAreLimitedByCharacter(t *testing.T) {
	client := newDBTestClient(t)
	ctx := client.Context()
	owner := ai.OwnerFor("alice")
	aitest.New(client).PreventStrayPrompts().Respond(aitest.Text("OK"), aitest.Text("OK"))

	derived := strings.Repeat("界", 80)
	custom := "A" + strings.Repeat("界", 119)
	for _, tc := range []struct {
		prompt ai.Pending[string]
		want   string
	}{
		{ai.Prompt(derived + "!"), derived},
		{ai.Prompt("Hello").ConversationTitle(custom + "!"), custom},
	} {
		res, err := tc.prompt.ForUser(owner).Run(ctx)
		if err != nil {
			t.Fatal(err)
		}

		conversation, err := ai.Conversations().Find(ctx, res.ConversationID, owner)
		if err != nil {
			t.Fatal(err)
		}
		if conversation.Title != tc.want {
			t.Errorf("title = %q, want %q", conversation.Title, tc.want)
		}
	}
}

func TestPruneConversationsHandlesMoreExpiredRowsThanSQLVariableLimit(t *testing.T) {
	const expired = 32767

	client := newDBTestClient(t)
	ctx := client.Context()
	now := time.Now().UTC()
	old := now.Add(-40 * 24 * time.Hour)

	if _, err := db.Exec(ctx,
		`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < ?)
		 INSERT INTO agent_conversations (id, agent, title, created_at, updated_at)
		 SELECT printf('expired-%05d', n), 'bot', 'Old', ?, ? FROM seq`,
		expired, old, old,
	); err != nil {
		t.Fatalf("seed expired conversations: %v", err)
	}

	if err := db.Table("agent_conversations").Insert(ctx, db.Values{
		"id":         "recent-1",
		"agent":      "bot",
		"title":      "Recent",
		"created_at": now,
		"updated_at": now,
	}); err != nil {
		t.Fatalf("seed recent conversation: %v", err)
	}

	if _, err := db.Exec(ctx,
		`INSERT INTO agent_conversation_messages (id, conversation_id, agent, role, status, content, parts, created_at, updated_at)
		 VALUES ('msg-1', 'expired-00001', 'bot', 'user', 'completed', 'hi', '[]', ?, ?),
		        ('msg-2', 'expired-32767', 'bot', 'user', 'completed', 'hi', '[]', ?, ?),
		        ('msg-3', 'recent-1', 'bot', 'user', 'completed', 'hi', '[]', ?, ?)`,
		old, old, old, old, now, now,
	); err != nil {
		t.Fatalf("seed messages: %v", err)
	}

	deleted, err := ai.PruneConversations(ctx, 30*24*time.Hour)
	if err != nil {
		t.Fatalf("PruneConversations: %v", err)
	}
	if deleted != expired {
		t.Fatalf("PruneConversations = %d, want %d", deleted, expired)
	}

	remainingConvs, err := db.Table("agent_conversations").Count(ctx)
	if err != nil || remainingConvs != 1 {
		t.Fatalf("remaining conversations = %d, err = %v, want 1", remainingConvs, err)
	}
	remainingMsgs, err := db.Table("agent_conversation_messages").Count(ctx)
	if err != nil || remainingMsgs != 1 {
		t.Fatalf("remaining messages = %d, err = %v, want 1", remainingMsgs, err)
	}
}

func TestNewMessageDeniesToolCallsWaitingForApproval(t *testing.T) {
	client := newDBTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()
	alice := ai.OwnerFor("alice")

	refunded := false
	refund := ai.Function("issue_refund", "Refund an order", func(context.Context, struct{}) (string, error) {
		refunded = true
		return "refunded", nil
	}).NeedsApproval()
	billing := ai.Agent("billing").Tools(refund)

	fake.Respond(
		aitest.Reply{}.CallWithID("call_1", "issue_refund", nil),
		aitest.Text("It shipped."),
		aitest.Text("You're welcome."),
	)
	paused, err := billing.Prompt("Refund order 42").ForUser(alice).Run(client.Context())
	if err != nil || !paused.AwaitingApproval() {
		t.Fatalf("expected a paused turn, got err=%v", err)
	}

	for _, prompt := range []string{"Wait. Did it ship?", "Thanks"} {
		if _, err := billing.Prompt(prompt).Continue(paused.ConversationID, alice).Run(client.Context()); err != nil {
			t.Fatalf("prompt %q: %v", prompt, err)
		}
	}

	// The last request is built from the stored history.
	messages := fake.Requests()[2].Request.Messages
	var roles []ai.Role
	for _, msg := range messages {
		roles = append(roles, msg.Role)
	}
	want := []ai.Role{ai.RoleUser, ai.RoleAssistant, ai.RoleTool, ai.RoleUser, ai.RoleAssistant, ai.RoleUser}
	if !slices.Equal(roles, want) {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	if results := messages[2].ToolResults(); len(results) != 1 || results[0].CallID != "call_1" || !results[0].IsError {
		t.Fatalf("tool results = %+v, want call_1 denied", results)
	}

	// Approving the denied call afterwards fails without issuing the refund.
	_, err = billing.Resume(paused.ConversationID, ai.Approve("call_1"), alice).Run(client.Context())
	var mismatch *ai.ApprovalMismatchError
	if !errors.As(err, &mismatch) || refunded {
		t.Fatalf("Resume err = %v, refunded = %v, want *ai.ApprovalMismatchError and no refund", err, refunded)
	}
}

func TestLateReplyDoesNotSeparateAPausedToolCallFromItsResult(t *testing.T) {
	for _, action := range []string{"approve", "new message"} {
		t.Run(action, func(t *testing.T) {
			client := newDBTestClient(t)
			ctx := client.Context()
			owner := ai.OwnerFor("alice")
			refund := ai.Function("refund", "Refund an order", func(context.Context, struct{}) (string, error) {
				return "refunded", nil
			}).NeedsApproval()
			billing := ai.Agent("billing").Tools(refund)
			fake := aitest.New(client).PreventStrayPrompts()
			fake.Respond(
				aitest.Text("Hi!"),
				aitest.Reply{}.CallWithID("call_1", "refund", nil),
				aitest.Text("We're open 9 to 5."),
				aitest.Text("OK."),
				aitest.Text("You're welcome."),
			)
			first, err := billing.Prompt("Hi").ForUser(owner).Run(ctx)
			if err != nil {
				t.Fatal(err)
			}
			id := first.ConversationID
			_, err = billing.Prompt("When are you open?").Continue(id, owner).
				OnStepStart(func(ctx context.Context, _ *ai.PendingStep) error {
					_, err := billing.Prompt("Refund order 42").Continue(id, owner).Run(ctx)
					return err
				}).Run(ctx)
			if err != nil {
				t.Fatal(err)
			}

			if action == "approve" {
				_, err = billing.Resume(id, ai.Approve("call_1"), owner).Run(ctx)
			} else {
				_, err = billing.Prompt("Never mind").Continue(id, owner).Run(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := billing.Prompt("Thanks").Continue(id, owner).Run(ctx); err != nil {
				t.Fatal(err)
			}

			for i, request := range fake.Requests()[3:] {
				messages := request.Request.Messages
				call := slices.IndexFunc(messages, func(m ai.Message) bool { return len(m.ToolCalls()) > 0 })
				if call < 1 || call+1 >= len(messages) {
					t.Fatalf("missing refund call or result: %+v", messages)
				}
				results := messages[call+1].ToolResults()
				if len(results) != 1 || results[0].CallID != "call_1" || results[0].IsError != (action == "new message") {
					t.Fatalf("unexpected refund result: %+v", results)
				}
				if i == 1 && messages[call-1].Text() != "We're open 9 to 5." {
					t.Fatal("expected the late reply before the refund call on the next turn")
				}
			}
		})
	}
}

func TestApprovalKeepsOtherResultsInTheSameStep(t *testing.T) {
	client := newDBTestClient(t)
	ctx := client.Context()
	owner := ai.OwnerFor("alice")
	emails := 0
	email := ai.Function("email", "Email the customer", func(context.Context, struct{}) (string, error) {
		emails++
		return "sent", nil
	})
	refund := ai.Function("refund", "Refund the order", func(context.Context, struct{}) (string, error) {
		return "refunded", nil
	}).NeedsApproval()
	billing := ai.Agent("billing").Tools(email, refund)
	aitest.New(client).Respond(
		aitest.Reply{}.CallWithID("a", "email", nil).CallWithID("b", "refund", nil).CallWithID("c", "email", `[]`),
		aitest.Text("Done."),
	)
	paused, err := billing.Prompt("Email the customer and refund the order").ForUser(owner).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if emails != 1 || len(paused.ToolResults) != 2 || !paused.ToolResults[1].IsError {
		t.Fatalf("before approval: emails=%d, results=%+v", emails, paused.ToolResults)
	}
	if _, err := billing.Resume(paused.ConversationID, ai.Approve("b"), owner).Run(ctx); err != nil {
		t.Fatal(err)
	}
	messages, err := ai.Conversations().Messages(ctx, paused.ConversationID, owner)
	if err != nil {
		t.Fatal(err)
	}
	var answered []string
	for _, msg := range messages {
		for _, result := range msg.ToolResults() {
			answered = append(answered, result.CallID)
		}
	}
	if emails != 1 || !slices.Equal(answered, []string{"a", "c", "b"}) {
		t.Fatalf("after approval: emails=%d, answered=%v", emails, answered)
	}
}

func TestAgentToolFailsWhenTheSubAgentNeedsApproval(t *testing.T) {
	client := newDBTestClient(t)
	refunds := 0
	refund := ai.Function("refund", "Refund an order", func(context.Context, struct{}) (string, error) {
		refunds++
		return "refunded", nil
	}).NeedsApproval()
	billing := ai.Agent("billing").Tools(refund)
	support := ai.Agent("support").Tools(ai.AgentTool("billing", "Handle refunds", billing))
	fake := aitest.New(client).PreventStrayPrompts()
	aitest.ForAgent(fake, support, aitest.Call("billing", map[string]any{"prompt": "Refund order 42"}), aitest.Text("I couldn't refund that order."))
	aitest.ForAgent(fake, billing, aitest.Call("refund", nil))

	res, err := support.Prompt("Refund order 42").Run(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	if res.AwaitingApproval() || refunds != 0 {
		t.Fatalf("awaiting approval=%v, refunds=%d", res.AwaitingApproval(), refunds)
	}
	if len(res.ToolResults) != 1 || !res.ToolResults[0].IsError || res.Text != "I couldn't refund that order." {
		t.Fatalf("results=%+v, text=%q", res.ToolResults, res.Text)
	}
}

func TestDisconnectSavesCompletedAndInterruptedToolCalls(t *testing.T) {
	client := newDBTestClient(t)
	ctx := client.Context()
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	alice := ai.OwnerFor("alice")
	refund := ai.Function("refund", "Refund an order", func(context.Context, struct{}) (string, error) {
		cancel()
		return "refunded", nil
	})
	email := ai.Function("email", "Email a receipt", func(context.Context, struct{}) (string, error) {
		t.Fatal("email ran after disconnect")
		return "", nil
	})
	aitest.New(client).Respond(aitest.Text("Hi."), aitest.Reply{}.CallWithID("a", "refund", nil).CallWithID("b", "email", nil))
	support := ai.Agent("support").Tools(refund, email)
	first, err := support.Prompt("Hello").ForUser(alice).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}

	_, err = support.Prompt("Refund order 42").Continue(first.ConversationID, alice).Run(request)
	if !errors.Is(err, ai.ErrCancelled) {
		t.Fatalf("got %v, want cancellation", err)
	}
	messages, err := ai.Conversations().Messages(ctx, first.ConversationID, alice)
	if err != nil || len(messages) != 5 || len(messages[3].ToolCalls()) != 2 {
		t.Fatalf("missing tool step: %v, err=%v", messages, err)
	}
	results := messages[4].ToolResults()
	if len(results) != 2 || results[0].CallID != "a" || string(results[0].Output) != `"refunded"` || results[1].CallID != "b" || !results[1].IsError {
		t.Fatalf("stored results: %+v", results)
	}
}

func TestResumeClaimsApprovalAndSavesTheResultAfterDisconnect(t *testing.T) {
	client := newDBTestClient(t)
	ctx := client.Context()
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	alice := ai.OwnerFor("alice")
	refunds := 0
	refund := ai.Function("refund", "Refund an order", func(context.Context, struct{}) (string, error) {
		refunds++
		cancel()
		return "refunded", nil
	}).NeedsApproval()
	billing := ai.Agent("billing").Tools(refund)
	aitest.New(client).Respond(aitest.Reply{}.CallWithID("c1", "refund", nil), aitest.Text("Done."))
	paused, err := billing.Prompt("Refund order 42").ForUser(alice).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}

	resume := billing.Resume(paused.ConversationID, ai.Approve("c1"), alice)
	var mismatch *ai.ApprovalMismatchError
	_, err = resume.OnToolStart(func(context.Context, ai.ToolCall) error {
		if _, err := resume.Run(ctx); !errors.As(err, &mismatch) {
			t.Errorf("overlapping approval: got %v, want 409", err)
		}
		return nil
	}).Run(request)
	if !errors.Is(err, ai.ErrCancelled) {
		t.Fatalf("disconnected request: got %v, want cancellation", err)
	}
	if _, err := resume.Run(ctx); !errors.As(err, &mismatch) || refunds != 1 {
		t.Fatalf("retry: got %v and %d refunds, want 409 and one refund", err, refunds)
	}
	messages, err := ai.Conversations().Messages(ctx, paused.ConversationID, alice)
	if err != nil || len(messages) != 3 {
		t.Fatalf("expected user, assistant and tool messages, got %d: %v", len(messages), err)
	}
	if results := messages[2].ToolResults(); len(results) != 1 || results[0].CallID != "c1" || string(results[0].Output) != `"refunded"` {
		t.Fatalf("stored refund: %+v", results)
	}
}

func TestResumeThatLosesTheClaimLeavesTheWinnersReplyAlone(t *testing.T) {
	client := newDBTestClient(t)
	ctx := client.Context()
	alice := ai.OwnerFor("alice")
	refunds := 0
	refund := ai.Function("refund", "Refund an order", func(context.Context, struct{}) (string, error) {
		refunds++
		return "refunded", nil
	}).NeedsApproval()
	billing := ai.Agent("billing").Tools(refund)
	aitest.New(client).Respond(aitest.Reply{}.CallWithID("c1", "refund", nil), aitest.Text("Done."))
	paused, err := billing.Prompt("Refund order 42").ForUser(alice).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// The winner runs after the loser has read the approval, but before it claims it.
	resume := billing.Resume(paused.ConversationID, ai.Approve("c1"), alice)
	_, err = resume.OnStart(func(context.Context, ai.StartInfo) error {
		_, err := resume.Run(ctx)
		return err
	}).Run(ctx)
	var mismatch *ai.ApprovalMismatchError
	if !errors.As(err, &mismatch) || refunds != 1 {
		t.Fatalf("got %v and %d refunds, want *ai.ApprovalMismatchError and one refund", err, refunds)
	}

	statuses, err := db.Table("agent_conversation_messages").
		WhereEq("role", string(ai.RoleAssistant)).
		OrderBy("created_at").OrderBy("id").
		Pluck[ai.MessageStatus](ctx, "status")
	want := []ai.MessageStatus{ai.MessageStatusCompleted, ai.MessageStatusCompleted}
	if err != nil || !slices.Equal(statuses, want) {
		t.Fatalf("assistant statuses = %v, err = %v, want %v", statuses, err, want)
	}
}

func TestFailoverReturnsToolResultsToTheTargetThatRequestedThem(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.New(client).Respond(
		aitest.Overloaded(),
		aitest.Call("refund", nil),
		aitest.Text("Done."),
	)
	refund := ai.Function("refund", "Refund an order", func(context.Context, struct{}) (string, error) {
		return "refunded", nil
	})
	billing := ai.Agent("billing").Tools(refund).Failover(
		ai.Provider("openai").Header("OpenAI-Project", "primary"),
		ai.Provider("openai").Header("OpenAI-Project", "backup"),
	)

	if _, err := billing.Prompt("Refund order 42").Run(client.Context()); err != nil {
		t.Fatal(err)
	}

	fake.AssertToolCalled("refund")
	var projects []string
	for _, req := range fake.Requests() {
		projects = append(projects, req.Request.Headers["OpenAI-Project"])
	}
	if !slices.Equal(projects, []string{"primary", "backup", "backup"}) {
		t.Fatalf("requests went to %v, want primary, backup, backup", projects)
	}
}

func TestFailoverStopsAfterToolExecution(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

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
				route.Get("/agui-client", func(r *web.Request) *web.Response {
					return ai.Prompt("Stream AG-UI").Stream(r).ThreadID("thread-1").RunID("run-1").AGUI()
				})
			},
		}
	})
	fake := aitest.New(client).PreventStrayPrompts()
	bc := broadcasttest.New(client)

	lazy := ai.Prompt("Lazy test").Stream(client.Context())
	fake.AssertNothingPrompted()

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

	// Consume lazy stream with early break -> triggers OnAbort with a live context.
	fake.Respond(aitest.Text("A very long streaming text response").WithChunkSize(3))
	aborted := false
	lazy.OnAbort(func(ctx context.Context) {
		if ctx != nil && ctx.Err() == nil {
			aborted = true
		}
	})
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

	// Client disconnect (context canceled mid-stream) MUST also fire OnAbort with a live context.
	discCtx, discCancel := context.WithCancel(client.Context())
	defer discCancel()
	fake.Respond(aitest.Text("Streaming chunk one two three four five").WithChunkSize(4))
	disconnectAborted := false
	discStream := ai.Prompt("Disconnect").Stream(discCtx).OnAbort(func(ctx context.Context) {
		if ctx != nil && ctx.Err() == nil {
			disconnectAborted = true
		}
	})
	for ev, err := range discStream.Events() {
		if err != nil {
			break
		}
		if ev.Kind == ai.StreamEventTextDelta {
			discCancel()
		}
	}
	if !disconnectAborted {
		t.Fatal("expected OnAbort to fire when request context is canceled mid-stream")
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

	// AG-UI endpoint that reports the client's thread and run IDs.
	fake.Respond(aitest.Text("Hello again"))
	clientRes := client.Get("/agui-client")
	clientRes.AssertStatus(http.StatusOK)
	runs := map[string]string{}
	for line := range strings.Lines(clientRes.Body) {
		var frame struct {
			Type     string `json:"type"`
			ThreadID string `json:"threadId"`
			RunID    string `json:"runId"`
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if ok && json.Unmarshal([]byte(data), &frame) == nil {
			runs[frame.Type] = frame.ThreadID + "/" + frame.RunID
		}
	}
	if runs["RUN_STARTED"] != "thread-1/run-1" || runs["RUN_FINISHED"] != "thread-1/run-1" {
		t.Fatalf("AG-UI body doesn't report the client's IDs:\n%s", clientRes.Body)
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

func TestStreamsThatFailRunOnErrorInsteadOfOnFinishOrOnAbort(t *testing.T) {
	var outcomes []string
	var failure error
	record := func(stream *ai.Stream[string]) *ai.Stream[string] {
		outcomes, failure = nil, nil
		return stream.
			OnFinish(func(context.Context, *ai.Response[string]) error {
				outcomes = append(outcomes, "finished")
				return nil
			}).
			OnError(func(_ context.Context, err error) {
				outcomes = append(outcomes, "failed")
				failure = err
			}).
			OnAbort(func(context.Context) {
				outcomes = append(outcomes, "aborted")
			})
	}
	lookup := ai.Function("lookup", "Look up an order", func(context.Context, struct{}) (string, error) {
		return "shipped", nil
	})
	client := newTestClient(t, func(o *laravel.Options) {
		o.Routes = laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/chat", func(r *web.Request) *web.Response {
					return record(ai.Prompt("Where is my order?").Tools(lookup).Stream(r)).AGUI()
				})
			},
		}
	})

	// The provider fails after the first step has streamed...
	fake := aitest.New(client).PreventStrayPrompts()
	fake.Respond(aitest.Call("lookup", nil), aitest.Overloaded())
	client.Get("/chat").AssertStatus(http.StatusOK)
	var overloaded *ai.OverloadedError
	if !slices.Equal(outcomes, []string{"failed"}) || !errors.As(failure, &overloaded) {
		t.Fatalf("provider failure: outcomes = %v, error = %v", outcomes, failure)
	}

	// A step that a middleware's deadline cancels fails too, because the reader is still there...
	timeout := fmt.Errorf("%w: %v", ai.ErrCancelled, context.DeadlineExceeded)
	fake.Respond(aitest.Fail(timeout))
	_, err := record(ai.Prompt("Hi").Stream(client.Context())).Finish()
	if !slices.Equal(outcomes, []string{"failed"}) || !errors.Is(failure, ai.ErrCancelled) || !errors.Is(err, ai.ErrCancelled) {
		t.Fatalf("step timeout: outcomes = %v, error = %v, returned %v", outcomes, failure, err)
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

func TestConversationPersistenceKeepsStorageAndPathAttachmentReferences(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APP_BASE_PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "doc.txt"), []byte("hello attachment"), 0o644); err != nil {
		t.Fatal(err)
	}

	client := newDBTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()
	fake.Respond(
		aitest.Text("Read attachments."),
		aitest.Text("Summarized."),
	)

	if err := storage.From(client.Context()).Put(client.Context(), "invoices/2026-04.pdf", []byte("%PDF-1.4")); err != nil {
		t.Fatalf("storage Put: %v", err)
	}

	alice := ai.OwnerFor("user-alice")
	turn1, err := ai.Prompt("Inspect these").
		ForUser(alice).
		Attach(
			ai.FromStorage("invoices/2026-04.pdf"),
			ai.FromPath("doc.txt"),
			ai.FromBytes([]byte("inline"), "text/plain").Name("note.txt"),
		).
		Run(client.Context())
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}

	assertResolved := func(label string, msg ai.Message) {
		t.Helper()
		var count int
		for _, part := range msg.Parts {
			if part.Kind == ai.PartAttachment && part.Attachment != nil {
				if part.Attachment.Kind != ai.AttachmentBase64 || part.Attachment.Data == "" {
					t.Fatalf("%s: expected resolved base64 attachment, got %+v", label, part.Attachment)
				}
				count++
			}
		}
		if count != 3 {
			t.Fatalf("%s: resolved attachments = %d, want 3", label, count)
		}
	}

	assertResolved("turn 1", fake.Requests()[0].Request.Messages[0])

	stored, err := ai.Conversations().Messages(client.Context(), turn1.ConversationID, alice)
	if err != nil {
		t.Fatalf("stored messages: %v", err)
	}
	var atts []*ai.Attachment
	for _, part := range stored[0].Parts {
		if part.Kind == ai.PartAttachment && part.Attachment != nil {
			atts = append(atts, part.Attachment)
		}
	}
	if len(atts) != 3 {
		t.Fatalf("stored attachments = %d, want 3", len(atts))
	}
	if atts[0].Kind != ai.AttachmentStorage || atts[0].Disk != "local" || atts[0].Path != "invoices/2026-04.pdf" || atts[0].Data != "" {
		t.Fatalf("stored storage attachment = %+v, want kind=storage on the local disk with empty data", atts[0])
	}
	if atts[1].Kind != ai.AttachmentPath || atts[1].Path != "doc.txt" || atts[1].Data != "" {
		t.Fatalf("stored path attachment = %+v, want kind=path with empty data", atts[1])
	}
	if atts[2].Kind != ai.AttachmentBase64 || atts[2].Data == "" {
		t.Fatalf("stored inline attachment = %+v, want kind=base64 with data", atts[2])
	}

	if _, err := ai.Prompt("Summarize them").
		Continue(turn1.ConversationID, alice).
		Run(client.Context()); err != nil {
		t.Fatalf("turn 2: %v", err)
	}

	assertResolved("turn 2", fake.Requests()[1].Request.Messages[0])
}

func TestResumedConversationReplacesMissingFilesWithANote(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APP_BASE_PATH", dir)
	terms := filepath.Join(dir, "terms.txt")
	if err := os.WriteFile(terms, []byte("terms"), 0o644); err != nil {
		t.Fatal(err)
	}

	client := newDBTestClient(t)
	ctx := client.Context()
	fake := aitest.New(client).PreventStrayPrompts()
	fake.Respond(aitest.Text("One."), aitest.Text("Two."), aitest.Text("Three."))
	for _, path := range []string{"invoice.pdf", "kept.pdf"} {
		if err := storage.Put(ctx, path, []byte("contents")); err != nil {
			t.Fatal(err)
		}
	}

	alice := ai.OwnerFor("alice")
	first, err := ai.Prompt("Inspect these.").
		ForUser(alice).
		Attach(ai.FromStorage("invoice.pdf"), ai.FromPath("terms.txt"), ai.FromStorage("kept.pdf")).
		Run(ctx)
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}

	if err := storage.Delete(ctx, "invoice.pdf"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(terms); err != nil {
		t.Fatal(err)
	}
	if _, err := ai.Prompt("Follow up").Continue(first.ConversationID, alice).Run(ctx); err != nil {
		t.Fatalf("turn 2 with missing files: %v", err)
	}

	attachments := func(msg ai.Message) []string {
		var names []string
		for _, part := range msg.Parts {
			if part.Kind == ai.PartAttachment {
				names = append(names, part.Attachment.Filename)
			}
		}
		return names
	}
	history := fake.Requests()[1].Request.Messages[0]
	want := "Inspect these.[The attachment `invoice.pdf` is no longer available.][The attachment `terms.txt` is no longer available.]"
	if got := history.Text(); got != want {
		t.Fatalf("history text = %q, want %q", got, want)
	}
	if got := attachments(history); !slices.Equal(got, []string{"kept.pdf"}) {
		t.Fatalf("history attachments = %q, want only kept.pdf", got)
	}

	// The stored reference is unchanged, so a restored file is sent again.
	if err := storage.Put(ctx, "invoice.pdf", []byte("contents")); err != nil {
		t.Fatal(err)
	}
	if _, err := ai.Prompt("And now?").Continue(first.ConversationID, alice).Run(ctx); err != nil {
		t.Fatalf("turn 3: %v", err)
	}
	if got := attachments(fake.Requests()[2].Request.Messages[0]); !slices.Equal(got, []string{"invoice.pdf", "kept.pdf"}) {
		t.Fatalf("history attachments after restoring = %q", got)
	}

	// A missing file on the new prompt still fails.
	for _, attachment := range []ai.Attachment{ai.FromStorage("missing.pdf"), ai.FromPath("missing.pdf")} {
		_, err := ai.Prompt("Read this.").Continue(first.ConversationID, alice).Attach(attachment).Run(ctx)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("missing %s attachment on a new prompt: err = %v, want fs.ErrNotExist", attachment.Kind, err)
		}
	}
}

func TestPausedConversationStoresAttachmentReferences(t *testing.T) {
	t.Setenv("APP_BASE_PATH", t.TempDir())
	client := newDBTestClient(t)
	ctx := client.Context()
	fake := aitest.New(client).PreventStrayPrompts()
	if err := storage.Put(ctx, "invoice.pdf", []byte("contents")); err != nil {
		t.Fatal(err)
	}

	refund := ai.Function("issue_refund", "Refund", func(context.Context, struct{}) (string, error) {
		return "refunded", nil
	}).NeedsApproval()
	agent := ai.Agent("billing").Tools(refund)
	alice := ai.OwnerFor("alice")

	fake.Respond(aitest.Reply{}.CallWithID("c_1", "issue_refund", nil), aitest.Text("Done."))
	paused, err := agent.Prompt("Refund this.").ForUser(alice).Attach(ai.FromStorage("invoice.pdf")).Run(ctx)
	if err != nil || !paused.AwaitingApproval() {
		t.Fatalf("pause failed: err=%v", err)
	}

	conversation, err := ai.Conversations().Find(ctx, paused.ConversationID, alice)
	if err != nil {
		t.Fatal(err)
	}
	state := *conversation.PendingState
	if strings.Contains(state, "Y29udGVudHM=") || !strings.Contains(state, `"disk":"local"`) {
		t.Fatalf("pending state should reference the file instead of holding its contents: %s", state)
	}

	if _, err := agent.Resume(paused.ConversationID, ai.Approve("c_1"), alice).Run(ctx); err != nil {
		t.Fatalf("resume: %v", err)
	}
	resumed := fake.Requests()[1].Request.Messages[0].Parts[1].Attachment
	if resumed == nil || resumed.Data != "Y29udGVudHM=" {
		t.Fatalf("resumed attachment = %+v, want its contents", resumed)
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

func TestApprovalTokenSealedAgainstTamperingAndConversationIsolation(t *testing.T) {
	client := newDBTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

	ran := false
	refund := ai.Function("issue_refund", "Refund", func(_ context.Context, in struct {
		Amount float64 `json:"amount"`
	}) (string, error) {
		ran = true
		return fmt.Sprintf("refunded %.2f", in.Amount), nil
	}).NeedsApproval()
	agent := ai.Agent("billing").Tools(refund)

	fake.Respond(aitest.Reply{}.CallWithID("c_1", "issue_refund", map[string]any{"amount": 150}))
	paused, err := agent.Prompt("Refund 150").Run(client.Context())
	if err != nil || !paused.AwaitingApproval() {
		t.Fatalf("pause failed: err=%v", err)
	}
	if strings.Contains(paused.ApprovalToken.Data, `"amount":150`) || strings.Contains(paused.ApprovalToken.Data, "issue_refund") {
		t.Fatalf("ApprovalToken should be encrypted, not plain JSON: %q", paused.ApprovalToken.Data)
	}

	tampered := ai.ParseApprovalToken(paused.ApprovalToken.Data + "x")
	_, err = agent.ContinueWith(tampered, ai.Approve("c_1")).Run(client.Context())
	var mismatch *ai.ApprovalMismatchError
	if !errors.As(err, &mismatch) || mismatch.StatusCode() != 409 || ran {
		t.Fatalf("tampered token err=%v ran=%v, want 409 ApprovalMismatchError and ran=false", err, ran)
	}

	alice := ai.OwnerFor("alice")
	fake.Respond(aitest.Reply{}.CallWithID("c_2", "issue_refund", map[string]any{"amount": 200}))
	convPaused, err := agent.Prompt("Refund 200").ForUser(alice).Run(client.Context())
	if err != nil || !convPaused.AwaitingApproval() {
		t.Fatalf("conv pause failed: err=%v", err)
	}
	_, err = agent.ContinueWith(convPaused.ApprovalToken, ai.Approve("c_2")).Run(client.Context())
	if !errors.As(err, &mismatch) || ran {
		t.Fatalf("ContinueWith on stored conversation token err=%v ran=%v, want ApprovalMismatchError", err, ran)
	}
}

func TestResponseToolResultsVercelToolStartAGUIProgressAndErgonomics(t *testing.T) {
	progressTool := ai.Function("run_report", "Run report", func(ctx context.Context, _ struct{}) (map[string]any, error) {
		_ = ai.Progress(ctx, map[string]any{"percent": 40})
		return map[string]any{"rows": 12}, nil
	})
	clientTool := ai.Client("browser_timezone", "Read browser timezone", ai.NoInput)

	client := newTestClient(t, func(o *laravel.Options) {
		o.Routes = laravel.Routes{
			Web: func(route *routing.Router, _ *config.Config) {
				route.Get("/run", func(r *web.Request) *web.Response {
					res, err := ai.Prompt("Run").Tools(progressTool).Run(r)
					if err != nil {
						return web.Fail(err)
					}
					return res.Response()
				})
				route.Get("/vercel-tool", func(r *web.Request) *web.Response {
					return ai.Prompt("Run").Tools(progressTool).Stream(r).Vercel()
				})
				route.Get("/agui-tool", func(r *web.Request) *web.Response {
					return ai.Prompt("Run").Tools(progressTool).Stream(r).AGUI()
				})
			},
		}
	})
	fake := aitest.New(client).PreventStrayPrompts()

	// Response() includes tool_results.
	fake.Respond(
		aitest.Call("run_report", nil),
		aitest.Text("Report done."),
	)
	runRes := client.Get("/run")
	runRes.AssertStatus(http.StatusOK)
	if !strings.Contains(runRes.Body, `"tool_results"`) || !strings.Contains(runRes.Body, `"rows":12`) {
		t.Fatalf("Response() missing tool_results: %s", runRes.Body)
	}

	// Vercel() emits tool-input-start before tool-input-delta and tool-input-available.
	fake.Respond(
		aitest.Reply{}.CallWithID("call_rep", "run_report", map[string]any{}),
		aitest.Text("Done"),
	)
	vRes := client.Get("/vercel-tool")
	vRes.AssertStatus(http.StatusOK)
	startIdx := strings.Index(vRes.Body, `"type":"tool-input-start"`)
	deltaIdx := strings.Index(vRes.Body, `"type":"tool-input-delta"`)
	availIdx := strings.Index(vRes.Body, `"type":"tool-input-available"`)
	if startIdx < 0 || deltaIdx < startIdx || availIdx < startIdx {
		t.Fatalf("Vercel() missing or misordered tool-input-start:\n%s", vRes.Body)
	}

	// AGUI() emits CUSTOM tool_progress event.
	fake.Respond(
		aitest.Reply{}.CallWithID("call_ag", "run_report", map[string]any{}),
		aitest.Text("Done"),
	)
	agRes := client.Get("/agui-tool")
	agRes.AssertStatus(http.StatusOK)
	if !strings.Contains(agRes.Body, `"type":"CUSTOM"`) || !strings.Contains(agRes.Body, `"name":"tool_progress"`) {
		t.Fatalf("AGUI() missing tool_progress CUSTOM frame:\n%s", agRes.Body)
	}

	// PruneMessages preserves the user's request when KeepLastMessages trims tool turns.
	msgs := []ai.Message{
		ai.SystemMessage("You are helpful."),
		ai.UserMessage("Check order 42"),
		{Role: ai.RoleAssistant, Parts: []ai.ContentPart{ai.ToolCallPart(ai.ToolCall{ID: "1", Name: "lookup"})}},
		ai.ToolMessage(ai.ToolResult{CallID: "1", Name: "lookup", Output: jsontext.Value(`{"ok":true}`)}),
		ai.AssistantMessage("Done."),
	}
	pruned := ai.PruneMessages(msgs, ai.PruneOptions{KeepLastMessages: 2})
	if len(pruned) < 3 || pruned[0].Role != ai.RoleSystem || pruned[1].Role != ai.RoleUser || pruned[1].Text() != "Check order 42" {
		t.Fatalf("PruneMessages lost user message: %+v", pruned)
	}

	// Decisions JSON unmarshaling (both object and array) + NoInput client tool.
	var dec ai.Decisions
	if err := json.Unmarshal([]byte(`[{"call_id":"c1","action":"approve"},{"call_id":"c2","action":"deny","reason":"no"}]`), &dec); err != nil {
		t.Fatalf("Decisions array unmarshal: %v", err)
	}
	var decSingle ai.Decisions
	if err := json.Unmarshal([]byte(`{"call_id":"c1","action":"always_approve"}`), &decSingle); err != nil {
		t.Fatalf("Decisions object unmarshal: %v", err)
	}
	if clientTool.Spec().Schema.Raw["type"] != "object" {
		t.Fatalf("NoInput schema = %+v", clientTool.Spec().Schema.Raw)
	}
}

func TestPromptFailedEventAndResolvedPromptingModelAndConversationHelper(t *testing.T) {
	var promptingModel string
	var failedCount atomic.Int32

	dbPath := filepath.Join(t.TempDir(), "conv_helper.sqlite")
	t.Setenv("DATABASE_URL", "sqlite://"+dbPath)
	migs := []db.Migration{{Name: "2026_01_01_000000_create_ai_tables", Run: ai.CreateTables}}
	client := laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver},
		Migrations: migs,
		Listeners: []laravel.Listener{
			laravel.Listen(func(_ context.Context, ev ai.Prompting) error {
				promptingModel = ev.Model
				return nil
			}),
			laravel.Listen(func(_ context.Context, _ ai.PromptFailed) error {
				failedCount.Add(1)
				return nil
			}),
		},
	})
	if _, err := (db.Migrator{DB: db.From(client.Context()), Migrations: migs}).Migrate(client.Context()); err != nil {
		t.Fatal(err)
	}
	fake := aitest.New(client).PreventStrayPrompts()

	// Prompting.Model reports concrete model ID ("anthropic/claude-haiku-5-5"), and PromptFailed fires on error.
	fake.Respond(aitest.RateLimited())
	_, err := ai.Prompt("Fail me").Model(ai.Cheapest).Run(client.Context())
	if err == nil {
		t.Fatal("expected error")
	}
	if promptingModel != "anthropic/claude-haiku-5-5" {
		t.Fatalf("Prompting.Model = %q, want anthropic/claude-haiku-5-5", promptingModel)
	}
	if failedCount.Load() != 1 {
		t.Fatalf("PromptFailed count = %d, want 1", failedCount.Load())
	}

	// Pending.Conversation(id, owner) starts when id=="" and continues when id!="".
	alice := ai.OwnerFor("alice")
	fake.Respond(aitest.Text("First"), aitest.Text("Second"))
	r1, err := ai.Prompt("Hi").Conversation("", alice).Run(client.Context())
	if err != nil || r1.ConversationID == "" {
		t.Fatalf("first Conversation turn failed: err=%v id=%q", err, r1.ConversationID)
	}
	r2, err := ai.Prompt("Again").Conversation(r1.ConversationID, alice).Run(client.Context())
	if err != nil || r2.ConversationID != r1.ConversationID {
		t.Fatalf("second Conversation turn failed: err=%v id=%q", err, r2.ConversationID)
	}
	// Verify usage is recorded only on assistant rows, not duplicated onto user rows.
	rows, err := db.Table("agent_conversation_messages").WhereEq("conversation_id", string(r1.ConversationID)).Get[ai.ConversationMessage](client.Context())
	if err != nil || len(rows) != 4 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	for _, row := range rows {
		if row.Role == ai.RoleUser && row.Usage != nil {
			t.Fatalf("user message row should not duplicate turn usage: %q", *row.Usage)
		}
		if row.Role == ai.RoleAssistant && row.Usage == nil {
			t.Fatal("assistant message row missing turn usage")
		}
	}
}

func TestConversationWindowingPerStepPersistenceHooksAndRepair(t *testing.T) {
	client := newDBTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()
	alice := ai.OwnerFor("alice")

	type lookupIn struct {
		ID string `json:"id"`
	}
	lookup := ai.Function("lookup", "Look up an order.", func(_ context.Context, in lookupIn) (string, error) {
		return "order:" + in.ID, nil
	})

	var hookOrder []string
	agent := ai.Agent("support").
		Tools(lookup).
		OnStart(func(_ context.Context, info ai.StartInfo) error {
			hookOrder = append(hookOrder, "start:"+info.Agent)
			return nil
		}).
		OnStepStart(func(_ context.Context, step *ai.PendingStep) error {
			hookOrder = append(hookOrder, fmt.Sprintf("step_start:%d", step.StepNumber))
			return nil
		}).
		OnToolStart(func(_ context.Context, call ai.ToolCall) error {
			hookOrder = append(hookOrder, "tool_start:"+call.Name)
			return nil
		}).
		OnToolFinish(func(_ context.Context, call ai.ToolCall, _ ai.ToolResult) error {
			hookOrder = append(hookOrder, "tool_finish:"+call.Name)
			return nil
		})

	fake.Respond(
		aitest.Call("lookup", map[string]any{"id": "42"}),
		aitest.Overloaded(),
	)
	_, err := agent.Prompt("Check order 42").ForUser(alice).Run(client.Context())
	if err == nil {
		t.Fatal("expected step 2 overload error")
	}
	fake.AssertToolCalled("lookup")
	fake.AssertAgentToolCalled("support", "lookup")
	wantHooks := []string{"start:support", "step_start:1", "tool_start:lookup", "tool_finish:lookup", "step_start:2"}
	if !slices.Equal(hookOrder, wantHooks) {
		t.Fatalf("hookOrder = %v, want %v", hookOrder, wantHooks)
	}

	convs, err := ai.Conversations().ListFor(client.Context(), alice, 10)
	if err != nil || len(convs) != 1 {
		t.Fatalf("expected 1 persisted conversation after mid-run failure, got %d (err=%v)", len(convs), err)
	}
	convID := convs[0].ID
	rows, err := db.Table("agent_conversation_messages").
		WhereEq("conversation_id", string(convID)).
		OrderBy("created_at").
		OrderBy("id").
		Get[ai.ConversationMessage](client.Context())
	if err != nil || len(rows) != 3 {
		t.Fatalf("expected 3 persisted messages (user + assistant + tool) after step 2 failure, got %d (err=%v)", len(rows), err)
	}
	if rows[1].Role != ai.RoleAssistant || rows[1].Status != ai.MessageStatusFailed {
		t.Fatalf("assistant row status = %q, want %q", rows[1].Status, ai.MessageStatusFailed)
	}

	// The one-message window starts with a tool result whose call fell outside the window.
	fake.Respond(aitest.Text("Fresh turn."))
	_, err = agent.Prompt("Next question").
		Continue(convID, alice).
		MaxConversationMessages(1).
		Run(client.Context())
	if err != nil {
		t.Fatalf("windowed resume failed: %v", err)
	}
	requests := fake.Requests()
	lastReq := requests[len(requests)-1].Request
	if len(lastReq.Messages) != 1 || lastReq.Messages[0].Role != ai.RoleUser {
		t.Fatalf("expected orphan tool message trimmed leaving only new user prompt, got %+v", lastReq.Messages)
	}

	fake.Respond(aitest.Call("nonexistent_tool", nil))
	_, err = ai.Prompt("Call bad tool").Tools(lookup).Run(client.Context())
	var noSuch *ai.NoSuchToolError
	if !errors.As(err, &noSuch) || noSuch.Name != "nonexistent_tool" {
		t.Fatalf("expected *ai.NoSuchToolError when RepairUnknownTools is false, got %v", err)
	}

	fake.Respond(
		aitest.Call("nonexistent_tool", nil),
		aitest.Call("lookup", map[string]any{"id": "99"}),
		aitest.Text("Fixed."),
	)
	repairedRes, err := ai.Prompt("Call bad tool with repair").
		Tools(lookup).
		RepairUnknownTools(true).
		Run(client.Context())
	if err != nil || repairedRes.Text != "Fixed." {
		t.Fatalf("RepairUnknownTools(true) failed: res=%+v err=%v", repairedRes, err)
	}
	requests = fake.Requests()
	step2Msgs := requests[len(requests)-2].Request.Messages
	foundAvailable := false
	for _, m := range step2Msgs {
		if m.Role == ai.RoleTool && strings.Contains(string(m.ToolResults()[0].Output), "available tools: lookup") {
			foundAvailable = true
		}
	}
	if !foundAvailable {
		t.Fatalf("expected repair tool result listing available tools, got %+v", step2Msgs)
	}
}

func TestFakeEmbeddingDimensionsAndSeed(t *testing.T) {
	v1 := aitest.FakeEmbedding(8)
	v2 := aitest.FakeEmbeddingFor("doc-1", 8)
	v3 := aitest.FakeEmbeddingFor("doc-1", 8)
	if len(v1) != 8 || !slices.Equal(v2, v3) {
		t.Fatalf("FakeEmbedding helpers inconsistent: len=%d equal=%v", len(v1), slices.Equal(v2, v3))
	}
}

func TestClassificationReplyShortcuts(t *testing.T) {
	client := newTestClient(t)
	clsFake := aitest.FakeClassification(client).PreventStray()
	clsFake.Respond(
		aitest.NewClassificationReply().Decide(0.91),
		aitest.NewClassificationReply().Choose("billing", 0.87),
		aitest.NewClassificationReply().ChoiceProbabilities("team", map[string]float64{"sales": 0.2, "support": 0.8}),
		aitest.NewClassificationReply().Rate(3.0, 0.1, 0.2, 0.7),
	)
	decRes, err := ai.Classify("Refund?").Decide("Is refund?").Run(client.Context())
	if err != nil || !decRes.Result.IsTrue() {
		t.Fatalf("Decide reply failed: %+v %v", decRes, err)
	}
	chRes, err := ai.Classify("Invoice").Choose("Category?", "billing", "sales").Run(client.Context())
	if err != nil || chRes.Result.Choice != "billing" {
		t.Fatalf("Choose reply failed: %+v %v", chRes, err)
	}
	cpRes, err := ai.Classify("Help").ChoiceKeys("team", "Route", "sales", "support").Run(client.Context())
	if err != nil {
		t.Fatalf("ChoiceProbabilities failed: %v", err)
	}
	teamAns, err := cpRes.Choice("team")
	if err != nil || teamAns.Choice != "support" || teamAns.Probabilities["sales"] != 0.2 {
		t.Fatalf("ChoiceProbabilities answer = %+v err=%v", teamAns, err)
	}
	rtRes, err := ai.Classify("Great").Rate("Quality?", "Low", "Med", "High").Run(client.Context())
	if err != nil || rtRes.Result.Score != 3.0 {
		t.Fatalf("Rate reply failed: %+v %v", rtRes, err)
	}
}

func TestToolWithSchemaUpdatesValidation(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

	// FunctionTool.WithSchema: override strict struct tag (min_len=5) with relaxed schema (minLength=2).
	type codeIn struct {
		Code string `json:"code" ai:"min_len=5"`
	}
	var gotCode string
	fnTool := ai.Function("check_code", "Check code", func(_ context.Context, in codeIn) (string, error) {
		gotCode = in.Code
		return "ok:" + in.Code, nil
	}).WithSchema(ai.Schema{
		Raw: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"code": map[string]any{"type": "string", "minLength": 2},
			},
			"required": []string{"code"},
		},
	})

	fake.Respond(
		aitest.Call("check_code", map[string]any{"code": "AB"}),
		aitest.Text("done"),
	)
	res, err := ai.Prompt("Check AB").Tools(fnTool).Run(client.Context())
	if err != nil || gotCode != "AB" || res.ToolResults[0].IsError {
		t.Fatalf("FunctionTool.WithSchema did not apply relaxed validation: err=%v gotCode=%q results=%+v", err, gotCode, res.ToolResults)
	}

	// DynamicTool.WithSchema: tightening schema must reject inputs that violate the new schema.
	var dynCalled bool
	dynTool := ai.Dynamic("dyn_code", "Dynamic code", ai.NoInput, func(_ context.Context, _ jsontext.Value) (any, error) {
		dynCalled = true
		return "ok", nil
	}).WithSchema(ai.Schema{
		Raw: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"code": map[string]any{"type": "string", "minLength": 4},
			},
			"required": []string{"code"},
		},
	})

	fake.Respond(
		aitest.Call("dyn_code", map[string]any{"code": "AB"}),
		aitest.Text("rejected"),
	)
	res2, err := ai.Prompt("Run dyn").Tools(dynTool).Run(client.Context())
	if err != nil {
		t.Fatalf("DynamicTool.WithSchema run failed: %v", err)
	}
	if dynCalled || len(res2.ToolResults) != 1 || !res2.ToolResults[0].IsError {
		t.Fatalf("DynamicTool.WithSchema should have rejected short code: called=%v results=%+v", dynCalled, res2.ToolResults)
	}
}

func TestStepMiddlewareFilteredToolsAreNotExecuted(t *testing.T) {
	client := newTestClient(t)
	fake := aitest.New(client).PreventStrayPrompts()

	var refundCalls int
	lookup := ai.Dynamic("lookup_order", "Look up an order", ai.NoInput, func(_ context.Context, _ jsontext.Value) (any, error) {
		return "Order #42", nil
	})
	refund := ai.Dynamic("refund_order", "Refund an order", ai.NoInput, func(_ context.Context, _ jsontext.Value) (any, error) {
		refundCalls++
		return "Refunded", nil
	}).NeedsApproval()

	dropRefund := ai.Middleware{
		Step: func(ctx context.Context, ps *ai.PendingStep, next ai.NextStep) (ai.StepOutcome, error) {
			ps.Tools = []ai.Tool{lookup}
			return next(ctx, ps)
		},
	}

	fake.Respond(aitest.Call("refund_order", nil))
	_, err := ai.Prompt("Where is order #42?").
		Tools(lookup, refund).
		Use(dropRefund).
		Run(client.Context())
	var noSuch *ai.NoSuchToolError
	if !errors.As(err, &noSuch) || noSuch.Name != "refund_order" {
		t.Fatalf("expected *ai.NoSuchToolError for refund_order, got %v", err)
	}
	if refundCalls != 0 {
		t.Fatalf("refund_order should not have run, got %d calls", refundCalls)
	}

	fake.Respond(
		aitest.Call("refund_order", nil),
		aitest.Text("Cannot refund on this step."),
	)
	res, err := ai.Prompt("Where is order #42?").
		Tools(lookup, refund).
		Use(dropRefund).
		RepairUnknownTools(true).
		Run(client.Context())
	if err != nil {
		t.Fatalf("RepairUnknownTools(true) failed: %v", err)
	}
	if refundCalls != 0 || res.Text != "Cannot refund on this step." {
		t.Fatalf("unexpected recovery result: calls=%d text=%q", refundCalls, res.Text)
	}
	if len(res.Steps) == 0 || len(res.Steps[0].ToolResults) != 1 || !res.Steps[0].ToolResults[0].IsError {
		t.Fatalf("expected failed tool result on step 1, got %+v", res.Steps)
	}
	if got := string(res.Steps[0].ToolResults[0].Output); !strings.Contains(got, "available tools: lookup_order") {
		t.Fatalf("expected available tools to list only lookup_order, got %s", got)
	}
}
