package ai

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"go.laravel.com/internal/hooks"
	"go.laravel.com/queue"
)

func init() {
	hooks.IsPromptResponse = func(t reflect.Type) bool {
		return t.Implements(reflect.TypeFor[interface{ promptResponse() }]())
	}
}

func (*Response[T]) promptResponse() {}

// QueueableAgent is an agent whose prompts can run on the queue. Every
// [Definition] is one. List the agents in laravel.Options.Agents, so a worker
// can find an agent by its name.
type QueueableAgent interface {
	Name() string
	config() runConfig
	runQueued(ctx context.Context, job QueuedPrompt) error
}

func (d Definition[T]) config() runConfig { return d.cfg }

// QueueOptions sets the queue, retries, backoff, and timeout of the agent's
// queued prompts. A queued prompt can't be unique or debounced, so
// laravel.New returns an error for an agent that sets those options.
func (d Definition[T]) QueueOptions(options queue.Options) Definition[T] {
	out := Definition[T]{cfg: d.cfg.clone(), schema: d.schema}
	out.cfg.queueOptions = options
	return out
}

// RegisterAgents registers agents whose prompts can run on the queue. It
// returns an error when two agents share a name, or when an agent's
// [Definition.QueueOptions] make its prompts unique or debounced.
func (r *Registry) RegisterAgents(agents ...QueueableAgent) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	var errs []error
	for _, agent := range agents {
		name, options := agent.Name(), agent.config().queueOptions
		if _, taken := r.agents[name]; taken {
			errs = append(errs, fmt.Errorf("ai: two agents in laravel.Options.Agents are named %q: give each agent a name of its own", name))
		}
		if options.Unique || options.UniqueFor != 0 || options.DebounceFor != 0 {
			errs = append(errs, fmt.Errorf("ai: the agent %q can't have unique or debounced prompts: dispatch a job that prompts the agent instead", name))
		}
		r.agents[name] = agent
	}

	return errors.Join(errs...)
}

func (r *Registry) agent(name string) (QueueableAgent, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	agent, ok := r.agents[name]
	if !ok {
		return nil, fmt.Errorf("ai: no queueable agent is named %q: list the agent in laravel.Options.Agents", name)
	}

	return agent, nil
}

// ResponseCallback handles the response to a queued prompt. Register each
// callback type in laravel.Options.Jobs.
type ResponseCallback[T any] interface {
	Then(ctx context.Context, response *Response[T]) error
}

// PendingQueuedPrompt is an immutable builder for a prompt that runs on the
// queue, returned by [Pending.Queue].
type PendingQueuedPrompt[T any] struct {
	prompt Pending[T]
	then   []ResponseCallback[T]
	chain  *queue.Chain
}

// Queue returns a builder that dispatches the prompt to a queue worker instead
// of running it. The prompt's agent must be listed in laravel.Options.Agents:
//
//	_, err := agents.AltTextWriter.
//		Prompt("Describe this image.").
//		Attach(ai.FromStorage(asset.Path)).
//		Queue().
//		Then(jobs.SaveAltText{AssetID: asset.ID}).
//		Catch(jobs.SaveAltText{AssetID: asset.ID}).
//		Dispatch(r)
//
// The job stores the prompt with its instructions, model, and other data. The
// worker takes the tools, middleware, stop conditions, and hooks from the
// listed agent, because a queue can't store functions.
func (p Pending[T]) Queue() PendingQueuedPrompt[T] {
	return PendingQueuedPrompt[T]{prompt: p, chain: queue.NewChain()}
}

// Then returns a copy of q that calls callbacks with the response once the
// prompt finishes. The worker logs a callback's error without running the
// prompt again.
func (q PendingQueuedPrompt[T]) Then(callbacks ...ResponseCallback[T]) PendingQueuedPrompt[T] {
	q.then = slices.Concat(q.then, callbacks)
	return q
}

// Catch returns a copy of q that calls callbacks with the error if the prompt
// fails and has no tries left. Register each callback type in
// laravel.Options.Jobs.
func (q PendingQueuedPrompt[T]) Catch(callbacks ...interface {
	Catch(ctx context.Context, err error) error
}) PendingQueuedPrompt[T] {
	for _, callback := range callbacks {
		q.chain = q.chain.Catch(callback)
	}
	return q
}

// OnConnection returns a copy of q that dispatches on the named connection.
func (q PendingQueuedPrompt[T]) OnConnection(name string) PendingQueuedPrompt[T] {
	q.chain = q.chain.OnConnection(name)
	return q
}

// OnQueue returns a copy of q that dispatches on the named queue instead of
// the agent's or connection's queue.
func (q PendingQueuedPrompt[T]) OnQueue(name string) PendingQueuedPrompt[T] {
	q.chain = q.chain.OnQueue(name)
	return q
}

// Delay returns a copy of q whose prompt waits d before a worker may run it.
func (q PendingQueuedPrompt[T]) Delay(d time.Duration) PendingQueuedPrompt[T] {
	q.chain = q.chain.Delay(d)
	return q
}

// DelayUntil returns a copy of q whose prompt waits until t before a worker
// may run it.
func (q PendingQueuedPrompt[T]) DelayUntil(t time.Time) PendingQueuedPrompt[T] {
	q.chain = q.chain.DelayUntil(t)
	return q
}

