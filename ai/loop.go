package ai

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"go.laravel.com/db"
	"go.laravel.com/internal/scope"
	"go.laravel.com/str"
)

type streamEmitter[T any] func(ev StreamEvent[T]) bool

type failoverState struct {
	positions   map[*ProviderTarget]int
	hasRunTools bool
}

// Failover copies its targets, so a step override has its own chain identity.
func (t ProviderTarget) chainID() *ProviderTarget {
	if len(t.failover) == 0 {
		return nil
	}
	return &t.failover[0]
}

func executeRun[T any](
	ctx context.Context,
	cfg runConfig,
	schema *Schema,
	emit streamEmitter[T],
) (resp *Response[T], retErr error) {
	reg := From(ctx)
	invocationID := str.UUID7()
	runStart := time.Now()
	maxSteps := cfg.maxSteps
	if maxSteps < 1 {
		maxSteps = defaultMaxSteps
	}
	if !cfg.maxStepsExplicit && cfg.repairUnknownTools {
		maxSteps++
	}

	ctx, runSpan := startSpan(ctx, "ai.agent.run",
		attribute.String("gen_ai.operation.name", "invoke_agent"),
		attribute.String("gen_ai.agent.name", cfg.agentName),
	)
	defer func() {
		if resp != nil {
			endSpan(runSpan, retErr,
				attribute.String("gen_ai.system", resp.Provider),
				attribute.String("gen_ai.response.model", resp.Model),
				attribute.Int64("gen_ai.usage.input_tokens", int64(resp.Usage.InputTokens)),
				attribute.Int64("gen_ai.usage.output_tokens", int64(resp.Usage.OutputTokens)),
			)
		} else {
			endSpan(runSpan, retErr)
		}
	}()

	var (
		messages         []Message
		steps            []Step
		totalUsage       Usage
		allToolCalls     []ToolCall
		allToolResults   []ToolResult
		allCitations     []Citation
		pendingApprovals []PendingApproval
		children         []pausedAgent
		autoApproved     = map[string]bool{}
		conversationID   = cfg.conversationID
		isNewConv        bool
		persistedCount   int
		assistantID      string
		failover         = failoverState{positions: make(map[*ProviderTarget]int)}
		resumingState    *pausedApprovalState
		conversation     Conversation
		pendingState     *string
		pausedID         string
		owners           []Owner
		lastProvider     string
		lastModel        string
		lastResponseID   string
	)

	if cfg.remember && conversationID != "" {
		if cfg.owner != nil && cfg.owner.UserID != "" {
			owners = []Owner{*cfg.owner}
		}
		var err error
		conversation, err = (ConversationStore{}).Find(db.Writer(ctx), conversationID, owners...)
		if err != nil {
			return nil, err
		}
		pendingState = conversation.PendingState
	}

	if cfg.resumeDecisions != nil {
		var state pausedApprovalState
		var err error
		if cfg.resumeFromConv && conversationID != "" {
			state, err = conversation.pendingApproval(db.Writer(ctx))
		} else if cfg.approvalToken != nil && pendingState == nil {
			state, err = decodeApprovalToken(ctx, *cfg.approvalToken)
			if err == nil && state.ConversationID != "" {
				err = &ApprovalMismatchError{
					Message: fmt.Sprintf("approval token belongs to stored conversation %q; resume it with Resume(conversationID, decisions, owner)", state.ConversationID),
				}
			}
		} else {
			err = &ApprovalMismatchError{Message: "Resume requires an ApprovalToken or ConversationID"}
		}
		if err != nil {
			return nil, err
		}
		resumingState = &state
		pausedID = state.AssistantID
		messages = cloneMessages(state.Messages)
		persistedCount = len(messages)
		steps = slices.Clone(state.Steps)
		totalUsage = state.Usage
		failover.hasRunTools = state.HasRunTools
		failover.positions[cfg.provider.chainID()] = state.FailoverIndex
		for _, name := range state.AutoApproved {
			autoApproved[name] = true
		}
	} else {
		hasNewPrompt := cfg.prompt != "" || len(cfg.attachments) > 0
		if cfg.remember && conversationID != "" {
			if pendingState != nil {
				state, err := conversation.pendingApproval(db.Writer(ctx))
				if err != nil {
					return nil, err
				}
				pausedID = state.AssistantID
				if !hasNewPrompt {
					return nil, &ApprovalMismatchError{Message: "conversation is awaiting tool approvals"}
				}
			}
			loaded, err := (ConversationStore{}).RecentMessages(db.Writer(ctx), conversationID, cfg.maxConversationMessages, owners...)
			if err != nil {
				return nil, err
			}
			messages = append(messages, loaded...)
			persistedCount = len(messages)
			if pendingState != nil {
				messages = denyUnansweredCalls(messages)
			}
		} else if cfg.remember && conversationID == "" {
			conversationID = NewConversationID()
			isNewConv = true
		}

		if len(cfg.messages) > 0 {
			history := cloneMessages(cfg.messages)
			if hasNewPrompt {
				history = denyUnansweredCalls(history)
			}
			messages = append(messages, history...)
		}
		if hasNewPrompt {
			messages = append(messages, UserMessage(cfg.prompt, cfg.attachments...))
		}
	}

	if err := resolveStoredAttachments(ctx, messages[:persistedCount], reg.basePath); err != nil {
		return nil, err
	}
	if err := resolveMessageAttachments(ctx, messages[persistedCount:], reg.basePath); err != nil {
		return nil, err
	}

	flushConversation := func(flushCtx context.Context, stepUsage Usage, status MessageStatus) error {
		if !cfg.remember || !hasDatabaseScope(flushCtx) {
			return nil
		}
		if isNewConv {
			title := cfg.conversationTitle
			if title == "" {
				title = defaultConversationTitle(cfg.prompt)
			}
			if err := createConversationRow(flushCtx, conversationID, cfg.owner, cfg.agentName, title); err != nil {
				return err
			}
			isNewConv = false
		}
		if len(messages) > persistedCount {
			savedID, err := appendConversationMessages(
				flushCtx,
				conversationID,
				cfg.owner,
				cfg.agentName,
				messages[persistedCount:],
				stepUsage,
				cfg.meta,
				status,
			)
			if savedID != "" && len(steps) > 0 {
				assistantID = savedID
			}
			if err != nil {
				return err
			}
			persistedCount = len(messages)
		}
		return nil
	}

	finishApproval := func(ctx context.Context) error {
		err := db.Transaction(ctx, func(ctx context.Context) error {
			if err := replaceConversationPendingState(ctx, conversationID, pendingState, nil); err != nil {
				return err
			}
			if err := markAssistantStatus(ctx, conversationID, pausedID, MessageStatusCompleted); err != nil {
				return err
			}
			return flushConversation(ctx, Usage{}, MessageStatusCompleted)
		})
		if err == nil {
			pendingState = nil
		}
		return err
	}

	toolIndex := indexTools(cfg.tools)

	initialProviderName := cfg.provider.name
	initialModelName := cfg.model.String()
	initialIndex := failover.positions[cfg.provider.chainID()]
	cands, err := reg.resolveTargets(cfg.provider, cfg.model)
	if initialIndex != 0 && (initialIndex < 0 || initialIndex >= len(cands)) {
		return nil, &ApprovalMismatchError{Message: "the pending approval's failover target is no longer configured"}
	}
	if err == nil {
		initial := cands[initialIndex]
		initialProviderName = initial.provider.Name()
		initialModelName = resolveModelString(initial.provider, initial.model)
	}
	if initialProviderName == "" {
		initialProviderName = reg.Default()
	}
	dispatchEvent(ctx, Prompting{
		InvocationID: invocationID,
		Agent:        cfg.agentName,
		Provider:     initialProviderName,
		Model:        initialModelName,
		Prompt:       cfg.prompt,
	})
	for _, hook := range cfg.onStart {
		if err := hook(ctx, StartInfo{
			InvocationID: invocationID,
			Agent:        cfg.agentName,
			Provider:     initialProviderName,
			Model:        initialModelName,
		}); err != nil {
			return nil, err
		}
	}
	defer func() {
		if retErr != nil {
			// An approval that's still claimed keeps its status until someone reconciles it.
			if pendingState == nil {
				_ = markAssistantStatus(context.WithoutCancel(ctx), conversationID, assistantID, MessageStatusFailed)
			}
			prov := lastProvider
			if prov == "" {
				prov = initialProviderName
			}
			mod := lastModel
			if mod == "" {
				mod = initialModelName
			}
			dispatchEvent(context.WithoutCancel(ctx), PromptFailed{
				InvocationID: invocationID,
				Agent:        cfg.agentName,
				Provider:     prov,
				Model:        mod,
				Usage:        totalUsage,
				Steps:        len(steps),
				Err:          retErr,
				Duration:     time.Since(runStart),
			})
		}
	}()
	if pendingState != nil && resumingState == nil {
		if err := finishApproval(ctx); err != nil {
			return nil, err
		}
	} else if err := flushConversation(ctx, Usage{}, MessageStatusCompleted); err != nil {
		return nil, err
	}
	if emit != nil {
		if !emit(StreamEvent[T]{
			Kind:           StreamEventStart,
			InvocationID:   invocationID,
			Agent:          cfg.agentName,
			ConversationID: conversationID,
		}) {
			return nil, ErrCancelled
		}
	}

	runTools := func(stepNum int, tasks []toolTask, tools map[string]toolDefinition) ([]ToolResult, error) {
		var ready []*toolTask
		for i := range tasks {
			if tasks[i].result.CallID == "" && len(tasks[i].pending) == 0 {
				ready = append(ready, &tasks[i])
			}
		}
		if len(ready) > 0 {
			failover.hasRunTools = true
		}
		err := executeLocalTools(ctx, reg, &cfg, invocationID, stepNum, ready, tools, emit)
		if err != nil && pendingState == nil {
			return nil, err
		}
		var results []ToolResult
		for _, task := range tasks {
			if !task.token.IsZero() {
				// Provider call IDs are local to a child, so two children may use the same ID.
				child := pausedAgent{Call: task.call, Token: task.token, IDs: make(map[string]string)}
				for _, p := range task.pending {
					id := str.UUID7()
					child.IDs[id] = p.CallID
					p.CallID = id
					pendingApprovals = append(pendingApprovals, p)
					if emit != nil {
						call := ToolCall{ID: id, Name: p.ToolName, Arguments: p.Arguments}
						emit(toolCallEvent[T](invocationID, call))
					}
				}
				children = append(children, child)
				continue
			}
			if len(task.pending) > 0 {
				pendingApprovals = append(pendingApprovals, task.pending...)
				continue
			}
			res := task.result
			if res.CallID == "" {
				res = ToolResult{
					CallID:  task.call.ID,
					Name:    task.call.Name,
					IsError: true,
					Output:  jsontext.Value(`{"error":"Tool execution was interrupted."}`),
				}
			}
			results = append(results, res)
		}
		if len(results) > 0 {
			messages = append(messages, ToolMessage(results...))
			allToolResults = append(allToolResults, results...)
		}
		if pendingState != nil && len(pendingApprovals) == 0 {
			if saveErr := finishApproval(context.WithoutCancel(ctx)); saveErr != nil {
				return nil, errors.Join(err, saveErr)
			}
		}
		if emit != nil && err == nil {
			for _, res := range results {
				emit(StreamEvent[T]{Kind: StreamEventToolResult, InvocationID: invocationID, CallID: res.CallID, ToolName: res.Name, ToolResult: &res})
			}
		}
		return results, err
	}

	var resumeErr error
	// A missing decision must stop the whole batch before any tool has side effects.
	if resumingState != nil {
		tasks, err := resumingState.preflight(*cfg.resumeDecisions, autoApproved)
		if err != nil {
			return nil, err
		}

		if pendingState != nil {
			// Keep the snapshot for reconciliation if the process dies during a tool call.
			running := `{"running":` + *pendingState + `}`
			if err := replaceConversationPendingState(ctx, conversationID, pendingState, &running); err != nil {
				return nil, err
			}
			pendingState = &running
		}
		// Only the request that claimed the approval may change its reply's status.
		assistantID = pausedID

		results, err := runTools(resumingState.StepNumber, tasks, toolIndex)
		if err != nil && len(pendingApprovals) == 0 {
			return nil, err
		}
		resumeErr = err
		if len(steps) > 0 {
			last := &steps[len(steps)-1]
			last.ToolResults = append(last.ToolResults, results...)
		}
	}

	var (
		finalText    string
		finalReason  string
		finishReason = FinishStop
		stoppedBy    = StoppedNatural
		outputVal    T
	)

	recordStep := func(step Step) {
		lastProvider = step.Provider
		lastModel = step.Model
		lastResponseID = step.ResponseID
		totalUsage = totalUsage.Add(step.Usage)
		finishReason = step.FinishReason
		finalText = step.Text
		finalReason = step.Reasoning
		allCitations = append(allCitations, step.Citations...)
	}

	finishStep := func(step Step) error {
		for _, hook := range cfg.onStepFinish {
			if err := hook(ctx, step); err != nil {
				return err
			}
		}
		if emit != nil {
			emit(StreamEvent[T]{Kind: StreamEventStepFinish, InvocationID: invocationID, Step: &step})
		}
		return nil
	}

	for stepNum := len(steps) + 1; len(pendingApprovals) == 0; stepNum++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCancelled, err)
		}
		if stepNum > maxSteps {
			return nil, &TooManyStepsError{Agent: cfg.agentName, MaxSteps: maxSteps}
		}

		if steered := cfg.steering.drain(); len(steered) > 0 {
			if err := resolveMessageAttachments(ctx, steered, reg.basePath); err != nil {
				return nil, err
			}
			messages = append(messages, steered...)
		}
		if cfg.steeringFn != nil {
			injected, err := cfg.steeringFn(ctx, stepNum)
			if err != nil {
				return nil, err
			}
			if len(injected) > 0 {
				if err := resolveMessageAttachments(ctx, injected, reg.basePath); err != nil {
					return nil, err
				}
				messages = append(messages, injected...)
			}
		}

		pending := &PendingStep{
			StepNumber:           stepNum,
			Agent:                cfg.agentName,
			Provider:             cfg.provider,
			Model:                cfg.model,
			Instructions:         cfg.instructions,
			Messages:             cloneMessages(messages),
			Tools:                slices.Clone(cfg.tools),
			ToolChoice:           cfg.toolChoice,
			Temperature:          cfg.temperature,
			TopP:                 cfg.topP,
			MaxOutputTokens:      cfg.maxOutputTokens,
			StopSequences:        slices.Clone(cfg.stopSequences),
			Seed:                 cfg.seed,
			Reasoning:            cfg.reasoning,
			CacheInstructions:    cfg.cacheInstructions,
			CacheToolDefinitions: cfg.cacheToolDefinitions,
			ProviderOptions:      maps.Clone(cfg.providerOptions),
			Headers:              maps.Clone(cfg.headers),
			Timeout:              cfg.timeout,
			PreviousSteps:        slices.Clone(steps),
			TotalUsage:           totalUsage,
		}

		for _, prep := range cfg.prepareSteps {
			if err := prep(ctx, pending); err != nil {
				return nil, err
			}
		}

		for _, hook := range cfg.onStepStart {
			if err := hook(ctx, pending); err != nil {
				return nil, err
			}
		}

		var sent *PendingStep
		next := func(sCtx context.Context, ps *PendingStep) (StepOutcome, error) {
			sent = new(*ps)
			return runProviderStep[T](sCtx, reg, invocationID, ps, schema, failover, emit)
		}
		for i := len(cfg.middlewares) - 1; i >= 0; i-- {
			mw := cfg.middlewares[i].Step
			if mw == nil {
				continue
			}
			prev := next
			next = func(sCtx context.Context, ps *PendingStep) (StepOutcome, error) {
				return mw(sCtx, ps, prev)
			}
		}

		outcome, err := next(ctx, pending)
		if err != nil {
			return nil, err
		}

		if sent != nil {
			pending = sent
		}
		activeTools := pending.Tools
		stepToolIndex := indexTools(activeTools)

		step := outcome.Step
		if sent == nil && emit != nil && !emit.cachedStep(invocationID, step) {
			return nil, ErrCancelled
		}
		recordStep(step)

		if len(step.ToolCalls) == 0 && step.FinishReason != FinishContinue {
			steps = append(steps, step)
			if err := finishStep(step); err != nil {
				return nil, err
			}

			answerUsage := step.Usage
			if schema != nil {
				decoded, repair, err := decodeOrRepairOutput[T](
					ctx, reg, invocationID, pending, schema, &step, failover, emit,
				)
				if err != nil {
					return nil, err
				}
				if repair != nil {
					step = repair.Step
					recordStep(step)
					steps = append(steps, step)
					answerUsage = answerUsage.Add(step.Usage)
				}
				outputVal = decoded
			} else {
				outputVal = assignStringOutput[T](finalText)
			}

			messages = append(messages, buildAssistantMessage(step))
			if outcome.Action.stop {
				stoppedBy = StoppedMiddleware
			} else {
				stoppedBy = StoppedNatural
			}
			if err := flushConversation(ctx, answerUsage, MessageStatusCompleted); err != nil {
				return nil, err
			}
			break
		}

		resolvedCalls := make([]ToolCall, len(step.ToolCalls))
		tasks := make([]toolTask, len(step.ToolCalls))
		hasClientCall := false

		for i, tc := range step.ToolCalls {
			repaired, preErr, isClient, err := validateOrRepairToolCall(
				ctx, tc, stepToolIndex, activeTools, stepNum, cfg.repairToolCall, cfg.repairUnknownTools, stepNum >= maxSteps,
			)
			if err != nil {
				return nil, err
			}
			resolvedCalls[i] = repaired
			tasks[i].call = repaired
			if preErr != nil {
				tasks[i].result = *preErr
			} else if isClient {
				hasClientCall = true
			}
		}
		step.ToolCalls = resolvedCalls
		allToolCalls = append(allToolCalls, resolvedCalls...)
		messages = append(messages, buildAssistantMessage(step))

		if hasClientCall {
			steps = append(steps, step)
			if err := finishStep(step); err != nil {
				return nil, err
			}
			stoppedBy = StoppedToolWithoutExecute
			break
		}

		// Repairs can change the arguments that determine whether a call needs approval.
		for i, tc := range resolvedCalls {
			if tasks[i].result.IsError || autoApproved[tc.Name] {
				continue
			}
			needs, err := checkNeedsApproval(ctx, stepToolIndex[tc.Name], tc)
			if err != nil {
				return nil, err
			}
			if needs {
				tasks[i].pending = []PendingApproval{{CallID: tc.ID, ToolName: tc.Name, Arguments: tc.Arguments}}
			}
		}

		step.ToolResults, err = runTools(stepNum, tasks, stepToolIndex)
		if err != nil {
			return nil, err
		}
		steps = append(steps, step)
		if len(pendingApprovals) == 0 {
			if err := flushConversation(ctx, step.Usage, MessageStatusCompleted); err != nil {
				return nil, err
			}
		}
		if err := finishStep(step); err != nil {
			return nil, err
		}
		if len(pendingApprovals) > 0 {
			break
		}
		if outcome.Action.stop {
			stoppedBy = StoppedMiddleware
			if schema == nil {
				outputVal = assignStringOutput[T](finalText)
			}
			break
		}
		if anyStopTriggered(cfg.stopWhen, steps) {
			stoppedBy = StoppedCondition
			if schema == nil {
				outputVal = assignStringOutput[T](finalText)
			}
			break
		}
	}

	var token ApprovalToken
	if len(pendingApprovals) > 0 {
		stoppedBy = StoppedAwaitingApproval
		step := steps[len(steps)-1]
		lastProvider, lastModel, lastResponseID = step.Provider, step.Model, step.ResponseID
		finalText, finalReason, finishReason = step.Text, step.Reasoning, step.FinishReason
		pauseState := pausedApprovalState{
			Agent:          cfg.agentName,
			ConversationID: conversationID,
			Messages:       messages,
			Pending:        pendingApprovals,
			Children:       children,
			HasRunTools:    failover.hasRunTools,
			FailoverIndex:  failover.positions[cfg.provider.chainID()],
			StepNumber:     len(steps),
			Steps:          steps,
			Usage:          totalUsage,
			AutoApproved:   slices.Sorted(maps.Keys(autoApproved)),
			Provider:       lastProvider,
			Model:          lastModel,
		}
		var err error
		token, err = encodeApprovalToken(ctx, pauseState)
		if err != nil {
			return nil, err
		}
		if cfg.remember && conversationID != "" && hasDatabaseScope(ctx) {
			err = db.Transaction(context.WithoutCancel(ctx), func(ctx context.Context) error {
				if err := flushConversation(ctx, step.Usage, MessageStatusAwaitingApproval); err != nil {
					return err
				}
				pauseState.AssistantID = assistantID
				return saveConversationPendingState(ctx, conversationID, pendingState, pauseState)
			})
			if err != nil || resumeErr != nil {
				return nil, errors.Join(resumeErr, err)
			}
		}

		dispatchEvent(ctx, ApprovalRequested{
			InvocationID:   invocationID,
			Agent:          cfg.agentName,
			ConversationID: conversationID,
			Approvals:      pendingApprovals,
		})
		if emit != nil {
			emit(StreamEvent[T]{
				Kind:             StreamEventApprovalRequest,
				InvocationID:     invocationID,
				PendingApprovals: pendingApprovals,
				ApprovalToken:    token,
			})
		}
	} else if err := flushConversation(ctx, Usage{}, MessageStatusCompleted); err != nil {
		return nil, err
	}

	result := &Response[T]{
		PendingApprovals: pendingApprovals,
		ApprovalToken:    token,
		Output:           outputVal,
		Text:             finalText,
		Reasoning:        finalReason,
		Usage:            totalUsage,
		Steps:            steps,
		ToolCalls:        allToolCalls,
		ToolResults:      allToolResults,
		Citations:        allCitations,
		Messages:         messages,
		FinishReason:     finishReason,
		StoppedBy:        stoppedBy,
		Provider:         lastProvider,
		Model:            lastModel,
		ResponseID:       lastResponseID,
		ConversationID:   conversationID,
	}

	dispatchEvent(ctx, Prompted{
		AwaitingApproval: result.AwaitingApproval(),
		InvocationID:     invocationID,
		Agent:            cfg.agentName,
		Provider:         lastProvider,
		Model:            lastModel,
		Usage:            totalUsage,
		Steps:            len(steps),
		StoppedBy:        stoppedBy,
		Duration:         time.Since(runStart),
	})
	if emit != nil {
		emit(StreamEvent[T]{Kind: StreamEventFinish, InvocationID: invocationID, Response: result})
	}

	return result, nil
}

