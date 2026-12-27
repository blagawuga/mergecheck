package run

// Verdict values.
const (
	VerdictPass        = "pass"
	VerdictFail        = "fail"
	VerdictConflict    = "conflict"
	VerdictTimeout     = "timeout"
	VerdictInterrupted = "interrupted"
	VerdictError       = "error"
)

// RunResult is the outcome of testing one tree: the base, one branch, or a pair.
type RunResult struct {
	Branches   []string `json:"branches"`
	Verdict    string   `json:"verdict"`
	FailedStep string   `json:"failed_step,omitempty"` // "setup" or "test"
	Failures   []string `json:"failures,omitempty"`
	OutputTail string   `json:"output_tail,omitempty"`
	DurationMS int64    `json:"duration_ms"`
}

// Report is the full machine-readable result of a run.
type Report struct {
	Tool         string      `json:"tool"`
	Version      string      `json:"version"`
	Repo         string      `json:"repo"`
	Base         string      `json:"base"`
	Branches     []string    `json:"branches"`
	Verdict      string      `json:"verdict"`
	TestCommand  string      `json:"test_command,omitempty"`
	TestSource   string      `json:"test_source,omitempty"`
	SetupCommand string      `json:"setup_command,omitempty"`
	MergedCommit string      `json:"merged_commit,omitempty"`
	DurationMS   int64       `json:"duration_ms"`
	FailedStep   string      `json:"failed_step,omitempty"`
	Failures     []string    `json:"failures,omitempty"`
	OutputTail   string      `json:"output_tail,omitempty"`
	BaseRun      *RunResult  `json:"base_run,omitempty"`
	Singles      []RunResult `json:"singles,omitempty"`
	Pairs        []RunResult `json:"pairs,omitempty"`
	Warnings     []string    `json:"warnings,omitempty"`
	Hint         string      `json:"hint,omitempty"`
	Message      string      `json:"message,omitempty"`
}

// How much test output a report carries.
const (
	tailLines = 40
	tailBytes = 8 << 10
)
