package workflow

// RunCompleted is dispatched when a workflow's Handle method returns nil.
// Event listeners receive the context values captured when the run started.
type RunCompleted struct {
	// RunID is the ID of the completed run.
	RunID RunID
	// Workflow is the workflow's registered name.
	Workflow string
}

// RunFailed is dispatched after a run fails permanently and any Failed hook on
// the workflow has run. Laravel also reports the error through the
// application's error reporter.
type RunFailed struct {
	// RunID is the ID of the failed run.
	RunID RunID
	// Workflow is the workflow's registered name.
	Workflow string
	// Err is the error that ended the run.
	Err error
}

// RunCancelled is dispatched when [Cancel] or workflow:cancel stops a run.
type RunCancelled struct {
	// RunID is the ID of the cancelled run.
	RunID RunID
	// Workflow is the workflow's registered name.
	Workflow string
	// Reason is the optional explanation passed to [Cancel].
	Reason string
}
