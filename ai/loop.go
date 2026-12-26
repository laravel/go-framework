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
		messages       []Message
		steps          []Step
		totalUsage     Usage
		allToolCalls   []ToolCall
		allToolResults []ToolResult
		allCitations   []Citation
		autoApproved   = map[string]bool{}
		conversationID = cfg.conversationID
		isNewConv      bool
		persistedCount int
		assistantID    string
		hasRunTools    bool
		resumingState  *pausedApprovalState
		conversation   Conversation
		pendingState   *string
		pausedID       string
		owners         []Owner
		lastProvider   string
		lastModel      string
		lastResponseID string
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
	if cands, err := reg.resolveTargets(cfg.provider, cfg.model); err == nil && len(cands) > 0 {
		initialProviderName = cands[0].provider.Name()
		initialModelName = resolveModelString(cands[0].provider, cands[0].model)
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

	// A missing decision must stop the whole batch before any tool has side effects.
	if resumingState != nil {
		approvedCalls, deniedResults, newAuto, err := preflightApprovalDecisions(resumingState.Pending, *cfg.resumeDecisions)
		if err != nil {
			return nil, err
		}
		for _, toolName := range newAuto {
			autoApproved[toolName] = true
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

		execResults, toolErr := executeLocalTools(ctx, reg, &cfg, invocationID, resumingState.StepNumber, approvedCalls, toolIndex, emit)
		if toolErr != nil && pendingState == nil {
			return nil, toolErr
		}
		if len(approvedCalls) > 0 {
			hasRunTools = true
		}

		// Preserve original pending call order for tool results.
		resultByID := map[string]ToolResult{}
		for _, res := range execResults {
			resultByID[res.CallID] = res
		}
		for _, res := range deniedResults {
			resultByID[res.CallID] = res
		}
		allToolResults = make([]ToolResult, 0, len(resumingState.Pending))
		for _, p := range resumingState.Pending {
			res, ok := resultByID[p.CallID]
			if !ok {
				res = ToolResult{
					CallID:  p.CallID,
					Name:    p.ToolName,
					IsError: true,
					Output:  jsontext.Value(`{"error":"Tool execution was interrupted."}`),
				}
			}
			allToolResults = append(allToolResults, res)
		}

		messages = append(messages, ToolMessage(allToolResults...))
		if pendingState != nil {
			if err := finishApproval(context.WithoutCancel(ctx)); err != nil {
				return nil, errors.Join(toolErr, err)
			}
		}
		if toolErr != nil {
			return nil, toolErr
		}
		if emit != nil {
			for _, res := range allToolResults {
				emit(StreamEvent[T]{
					Kind:         StreamEventToolResult,
					InvocationID: invocationID,
					CallID:       res.CallID,
					ToolName:     res.Name,
					ToolResult:   &res,
				})
			}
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

	for stepNum := len(steps) + 1; ; stepNum++ {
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

		// Re-sync messages if PrepareStep or OnStepStart modified them.
		messages = cloneMessages(pending.Messages)

		var sentTools []Tool
		hasSentTools := false
		next := func(sCtx context.Context, ps *PendingStep) (StepOutcome, error) {
			sentTools = ps.Tools
			hasSentTools = true
			return runProviderStep[T](sCtx, reg, invocationID, ps, schema, hasRunTools, emit)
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

		activeTools := pending.Tools
		if hasSentTools {
			activeTools = sentTools
		}
		stepToolIndex := indexTools(activeTools)

		step := outcome.Step
		rawStep := outcome.raw
		recordStep(step)

		if len(step.ToolCalls) == 0 && step.FinishReason != FinishContinue {
			steps = append(steps, step)
			if err := finishStep(step); err != nil {
				return nil, err
			}

			answerUsage := step.Usage
			if schema != nil {
				decoded, repair, err := decodeOrRepairOutput[T](
					ctx, reg, invocationID, pending, schema, &step, hasRunTools, emit,
				)
				if err != nil {
					return nil, err
				}
				if repair != nil {
					recordStep(repair.Step)
					steps = append(steps, repair.Step)
					answerUsage = answerUsage.Add(repair.Step.Usage)
					rawStep = repair.raw
				}
				outputVal = decoded
			} else {
				outputVal = assignStringOutput[T](finalText)
			}

			messages = append(messages, buildAssistantMessage(rawStep, rawStep.ToolCalls))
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
		preErrors := map[string]ToolResult{}
		hasClientCall := false

		for i, tc := range step.ToolCalls {
			repaired, preErr, isClient, err := validateOrRepairToolCall(
				ctx, tc, stepToolIndex, activeTools, stepNum, cfg.repairToolCall, cfg.repairUnknownTools, stepNum >= maxSteps,
			)
			if err != nil {
				return nil, err
			}
			resolvedCalls[i] = repaired
			if preErr != nil {
				preErrors[repaired.ID] = *preErr
			} else if isClient {
				hasClientCall = true
			}
		}
		step.ToolCalls = resolvedCalls
		allToolCalls = append(allToolCalls, resolvedCalls...)
		messages = append(messages, buildAssistantMessage(rawStep, resolvedCalls))

		if hasClientCall {
			steps = append(steps, step)
			if err := finishStep(step); err != nil {
				return nil, err
			}
			stoppedBy = StoppedToolWithoutExecute
			break
		}

		// Repairs can change the arguments that determine whether a call needs approval.
		var pendingApprovals []PendingApproval
		for _, tc := range resolvedCalls {
			if _, hasErr := preErrors[tc.ID]; hasErr {
				continue
			}
			if autoApproved[tc.Name] {
				continue
			}
			tool, ok := stepToolIndex[tc.Name]
			if !ok {
				continue
			}
			needs, err := checkNeedsApproval(ctx, tool, tc)
			if err != nil {
				return nil, err
			}
			if needs {
				pendingApprovals = append(pendingApprovals, PendingApproval{
					CallID:    tc.ID,
					ToolName:  tc.Name,
					Arguments: tc.Arguments,
				})
			}
		}

		if len(pendingApprovals) > 0 {
			steps = append(steps, step)
			if err := finishStep(step); err != nil {
				return nil, err
			}

			if err := flushConversation(ctx, step.Usage, MessageStatusAwaitingApproval); err != nil {
				return nil, err
			}

			var autoList []string
			for k := range autoApproved {
				autoList = append(autoList, k)
			}
			slices.Sort(autoList)
			pauseState := pausedApprovalState{
				Agent:          cfg.agentName,
				ConversationID: conversationID,
				Messages:       cloneMessages(messages),
				Pending:        pendingApprovals,
				StepNumber:     stepNum,
				Steps:          slices.Clone(steps),
				Usage:          totalUsage,
				AutoApproved:   autoList,
				Provider:       lastProvider,
				Model:          lastModel,
			}
			token, err := encodeApprovalToken(ctx, pauseState)
			if err != nil {
				return nil, err
			}
			if cfg.remember && conversationID != "" && hasDatabaseScope(ctx) {
				pauseState.AssistantID = assistantID
				if err := saveConversationPendingState(ctx, conversationID, pauseState); err != nil {
					return nil, err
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

			paused := &Response[T]{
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
				StoppedBy:        StoppedAwaitingApproval,
				Provider:         lastProvider,
				Model:            lastModel,
				ResponseID:       lastResponseID,
				ConversationID:   conversationID,
				PendingApprovals: pendingApprovals,
				ApprovalToken:    token,
			}
			dispatchEvent(ctx, Prompted{
				InvocationID:     invocationID,
				Agent:            cfg.agentName,
				Provider:         lastProvider,
				Model:            lastModel,
				Usage:            totalUsage,
				Steps:            len(steps),
				StoppedBy:        StoppedAwaitingApproval,
				AwaitingApproval: true,
				Duration:         time.Since(runStart),
			})
			if emit != nil {
				emit(StreamEvent[T]{Kind: StreamEventFinish, InvocationID: invocationID, Response: paused})
			}
			return paused, nil
		}

		var executableCalls []ToolCall
		for _, tc := range resolvedCalls {
			if _, hasErr := preErrors[tc.ID]; !hasErr {
				executableCalls = append(executableCalls, tc)
			}
		}

		execResults, err := executeLocalTools(ctx, reg, &cfg, invocationID, stepNum, executableCalls, stepToolIndex, emit)
		if err != nil {
			return nil, err
		}
		if len(executableCalls) > 0 {
			hasRunTools = true
		}

		resultByID := preErrors
		for _, r := range execResults {
			resultByID[r.CallID] = r
		}

		orderedResults := make([]ToolResult, 0, len(resolvedCalls))
		for _, tc := range resolvedCalls {
			if res, ok := resultByID[tc.ID]; ok {
				orderedResults = append(orderedResults, res)
				if emit != nil {
					rCopy := res
					emit(StreamEvent[T]{
						Kind:         StreamEventToolResult,
						InvocationID: invocationID,
						CallID:       rCopy.CallID,
						ToolName:     rCopy.Name,
						ToolResult:   &rCopy,
					})
				}
			}
		}

		step.ToolResults = orderedResults
		allToolResults = append(allToolResults, orderedResults...)
		steps = append(steps, step)
		if len(orderedResults) > 0 {
			messages = append(messages, ToolMessage(orderedResults...))
		}

		if err := flushConversation(ctx, step.Usage, MessageStatusCompleted); err != nil {
			return nil, err
		}

		if err := finishStep(step); err != nil {
			return nil, err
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

	if err := flushConversation(ctx, Usage{}, MessageStatusCompleted); err != nil {
		return nil, err
	}

	result := &Response[T]{
		Output:         outputVal,
		Text:           finalText,
		Reasoning:      finalReason,
		Usage:          totalUsage,
		Steps:          steps,
		ToolCalls:      allToolCalls,
		ToolResults:    allToolResults,
		Citations:      allCitations,
		Messages:       messages,
		FinishReason:   finishReason,
		StoppedBy:      stoppedBy,
		Provider:       lastProvider,
		Model:          lastModel,
		ResponseID:     lastResponseID,
		ConversationID: conversationID,
	}

	dispatchEvent(ctx, Prompted{
		InvocationID: invocationID,
		Agent:        cfg.agentName,
		Provider:     lastProvider,
		Model:        lastModel,
		Usage:        totalUsage,
		Steps:        len(steps),
		StoppedBy:    stoppedBy,
		Duration:     time.Since(runStart),
	})
	if emit != nil {
		emit(StreamEvent[T]{Kind: StreamEventFinish, InvocationID: invocationID, Response: result})
	}

	return result, nil
}

func runProviderStep[T any](
	ctx context.Context,
	reg *Registry,
	invocationID string,
	ps *PendingStep,
	schema *Schema,
	hasRunTools bool,
	emit streamEmitter[T],
) (StepOutcome, error) {
	candidates, err := reg.resolveTargets(ps.Provider, ps.Model)
	if err != nil {
		return StepOutcome{}, err
	}

	// A second provider could repeat a tool's side effects.
	if hasRunTools && len(candidates) > 1 {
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

		return StepOutcome{Step: step, raw: raw}, nil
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
		if !emit(StreamEvent[T]{
			Kind:         StreamEventToolCall,
			InvocationID: invocationID,
			CallID:       tc.ID,
			ToolName:     tc.Name,
			ToolCall:     &tc,
		}) {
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
	hasRunTools bool,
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

	outcome, retryErr := runProviderStep[T](ctx, reg, invocationID, &repairStep, schema, hasRunTools, emit)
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

func preflightApprovalDecisions(
	pending []PendingApproval,
	decisions Decisions,
) (approved []ToolCall, denied []ToolResult, autoApprove []string, err error) {
	pendingByID := make(map[string]PendingApproval, len(pending))
	for _, p := range pending {
		pendingByID[p.CallID] = p
	}
	for id := range decisions.items {
		if _, ok := pendingByID[id]; !ok {
			return nil, nil, nil, &ApprovalMismatchError{
				Message: fmt.Sprintf("decision supplied for unknown pending tool call %q", id),
			}
		}
	}
	for _, p := range pending {
		dec, ok := decisions.items[p.CallID]
		if !ok {
			return nil, nil, nil, &ApprovalMismatchError{
				Message: fmt.Sprintf("missing approval decision for tool call %q (%s)", p.CallID, p.ToolName),
			}
		}
		switch dec.Action {
		case ActionApprove, ActionAlwaysApprove:
			args := p.Arguments
			if len(dec.Arguments) > 0 {
				args = dec.Arguments
			}
			approved = append(approved, ToolCall{
				ID:        p.CallID,
				Name:      p.ToolName,
				Arguments: args,
			})
			if dec.Action == ActionAlwaysApprove {
				autoApprove = append(autoApprove, p.ToolName)
			}
		case ActionDeny:
			reason := dec.Reason
			if reason == "" {
				reason = "Tool execution was denied by user."
			}
			denied = append(denied, deniedResult(p.CallID, p.ToolName, reason))
		default:
			return nil, nil, nil, &ApprovalMismatchError{
				Message: fmt.Sprintf("invalid approval action %q for call %q", dec.Action, p.CallID),
			}
		}
	}

	return approved, denied, autoApprove, nil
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
	calls []ToolCall,
	toolIndex map[string]toolDefinition,
	emit streamEmitter[T],
) ([]ToolResult, error) {
	if len(calls) == 0 {
		return nil, nil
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
	runOne := func(call ToolCall) (ToolResult, error) {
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
			if !exists || tool.execute == nil {
				return ToolResult{}, &NoSuchToolError{Name: tc.Name}
			}
			defer func() {
				if rec := recover(); rec != nil {
					err = fmt.Errorf("tool %q panicked: %v", tc.Name, rec)
				}
			}()
			out, execErr := tool.run(tCtx, tc.Arguments)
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

	results := make([]ToolResult, len(calls))
	if cfg.toolConcurrency <= 1 || len(calls) == 1 {
		for i, call := range calls {
			if err := ctx.Err(); err != nil {
				return results[:i], fmt.Errorf("%w: %v", ErrCancelled, err)
			}
			res, err := runOne(call)
			results[i] = res
			if err != nil {
				return results[:i+1], err
			}
		}
		return results, nil
	}

	sem := make(chan struct{}, cfg.toolConcurrency)
	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	for i, call := range calls {
		wg.Add(1)
		go func(idx int, tc ToolCall) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			res, err := runOne(tc)
			results[idx] = res
			if err != nil {
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
			}
		}(i, call)
	}
	wg.Wait()
	if firstErr != nil {
		return results, firstErr
	}
	if err := ctx.Err(); err != nil {
		return results, fmt.Errorf("%w: %v", ErrCancelled, err)
	}
	return results, nil
}

func buildAssistantMessage(raw TextStep, calls []ToolCall) Message {
	var parts []ContentPart
	for _, rb := range raw.ReplayBlocks {
		parts = append(parts, ReplayPart(rb))
	}
	if raw.Reasoning != "" {
		parts = append(parts, ReasoningPart(raw.Reasoning))
	}
	if raw.Text != "" {
		parts = append(parts, TextPart(raw.Text))
	}
	for _, tc := range calls {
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