func (emit streamEmitter[T]) cachedStep(invocationID string, step Step) bool {
	if !emit(StreamEvent[T]{
		Kind:         StreamEventStepStart,
		InvocationID: invocationID,
		StepNumber:   step.Number,
		Provider:     step.Provider,
		Model:        step.Model,
	}) {
		return false
	}

	part := func(text string, start, delta, end StreamEventKind) bool {
		if text == "" {
			return true
		}
		return emit(StreamEvent[T]{Kind: start, InvocationID: invocationID}) &&
			emit(StreamEvent[T]{Kind: delta, InvocationID: invocationID, Delta: text}) &&
			emit(StreamEvent[T]{Kind: end, InvocationID: invocationID})
	}
	if !part(step.Reasoning, StreamEventReasoningStart, StreamEventReasoningDelta, StreamEventReasoningEnd) ||
		!part(step.Text, StreamEventTextStart, StreamEventTextDelta, StreamEventTextEnd) {
		return false
	}

	for _, citation := range step.Citations {
		if !emit(StreamEvent[T]{Kind: StreamEventCitation, InvocationID: invocationID, Citation: &citation}) {
			return false
		}
	}
	for _, call := range step.ToolCalls {
		if !emit(toolCallEvent[T](invocationID, call)) {
			return false
		}
	}
	return true
}

