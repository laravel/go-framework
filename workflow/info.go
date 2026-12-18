package workflow

import (
	"encoding/json/jsontext"
	"maps"
	"strings"
	"time"
)

// RunSummary describes a run as returned by [Runs] and workflow:list --json.
// Use [Find] with its ID to read the steps, output, or error.
type RunSummary struct {
	ID         RunID             `json:"id"`
	Workflow   string            `json:"workflow"`
	Status     Status            `json:"status"`
	Attributes map[string]string `json:"attributes"`
	WakeAt     time.Time         `json:"wake_at,omitzero"`
	CreatedAt  time.Time         `json:"created_at"`
	FinishedAt time.Time         `json:"finished_at,omitzero"`
}

// RunInfo summarizes a workflow run's status, steps, attributes, and output or
// error as returned by [Find] and [WaitingFor]. It encodes directly to JSON so
// HTTP handlers can return it for status or progress views.
type RunInfo struct {
	// ID is the run's unique identifier.
	ID RunID `json:"id"`
	// Workflow is the workflow's registered name.
	Workflow string `json:"workflow"`
	// Status is the run's current lifecycle [Status].
	Status Status `json:"status"`
	// Output holds the workflow's JSON-encoded return value, or nil if the run
	// has not completed or its data was purged.
	Output jsontext.Value `json:"output"`
	// Error holds the failure message for a [Failed] run or the cancellation
	// reason for a [Cancelled] run.
	Error string `json:"error,omitempty"`
	// WakeAt is the next scheduled wake-up time, or the zero time if the run
	// has ended or is waiting only for a resume.
	WakeAt time.Time `json:"wake_at,omitzero"`
	// CreatedAt is when the run started.
	CreatedAt time.Time `json:"created_at"`
	// FinishedAt is when the run completed, failed, or was cancelled, or the
	// zero time if it is still active.
	FinishedAt time.Time `json:"finished_at,omitzero"`
	// Attributes holds the labels set at start or via [Run.SetAttribute].
	Attributes map[string]string `json:"attributes"`
	// Purged reports whether the run's payload data was deleted on completion
	// because it started with [PendingStart.PurgeWhenFinished].
	Purged bool `json:"purged"`
	// Steps lists the run's steps, sleeps, waits, inbox reads, and clock reads
	// in the order the run first reached them.
	Steps []StepInfo `json:"steps"`
}

// StepInfo describes a single step, sleep, wait, inbox read, or clock read
// recorded in a [RunInfo].
type StepInfo struct {
	// Kind identifies whether this entry is a step, sleep, wait, inbox read,
	// or clock read.
	Kind Kind `json:"kind"`
	// Name is the step or sleep name, the wait token, the inbox token and
	// read number (such as "expenses.7.votes #2"), or the numbered clock read
	// (such as "now 1").
	Name string `json:"name"`
	// Status is the entry's current [Status].
	Status Status `json:"status"`
	// Tries is how many attempts the step has made. Replaced steps in tests
	// report 0.
	Tries int `json:"tries"`
	// Error holds the error message from the step's most recent failed try.
	Error string `json:"error,omitempty"`
	// WakeAt is when the sleep ends, the wait times out, or the next retry is
	// scheduled, or the zero time.
	WakeAt time.Time `json:"wake_at,omitzero"`
	// StartedAt is when the run first reached this entry.
	StartedAt time.Time `json:"started_at"`
	// FinishedAt is when the entry completed or failed, or the zero time.
	FinishedAt time.Time `json:"finished_at,omitzero"`
	// TimedOut reports whether a wait or inbox read timed out without
	// receiving a value.
	TimedOut bool `json:"timed_out"`
}

// NewRunInfo builds a [RunInfo] snapshot from a stored [RunRecord] and its
// journal entries.
func NewRunInfo(run RunRecord, entries []Entry) RunInfo {
	info := RunInfo{
		ID:         run.ID,
		Workflow:   run.Workflow,
		Status:     run.Status,
		Error:      run.Error,
		CreatedAt:  run.CreatedAt,
		FinishedAt: run.FinishedAt,
		Attributes: maps.Clone(run.Attributes),
		Purged:     run.Purge && run.Status.Ended(),
		Steps:      make([]StepInfo, len(entries)),
	}
	if info.Attributes == nil {
		info.Attributes = map[string]string{}
	}
	if !run.Status.Ended() {
		info.WakeAt = run.WakeAt
	}
	if run.Output != "" {
		info.Output = jsontext.Value(run.Output)
	}
	for i, entry := range entries {
		waits := entry.Kind == KindWait || entry.Kind == KindInbox
		info.Steps[i] = StepInfo{
			Kind:       entry.Kind,
			Name:       entry.Name,
			Status:     entry.Status,
			Tries:      entry.Tries,
			Error:      entry.Error,
			WakeAt:     entry.WakeAt,
			StartedAt:  entry.StartedAt,
			FinishedAt: entry.FinishedAt,
			TimedOut:   waits && entry.Status == Completed && entry.Output == "",
		}
	}

	return info
}

// WaitingFor returns the token names that the run is currently waiting on via
// [Run.WaitFor], [Run.WaitWithin], or an [Inbox].
func (r RunInfo) WaitingFor() []string {
	if r.Status.Ended() {
		return nil
	}
	var tokens []string
	for _, step := range r.Steps {
		if step.Status != Pending {
			continue
		}
		switch step.Kind {
		case KindWait:
			tokens = append(tokens, step.Name)
		case KindInbox:
			if i := strings.LastIndex(step.Name, " #"); i >= 0 {
				tokens = append(tokens, step.Name[:i])
			}
		}
	}

	return tokens
}

// Step looks up a recorded step, sleep, wait, inbox read, or clock read by
// kind and name, returning false if the run has not reached it.
func (r RunInfo) Step(kind Kind, name string) (StepInfo, bool) {
	for _, step := range r.Steps {
		if step.Kind == kind && step.Name == name {
			return step, true
		}
	}

	return StepInfo{}, false
}