// Dispatch pushes the prompt onto the queue and returns its job's ID. Inside a
// database transaction, the job is pushed after the outermost transaction
// commits. Uploaded attachments are read into the job, because their temporary
// files don't outlive the request, and other attachments are read when the
// prompt runs.
//
// Dispatch returns an error when the agent isn't listed in
// laravel.Options.Agents, or when the prompt sets something that a job can't
// store: tools, middleware, stop conditions, hooks, steering, or a provider
// configured at runtime.
func (q PendingQueuedPrompt[T]) Dispatch(ctx context.Context) (queue.JobID, error) {
	job, err := q.prompt.queued(ctx)
	if err != nil {
		return "", err
	}
	for _, callback := range q.then {
		encoded, err := hooks.EncodeCallback(ctx, callback)
		if err != nil {
			return "", err
		}
		job.Then = append(job.Then, encoded)
	}

	return q.chain.Then(job).Dispatch(ctx)
}

// QueuedPrompt is the job that runs a queued prompt. Its Agent, Prompt, and
// Attachments fields identify the prompt in queue fake assertions:
//
//	jobs.AssertPushed(func(job queuetest.Job[ai.QueuedPrompt]) bool {
//		return job.Job.Agent == "alt-text-writer" && strings.Contains(job.Job.Prompt, "image")
//	})
type QueuedPrompt struct {
	promptSettings

	// Agent is the name of the prompted agent.
	Agent string
	// Provider is the provider that the call chose, or nil for the agent's.
	Provider *ProviderTarget
	// Timeout is the per-step HTTP timeout in nanoseconds.
	Timeout int64
	// Options are the agent's [Definition.QueueOptions].
	Options queue.Options
	// Then holds the encoded callbacks that receive the response.
	Then []jsontext.Value
}

// JobName returns the name the queue stores queued prompts under.
func (QueuedPrompt) JobName() string { return "laravel.ai.prompt" }

// JobOptions returns the options of the prompted agent.
func (j QueuedPrompt) JobOptions() queue.Options { return j.Options }

// Handle runs the prompt and calls its Then callbacks with the response.
func (j QueuedPrompt) Handle(ctx context.Context) error {
	agent, err := From(ctx).agent(j.Agent)
	if err != nil {
		return queue.Fail(err)
	}

	return agent.runQueued(ctx, j)
}

func (d Definition[T]) runQueued(ctx context.Context, job QueuedPrompt) error {
	cfg := d.cfg.clone()
	cfg.promptSettings, cfg.timeout = job.promptSettings, time.Duration(job.Timeout)
	if job.Provider != nil {
		cfg.provider = *job.Provider
	}
	response, err := executeRun[T](ctx, cfg, d.schema, nil)
	if err != nil {
		return err
	}
	for _, callback := range job.Then {
		hooks.CallThen(ctx, callback, response)
	}

	return nil
}

// queued returns the job that runs p, without its callbacks.
func (p Pending[T]) queued(ctx context.Context) (QueuedPrompt, error) {
	registry := From(ctx)
	listed, err := registry.agent(p.cfg.agentName)
	if err != nil {
		return QueuedPrompt{}, err
	}
	if _, ok := listed.(Definition[T]); !ok {
		return QueuedPrompt{}, fmt.Errorf("ai: the agent %q in laravel.Options.Agents doesn't return a %s: list the agent with the output that this prompt asks for", p.cfg.agentName, reflect.TypeFor[T]())
	}
	agent, cfg := listed.config(), p.cfg.clone()
	if !cfg.sameFunctions(agent) {
		return QueuedPrompt{}, fmt.Errorf("ai: a queued prompt can't store tools, middleware, stop conditions, hooks, or steering: define them on the agent %q in laravel.Options.Agents", p.cfg.agentName)
	}
	job := QueuedPrompt{
		promptSettings: cfg.promptSettings,
		Agent:          cfg.agentName,
		Timeout:        int64(cfg.timeout),
		Options:        cfg.queueOptions,
	}
	if !reflect.DeepEqual(cfg.provider, agent.provider) {
		job.Provider = &cfg.provider
	}

	return job, job.readUploads(ctx, registry.basePath)
}

// sameFunctions reports whether c has as many functions of each kind as
// agent, and tools of the same names, since functions can't be compared.
func (c runConfig) sameFunctions(agent runConfig) bool {
	return slices.EqualFunc(c.tools, agent.tools, func(a, b Tool) bool { return a.Spec().Name == b.Spec().Name }) &&
		len(c.stopWhen) == len(agent.stopWhen) &&
		len(c.prepareSteps) == len(agent.prepareSteps) &&
		len(c.onStart) == len(agent.onStart) &&
		len(c.onStepStart) == len(agent.onStepStart) &&
		len(c.onStepFinish) == len(agent.onStepFinish) &&
		len(c.onToolStart) == len(agent.onToolStart) &&
		len(c.onToolFinish) == len(agent.onToolFinish) &&
		len(c.middlewares) == len(agent.middlewares) &&
		(c.repairToolCall == nil) == (agent.repairToolCall == nil) &&
		c.steering == nil && c.steeringFn == nil
}

// readUploads reads uploaded files into the prompt, because a worker can't
// open their temporary files.
func (s *promptSettings) readUploads(ctx context.Context, basePath string) error {
	for i := range s.Attachments {
		if s.Attachments[i].Kind == AttachmentUpload {
			if err := s.Attachments[i].resolve(ctx, basePath); err != nil {
				return err
			}
		}
	}
	for _, message := range s.Messages {
		for i, part := range message.Parts {
			if part.Attachment == nil || part.Attachment.Kind != AttachmentUpload {
				continue
			}
			attachment := *part.Attachment
			if err := attachment.resolve(ctx, basePath); err != nil {
				return err
			}
			message.Parts[i].Attachment = &attachment
		}
	}

	return nil
}