func toolCallEvent[T any](invocationID string, call ToolCall) StreamEvent[T] {
	return StreamEvent[T]{
		Kind:         StreamEventToolCall,
		InvocationID: invocationID,
		CallID:       call.ID,
		ToolName:     call.Name,
		ToolCall:     &call,
	}
}

func runProviderStep[T any](
	ctx context.Context,
	reg *Registry,
	invocationID string,
	ps *PendingStep,
	schema *Schema,
	failover failoverState,
	emit streamEmitter[T],
) (StepOutcome, error) {
	candidates, err := reg.resolveTargets(ps.Provider, ps.Model)
	if err != nil {
		return StepOutcome{}, err
	}

	chain := ps.Provider.chainID()
	candidates = candidates[failover.positions[chain]:]

	// A second provider could repeat a tool's side effects.
	if failover.hasRunTools && len(candidates) > 1 {
		candidates = candidates[:1]
	}

	toolSpecs := make([]ToolSpec, 0, len(ps.Tools))
	for _, t := range ps.Tools {
		if t == nil {
			continue
		}
		toolSpecs = append(toolSpecs, t.Spec())
	}

	var lastErr error
	for idx, cand := range candidates {
		modelID := resolveModelString(cand.provider, cand.model)
		headers := maps.Clone(ps.Headers)
		if len(cand.headers) > 0 {
			if headers == nil {
				headers = map[string]string{}
			}
			maps.Copy(headers, cand.headers)
		}

		options := ps.ProviderOptions
		if len(cand.options) > 0 {
			maps.Copy(cand.options, ps.ProviderOptions)
			options = cand.options
		}

		req := TextRequest{
			Model:                modelID,
			Instructions:         ps.Instructions,
			Messages:             ps.Messages,
			Tools:                toolSpecs,
			ToolChoice:           ps.ToolChoice,
			OutputSchema:         schema,
			Temperature:          ps.Temperature,
			TopP:                 ps.TopP,
			MaxOutputTokens:      ps.MaxOutputTokens,
			StopSequences:        ps.StopSequences,
			Seed:                 ps.Seed,
			Reasoning:            ps.Reasoning,
			CacheInstructions:    ps.CacheInstructions,
			CacheToolDefinitions: ps.CacheToolDefinitions,
			ProviderOptions:      options,
			Headers:              headers,
			Timeout:              ps.Timeout,
		}

		stepStart := time.Now()
		dispatchEvent(ctx, StepStarting{
			InvocationID: invocationID,
			Agent:        ps.Agent,
			StepNumber:   ps.StepNumber,
			Provider:     cand.provider.Name(),
			Model:        modelID,
		})
		if emit != nil {
			emit(StreamEvent[T]{
				Kind:         StreamEventStepStart,
				InvocationID: invocationID,
				StepNumber:   ps.StepNumber,
				Provider:     cand.provider.Name(),
				Model:        modelID,
			})
		}

		stepCtx, span := startSpan(ctx, "ai.step",
			attribute.String("gen_ai.operation.name", "chat"),
			attribute.String("gen_ai.system", cand.provider.Name()),
			attribute.String("gen_ai.request.model", modelID),
			attribute.Int("ai.step.number", ps.StepNumber),
		)

		var (
			raw        TextStep
			emittedAny bool
			callErr    error
		)
		if emit != nil {
			raw, emittedAny, callErr = runStreamingCandidate[T](stepCtx, reg, ps.Agent, invocationID, cand.provider, req, emit)
		} else {
			raw, callErr = runSyncCandidate(stepCtx, reg, ps.Agent, cand.provider, req)
			raw.dropCutOffToolCalls()
		}

		endSpan(span, callErr,
			attribute.Int64("gen_ai.usage.input_tokens", int64(raw.Usage.InputTokens)),
			attribute.Int64("gen_ai.usage.output_tokens", int64(raw.Usage.OutputTokens)),
		)

		if callErr != nil {
			lastErr = callErr
			dispatchEvent(ctx, ProviderFailed{
				InvocationID: invocationID,
				Agent:        ps.Agent,
				Provider:     cand.provider.Name(),
				Model:        modelID,
				Err:          callErr,
			})
			if !emittedAny && idx+1 < len(candidates) && isFailoverEligible(callErr) {
				continue
			}
			return StepOutcome{}, callErr
		}

		if idx > 0 {
			failover.positions[chain] += idx
		}
		if raw.Provider == "" {
			raw.Provider = cand.provider.Name()
		}
		if raw.Model == "" {
			raw.Model = modelID
		}
		if raw.FinishReason == "" {
			if len(raw.ToolCalls) > 0 {
				raw.FinishReason = FinishToolCalls
			} else {
				raw.FinishReason = FinishStop
			}
		}

		dur := time.Since(stepStart)
		step := Step{
			Number:       ps.StepNumber,
			Provider:     raw.Provider,
			Model:        raw.Model,
			Text:         raw.Text,
			Reasoning:    raw.Reasoning,
			ToolCalls:    raw.ToolCalls,
			ReplayBlocks: raw.ReplayBlocks,
			Citations:    raw.Citations,
			Usage:        raw.Usage,
			RawUsage:     raw.RawUsage,
			FinishReason: raw.FinishReason,
			ResponseID:   raw.ResponseID,
			Duration:     dur,
		}
		dispatchEvent(ctx, StepFinished{
			InvocationID: invocationID,
			Agent:        ps.Agent,
			StepNumber:   ps.StepNumber,
			Provider:     step.Provider,
			Model:        step.Model,
			Usage:        step.Usage,
			FinishReason: step.FinishReason,
			Duration:     dur,
		})

		return StepOutcome{Step: step}, nil
	}

	return StepOutcome{}, lastErr
}

func runSyncCandidate(ctx context.Context, reg *Registry, agentName string, p TextProvider, req TextRequest) (TextStep, error) {
	if hook := reg.FakeHook(); hook != nil {
		step, handled, err := hook.GenerateText(ctx, agentName, p.Name(), req)
		if handled || err != nil {
			return step, err
		}
	}
	return p.GenerateText(ctx, req)
}

func runStreamingCandidate[T any](
	ctx context.Context,
	reg *Registry,
	agentName string,
	invocationID string,
	p TextProvider,
	req TextRequest,
	send streamEmitter[T],
) (TextStep, bool, error) {
	var seq func(func(StreamChunk, error) bool)
	if hook := reg.FakeHook(); hook != nil {
		if fakeSeq, handled := hook.StreamText(ctx, agentName, p.Name(), req); handled {
			seq = fakeSeq
		}
	}
	if seq == nil {
		seq = p.StreamText(ctx, req)
	}

	var (
		textBuf       strings.Builder
		reasonBuf     strings.Builder
		step          = TextStep{Provider: p.Name(), Model: req.Model}
		textStarted   bool
		reasonStarted bool
		emittedAny    bool
		finished      bool
		toolInputs    []*partialToolCall
	)

	emit := func(event StreamEvent[T]) bool {
		emittedAny = true
		return send(event)
	}

	for chunk, err := range seq {
		if err != nil {
			return TextStep{}, emittedAny, err
		}

		switch chunk.Kind {
		case ChunkTextDelta:
			if !textStarted {
				textStarted = true
				if !emit(StreamEvent[T]{Kind: StreamEventTextStart, InvocationID: invocationID}) {
					return TextStep{}, emittedAny, ErrCancelled
				}
			}
			textBuf.WriteString(chunk.Delta)
			if !emit(StreamEvent[T]{Kind: StreamEventTextDelta, InvocationID: invocationID, Delta: chunk.Delta}) {
				return TextStep{}, emittedAny, ErrCancelled
			}
		case ChunkReasoningDelta:
			if !reasonStarted {
				reasonStarted = true
				if !emit(StreamEvent[T]{Kind: StreamEventReasoningStart, InvocationID: invocationID}) {
					return TextStep{}, emittedAny, ErrCancelled
				}
			}
			reasonBuf.WriteString(chunk.Delta)
			if !emit(StreamEvent[T]{Kind: StreamEventReasoningDelta, InvocationID: invocationID, Delta: chunk.Delta}) {
				return TextStep{}, emittedAny, ErrCancelled
			}
		case ChunkToolCallDelta:
			input := continuedToolCall(toolInputs, 0, false, chunk.CallID, chunk.ToolName)
			if input == nil {
				input = &partialToolCall{id: chunk.CallID, name: chunk.ToolName}
				toolInputs = append(toolInputs, input)
			}
			input.args.WriteString(chunk.Delta)
			if !emit(StreamEvent[T]{
				Kind:         StreamEventToolInputDelta,
				InvocationID: invocationID,
				CallID:       chunk.CallID,
				ToolName:     chunk.ToolName,
				Delta:        chunk.Delta,
			}) {
				return TextStep{}, emittedAny, ErrCancelled
			}
		case ChunkToolCall:
			if chunk.ToolCall != nil {
				step.ToolCalls = append(step.ToolCalls, *chunk.ToolCall)
			}
		case ChunkCitation:
			if chunk.Citation != nil {
				c := *chunk.Citation
				step.Citations = append(step.Citations, c)
				if !emit(StreamEvent[T]{Kind: StreamEventCitation, InvocationID: invocationID, Citation: &c}) {
					return TextStep{}, emittedAny, ErrCancelled
				}
			}
		case ChunkReplayBlock:
			if chunk.ReplayBlock != nil {
				step.ReplayBlocks = append(step.ReplayBlocks, *chunk.ReplayBlock)
			}
		case ChunkUsage:
			if chunk.Usage != nil {
				step.Usage = *chunk.Usage
				step.RawUsage = chunk.RawUsage
			}
		case ChunkFinish:
			finished = true
			if chunk.FinishReason != "" {
				step.FinishReason = chunk.FinishReason
			}
			if chunk.ResponseID != "" {
				step.ResponseID = chunk.ResponseID
			}
			if chunk.Model != "" {
				step.Model = chunk.Model
			}
		}
	}

	if !finished {
		return TextStep{}, emittedAny, &ProviderError{
			Provider:  p.Name(),
			Message:   "the stream ended before the model finished",
			Retryable: !emittedAny,
		}
	}

	if reasonStarted {
		emit(StreamEvent[T]{Kind: StreamEventReasoningEnd, InvocationID: invocationID})
	}
	if textStarted {
		emit(StreamEvent[T]{Kind: StreamEventTextEnd, InvocationID: invocationID})
	}

	// Clients may run a call as soon as they receive it, so wait for the finish reason.
	step.dropCutOffToolCalls()
	for _, tc := range step.ToolCalls {
		if !emit(toolCallEvent[T](invocationID, tc)) {
			return TextStep{}, emittedAny, ErrCancelled
		}
	}
	for _, input := range toolInputs {
		if slices.ContainsFunc(step.ToolCalls, func(tc ToolCall) bool { return tc.ID == input.id }) {
			continue
		}
		if !emit(StreamEvent[T]{
			Kind:         StreamEventToolInputError,
			InvocationID: invocationID,
			CallID:       input.id,
			ToolName:     input.name,
			Data:         mustMarshalRaw(input.args.String()),
			Error:        "This tool call was not executed because the reply was cut off.",
		}) {
			return TextStep{}, emittedAny, ErrCancelled
		}
	}

	step.Text = textBuf.String()
	step.Reasoning = reasonBuf.String()
	return step, emittedAny, nil
}

func decodeStructuredOutput[T any](step *Step, schema Schema) (T, error) {
	var zero T
	rawText := step.Text
	if step.FinishReason == FinishContentFilter {
		message := "the model refused the request"
		if rawText != "" {
			message += ": " + rawText
		}
		return zero, &InvalidOutputError{Raw: rawText, Message: message}
	}

	trimmed := stripJSONFences(rawText)
	raw := jsontext.Value(trimmed)
	if err := validateJSONAgainstSchema(raw, schema); err != nil {
		return zero, &InvalidOutputError{Raw: rawText, Message: err.Error(), Err: err}
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		return zero, &InvalidOutputError{Raw: rawText, Message: err.Error(), Err: err}
	}
	return out, nil
}

func decodeOrRepairOutput[T any](
	ctx context.Context,
	reg *Registry,
	invocationID string,
	ps *PendingStep,
	schema *Schema,
	step *Step,
	failover failoverState,
	emit streamEmitter[T],
) (T, *StepOutcome, error) {
	out, err := decodeStructuredOutput[T](step, *schema)
	if err == nil || step.FinishReason == FinishContentFilter {
		return out, nil, err
	}

	// Single repair retry: ask the model to fix its invalid JSON output.
	repairStep := *ps
	repairStep.StepNumber = ps.StepNumber + 1
	repairStep.Tools = nil
	repairStep.ToolChoice = ToolChoiceNone
	repairStep.Messages = append(cloneMessages(ps.Messages),
		AssistantMessage(step.Text),
		UserMessage(fmt.Sprintf("Your previous JSON response failed schema validation: %s. Return ONLY valid JSON matching the required schema.", err.Error())),
	)

	outcome, retryErr := runProviderStep[T](ctx, reg, invocationID, &repairStep, schema, failover, emit)
	if retryErr != nil {
		return out, nil, err
	}
	out, err = decodeStructuredOutput[T](&outcome.Step, *schema)
	return out, &outcome, err
}

func stripJSONFences(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}
	return s
}

func assignStringOutput[T any](text string) T {
	var out T
	v := reflect.ValueOf(&out).Elem()
	if v.Kind() == reflect.String {
		v.SetString(text)
	}
	return out
}

func indexTools(tools []Tool) map[string]toolDefinition {
	idx := make(map[string]toolDefinition, len(tools))
	for _, t := range tools {
		if t == nil {
			continue
		}
		def := t.toolDef()
		idx[def.spec.Name] = def
	}
	return idx
}

func validateOrRepairToolCall(
	ctx context.Context,
	tc ToolCall,
	toolIndex map[string]toolDefinition,
	tools []Tool,
	stepNum int,
	repair ToolCallRepairFn,
	repairUnknownTools bool,
	isFinalStep bool,
) (resolved ToolCall, errResult *ToolResult, isClient bool, fatal error) {
	if tc.ID == "" {
		tc.ID = str.UUID7()
	}
	if len(tc.Arguments) == 0 {
		tc.Arguments = jsontext.Value("{}")
	}

	validate := func(call ToolCall) (toolDefinition, error) {
		tool, ok := toolIndex[call.Name]
		if !ok {
			return toolDefinition{}, &NoSuchToolError{Name: call.Name}
		}
		if !tool.isExecutable {
			return tool, nil
		}
		if err := tool.validate(call.Arguments); err != nil {
			return tool, err
		}
		return tool, nil
	}

	tool, err := validate(tc)
	if err == nil {
		return tc, nil, !tool.isExecutable, nil
	}

	if repair != nil {
		specs := make([]ToolSpec, 0, len(tools))
		for _, t := range tools {
			if t == nil {
				continue
			}
			specs = append(specs, t.Spec())
		}
		fixed, repErr := repair(ctx, ToolRepairContext{
			Call:           tc,
			Err:            err,
			AvailableTools: specs,
			StepNumber:     stepNum,
		})
		if repErr != nil {
			return tc, nil, false, repErr
		}
		if fixed != nil {
			if fixed.ID == "" {
				fixed.ID = tc.ID
			}
			tool2, err2 := validate(*fixed)
			if err2 == nil {
				return *fixed, nil, !tool2.isExecutable, nil
			}
			tc = *fixed
			err = err2
		}
	}

	var noSuch *NoSuchToolError
	if errors.As(err, &noSuch) {
		if !repairUnknownTools && !isFinalStep {
			return tc, nil, false, noSuch
		}
		names := make([]string, 0, len(tools))
		for _, t := range tools {
			if t == nil {
				continue
			}
			if n := t.Spec().Name; n != "" {
				names = append(names, n)
			}
		}
		msg := err.Error()
		if len(names) > 0 {
			msg = fmt.Sprintf("%s; available tools: %s", msg, strings.Join(names, ", "))
		}
		res := ToolResult{
			CallID:  tc.ID,
			Name:    tc.Name,
			Output:  mustMarshalRaw(map[string]any{"error": msg}),
			IsError: true,
		}
		return tc, &res, false, nil
	}

	// Feed tool argument validation errors back to the model as an error
	// ToolResult so it can self-correct on the next step.
	res := ToolResult{
		CallID:  tc.ID,
		Name:    tc.Name,
		Output:  mustMarshalRaw(map[string]any{"error": err.Error()}),
		IsError: true,
	}
	return tc, &res, false, nil
}

func checkNeedsApproval(ctx context.Context, tool toolDefinition, call ToolCall) (bool, error) {
	if tool.approval.Required {
		return true, nil
	}
	if tool.approval.Check != nil {
		return tool.approval.Check(ctx, call)
	}
	return false, nil
}

type pausedAgent struct {
	Call  ToolCall          `json:"call"`
	Token ApprovalToken     `json:"token"`
	IDs   map[string]string `json:"ids"`
}

type agentResume struct {
	token     ApprovalToken
	decisions Decisions
}

type toolTask struct {
	call    ToolCall
	resume  *agentResume
	result  ToolResult
	pending []PendingApproval
	token   ApprovalToken
}

func (state pausedApprovalState) preflight(decisions Decisions, autoApproved map[string]bool) ([]toolTask, error) {
	pendingByID := make(map[string]PendingApproval, len(state.Pending))
	for _, p := range state.Pending {
		pendingByID[p.CallID] = p
	}
	for id := range decisions.items {
		if _, ok := pendingByID[id]; !ok {
			return nil, &ApprovalMismatchError{
				Message: fmt.Sprintf("decision supplied for unknown pending tool call %q", id),
			}
		}
	}
	children := make(map[string]*pausedAgent)
	for i, child := range state.Children {
		for id := range child.IDs {
			children[id] = &state.Children[i]
		}
	}
	resumes := make(map[*pausedAgent]*agentResume)
	var tasks []toolTask
	for _, p := range state.Pending {
		dec, ok := decisions.items[p.CallID]
		if !ok {
			return nil, &ApprovalMismatchError{
				Message: fmt.Sprintf("missing approval decision for tool call %q (%s)", p.CallID, p.ToolName),
			}
		}
		if dec.Action != ActionApprove && dec.Action != ActionAlwaysApprove && dec.Action != ActionDeny {
			return nil, &ApprovalMismatchError{
				Message: fmt.Sprintf("invalid approval action %q for call %q", dec.Action, p.CallID),
			}
		}
		if child := children[p.CallID]; child != nil {
			resume := resumes[child]
			if resume == nil {
				resume = &agentResume{token: child.Token, decisions: NewDecisions()}
				resumes[child] = resume
				tasks = append(tasks, toolTask{call: child.Call, resume: resume})
			}
			dec.CallID = child.IDs[p.CallID]
			resume.decisions.items[dec.CallID] = dec
			continue
		}
		task := toolTask{call: ToolCall{ID: p.CallID, Name: p.ToolName, Arguments: p.Arguments}}
		if dec.Action == ActionDeny {
			reason := dec.Reason
			if reason == "" {
				reason = "Tool execution was denied by user."
			}
			task.result = deniedResult(p.CallID, p.ToolName, reason)
		} else {
			if len(dec.Arguments) > 0 {
				task.call.Arguments = dec.Arguments
			}
			if dec.Action == ActionAlwaysApprove {
				autoApproved[p.ToolName] = true
			}
		}
		tasks = append(tasks, task)
	}

	return tasks, nil
}

func deniedResult(callID, toolName, reason string) ToolResult {
	return ToolResult{
		CallID:  callID,
		Name:    toolName,
		Output:  mustMarshalRaw(map[string]any{"denied": true, "reason": reason}),
		IsError: true,
	}
}

// denyUnansweredCalls appends a denied result for every tool call in the latest
// assistant message that has none, because providers reject a tool call that
// isn't followed by its result.
func denyUnansweredCalls(messages []Message) []Message {
	answered := map[string]bool{}
	for _, msg := range slices.Backward(messages) {
		for _, res := range msg.ToolResults() {
			answered[res.CallID] = true
		}
		if msg.Role != RoleAssistant {
			continue
		}
		var denied []ToolResult
		for _, call := range msg.ToolCalls() {
			if !answered[call.ID] {
				denied = append(denied, deniedResult(call.ID, call.Name, "The user sent a new message instead of responding to this tool call."))
			}
		}
		if len(denied) > 0 {
			messages = append(messages, ToolMessage(denied...))
		}
		break
	}

	return messages
}

type toolCallRecorder interface {
	RecordToolCall(agentName, toolName string)
}

func executeLocalTools[T any](
	ctx context.Context,
	reg *Registry,
	cfg *runConfig,
	invocationID string,
	stepNum int,
	tasks []*toolTask,
	toolIndex map[string]toolDefinition,
	emit streamEmitter[T],
) error {
	if len(tasks) == 0 {
		return nil
	}

	var progressCh chan ToolProgressEvent
	if emit != nil {
		progressCh = make(chan ToolProgressEvent, 32)
		done := make(chan struct{})
		go func() {
			defer close(done)
			for progress := range progressCh {
				emit(StreamEvent[T]{
					Kind:         StreamEventToolProgress,
					InvocationID: invocationID,
					CallID:       progress.CallID,
					ToolName:     progress.ToolName,
					Data:         progress.Data,
				})
			}
		}()
		// Drain progress before the caller emits the tool results.
		defer func() {
			close(progressCh)
			<-done
		}()
	}

	agentName := cfg.agentName
	recorder, _ := reg.FakeHook().(toolCallRecorder)
	runOne := func(task *toolTask) (ToolResult, error) {
		call := task.call
		start := time.Now()
		dispatchEvent(ctx, ToolCalling{
			InvocationID: invocationID,
			Agent:        agentName,
			StepNumber:   stepNum,
			CallID:       call.ID,
			Tool:         call.Name,
		})
		for _, hook := range cfg.onToolStart {
			if err := hook(ctx, call); err != nil {
				return ToolResult{}, err
			}
		}
		if recorder != nil {
			recorder.RecordToolCall(agentName, call.Name)
		}

		toolCtx := withToolContext(ctx, ToolContext{
			CallID:       call.ID,
			ToolName:     call.Name,
			InvocationID: invocationID,
			StepNumber:   stepNum,
			progress:     progressCh,
		})
		tool, exists := toolIndex[call.Name]
		var cancel context.CancelFunc
		if exists && tool.timeout > 0 {
			toolCtx, cancel = context.WithTimeout(toolCtx, tool.timeout)
			defer cancel()
		}

		toolCtx, span := startSpan(toolCtx, "ai.tool.execute",
			attribute.String("gen_ai.operation.name", "execute_tool"),
			attribute.String("gen_ai.tool.name", call.Name),
			attribute.String("gen_ai.tool.call.id", call.ID),
		)

		next := func(tCtx context.Context, tc ToolCall) (res ToolResult, err error) {
			if !exists {
				return ToolResult{}, &NoSuchToolError{Name: tc.Name}
			}
			defer func() {
				if rec := recover(); rec != nil {
					err = fmt.Errorf("tool %q panicked: %v", tc.Name, rec)
				}
			}()
			out, execErr := tool.run(tCtx, tc.Arguments, task)
			if execErr != nil {
				return ToolResult{}, execErr
			}
			return ToolResult{
				CallID: tc.ID,
				Name:   tc.Name,
				Output: out,
			}, nil
		}

		for i := len(cfg.middlewares) - 1; i >= 0; i-- {
			tmw := cfg.middlewares[i].Tool
			if tmw == nil {
				continue
			}
			prev := next
			next = func(tCtx context.Context, tc ToolCall) (ToolResult, error) {
				return tmw(tCtx, tc, prev)
			}
		}

		res, err := next(toolCtx, call)
		dur := time.Since(start)
		endSpan(span, err)
		if len(task.pending) > 0 {
			return ToolResult{}, err
		}

		if err != nil {
			dispatchEvent(ctx, ToolFailed{
				InvocationID: invocationID,
				Agent:        agentName,
				StepNumber:   stepNum,
				CallID:       call.ID,
				Tool:         call.Name,
				Err:          err,
				Duration:     dur,
			})
			errRes := ToolResult{
				CallID:  call.ID,
				Name:    call.Name,
				Output:  mustMarshalRaw(map[string]any{"error": err.Error()}),
				IsError: true,
			}
			for _, hook := range cfg.onToolFinish {
				if hookErr := hook(ctx, call, errRes); hookErr != nil {
					return errRes, hookErr
				}
			}
			return errRes, nil
		}

		if res.CallID == "" {
			res.CallID = call.ID
		}
		if res.Name == "" {
			res.Name = call.Name
		}
		dispatchEvent(ctx, ToolCalled{
			InvocationID: invocationID,
			Agent:        agentName,
			StepNumber:   stepNum,
			CallID:       call.ID,
			Tool:         call.Name,
			Duration:     dur,
		})
		for _, hook := range cfg.onToolFinish {
			if hookErr := hook(ctx, call, res); hookErr != nil {
				return res, hookErr
			}
		}
		return res, nil
	}

	if cfg.toolConcurrency <= 1 || len(tasks) == 1 {
		for _, task := range tasks {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("%w: %v", ErrCancelled, err)
			}
			res, err := runOne(task)
			task.result = res
			if err != nil {
				return err
			}
		}
		return nil
	}

	sem := make(chan struct{}, cfg.toolConcurrency)
	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	for _, task := range tasks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			res, err := runOne(task)
			task.result = res
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: %v", ErrCancelled, err)
	}
	return nil
}

func buildAssistantMessage(step Step) Message {
	var parts []ContentPart
	for _, rb := range step.ReplayBlocks {
		parts = append(parts, ReplayPart(rb))
	}
	if step.Reasoning != "" {
		parts = append(parts, ReasoningPart(step.Reasoning))
	}
	if step.Text != "" {
		parts = append(parts, TextPart(step.Text))
	}
	for _, tc := range step.ToolCalls {
		parts = append(parts, ToolCallPart(tc))
	}
	if len(parts) == 0 {
		parts = append(parts, TextPart(""))
	}
	return Message{Role: RoleAssistant, Parts: parts}
}

func anyStopTriggered(conds []StopCondition, steps []Step) bool {
	for _, cond := range conds {
		if cond != nil && cond(steps) {
			return true
		}
	}
	return false
}

var _ = scope.Now
