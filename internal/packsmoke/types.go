// Package packsmoke implements the B3b L1 packaged-app startup and bundle
// smoke verification engine with single-layer direct process custody via
// internal/proc and a single monotonic deadline across all phases.
package packsmoke

import (
	"fmt"
	"time"
)

// Step name constants reported in Result.Steps and evidence files.
const (
	StepArtifactVerify  = "artifact_verify"
	StepSafeExtract     = "safe_extract"
	StepBundleCLI       = "bundle_cli"
	StepNativeGate      = "native_gate"
	StepAppLaunch       = "app_launch"
	StepAuditCheckpoint = "audit_checkpoint"
	StepTeardown        = "teardown"
)

// Overall verdict constants.
const (
	OverallPass = "PASS"
	OverallFail = "FAIL"
)

// StepStatus represents the status of an individual smoke step.
type StepStatus string

const (
	StatusPass StepStatus = "PASS"
	StatusFail StepStatus = "FAIL"
	StatusSkip StepStatus = "SKIP"
)

// RequiredSteps returns the ordered list of all mandatory steps required for
// an overall PASS verdict.
func RequiredSteps() []string {
	return []string{
		StepArtifactVerify,
		StepSafeExtract,
		StepNativeGate,
		StepBundleCLI,
		StepAppLaunch,
		StepAuditCheckpoint,
		StepTeardown,
	}
}

// BoolPtr returns a pointer to v for optional boolean config fields.
func BoolPtr(v bool) *bool {
	return &v
}

// StepResult records the outcome of a single smoke verification step.
type StepResult struct {
	Name       string     `json:"name"`
	Status     StepStatus `json:"status"`
	RC         int        `json:"rc"`
	Message    string     `json:"message,omitempty"`
	DurationMS int64      `json:"duration_ms"`
	Details    any        `json:"details,omitempty"`
}

// ArtifactInput describes the input archive (.zip or .tgz) and expected
// provenance metadata for identity verification.
type ArtifactInput struct {
	Path                 string `json:"path"`
	RunID                string `json:"run_id,omitempty"`
	ExpectedRunID        string `json:"expected_run_id,omitempty"`
	Attempt              string `json:"attempt,omitempty"`
	HeadSHA              string `json:"head_sha,omitempty"`
	ExpectedHeadSHA      string `json:"expected_head_sha,omitempty"`
	ArtifactID           string `json:"artifact_id,omitempty"`
	ExpectedArtifactID   string `json:"expected_artifact_id,omitempty"`
	ArtifactName         string `json:"artifact_name,omitempty"`
	ExpectedArtifactName string `json:"expected_artifact_name,omitempty"`
	APIDigest            string `json:"api_digest,omitempty"`
	ExpectedSHA256       string `json:"expected_sha256,omitempty"`
}

// ArtifactReport records verified artifact provenance and cryptographic digests.
type ArtifactReport struct {
	InputKind    string `json:"input_kind"`
	RunID        string `json:"run_id,omitempty"`
	Attempt      string `json:"attempt,omitempty"`
	HeadSHA      string `json:"head_sha,omitempty"`
	ArtifactID   string `json:"artifact_id,omitempty"`
	ArtifactName string `json:"artifact_name,omitempty"`
	APIDigest    string `json:"api_digest,omitempty"`
	ZIPSHA256    string `json:"zip_sha256,omitempty"`
	TGZSHA256    string `json:"tgz_sha256,omitempty"`
	BinarySHA256 string `json:"binary_sha256,omitempty"`
}

// ExtractLimits bounds archive extraction against zip/tar bombs.
type ExtractLimits struct {
	MaxTGZBytes        int64
	MaxFiles           int
	MaxTotalBytes      int64
	MaxSingleFileBytes int64
}

func (l ExtractLimits) withDefaults() ExtractLimits {
	out := l
	if out.MaxTGZBytes <= 0 {
		out.MaxTGZBytes = 512 * 1024 * 1024
	}
	if out.MaxFiles <= 0 {
		out.MaxFiles = 50000
	}
	if out.MaxTotalBytes <= 0 {
		out.MaxTotalBytes = 2 * 1024 * 1024 * 1024
	}
	if out.MaxSingleFileBytes <= 0 {
		out.MaxSingleFileBytes = 512 * 1024 * 1024
	}
	return out
}

// CLIPins holds the pinned CLI versions read dynamically from tools/*/package.json.
type CLIPins struct {
	ClaudeVersion string `json:"claude_version"`
	CodexVersion  string `json:"codex_version"`
}

// CLIProbeDetail records validation and --version probe results for a single bundled CLI.
type CLIProbeDetail struct {
	Name              string `json:"name"`
	EntryPath         string `json:"entry_path"`
	CanonicalPath     string `json:"canonical_path"`
	PinnedVersion     string `json:"pinned_version"`
	ActualVersion     string `json:"actual_version"`
	RawOutput         string `json:"raw_output"`
	ExitCode          int    `json:"exit_code"`
	CleanupIncomplete bool   `json:"cleanup_incomplete"`
}

// CLIReport summarizes bundled CLI and node runtime observations.
type CLIReport struct {
	ToolsDir    string         `json:"tools_dir"`
	NodePath    string         `json:"node_path"`
	NodeVersion string         `json:"node_version"`
	Claude      CLIProbeDetail `json:"claude"`
	Codex       CLIProbeDetail `json:"codex"`
}

// AuditCheckpointData mirrors the verified payload fields of startup / frontend_ready.
type AuditCheckpointData struct {
	Workspace       string `json:"workspace"`
	WorkspaceSource string `json:"workspace_source"`
	StartupError    string `json:"startup_error"`
	ToolsDir        string `json:"tools_dir"`
	ToolsSource     string `json:"tools_source"`
	NodePath        string `json:"node_path,omitempty"`
	Node            string `json:"node,omitempty"`
}

// AuditReport summarizes audit.jsonl chain and checkpoint verification.
type AuditReport struct {
	Path               string               `json:"path"`
	TotalLines         int                  `json:"total_lines"`
	ChainedLines       int                  `json:"chained_lines"`
	LegacyLines        int                  `json:"legacy_lines"`
	StartupCount       int                  `json:"startup_count"`
	FrontendReadyCount int                  `json:"frontend_ready_count"`
	Startup            *AuditCheckpointData `json:"startup,omitempty"`
	FrontendReady      *AuditCheckpointData `json:"frontend_ready,omitempty"`
}

// TeardownReport records single-layer direct custody termination evidence.
type TeardownReport struct {
	Custody           string `json:"custody"`
	PGID              int    `json:"pgid,omitempty"`
	Exited            bool   `json:"exited"`
	ExitCode          int    `json:"exit_code"`
	CleanupIncomplete bool   `json:"cleanup_incomplete"`
	TermConverged     bool   `json:"term_converged"`
	Residual          int    `json:"residual"`
	Error             string `json:"error,omitempty"`
}

// Config configures a packsmoke run. Zero values for AllowNative and FakeMode
// fail closed when attempting to launch a native app.
type Config struct {
	Artifact             ArtifactInput
	ExtractDir           string
	WorkspaceDir         string
	WorkRoot             string
	OutputDir            string
	RepoRoot             string
	AllowNative          bool
	FakeMode             bool
	RequireFrontendReady *bool
	EnvLookup            func(string) string
	NodePath             string
	ExtraChildEnv        []string
	Limits               ExtractLimits
	TotalTimeout         time.Duration
	TeardownReserve      time.Duration
	FinalizeReserve      time.Duration
	TermGrace            time.Duration
	CLIProbeTimeout      time.Duration
	IdentityWindow       time.Duration
	ObserveTimeout       time.Duration
	PostAuditWindow      time.Duration
	PollInterval         time.Duration
	KeepArtifacts        bool
}

// Result is the complete smoke evidence payload serialized to result.json.
type Result struct {
	Overall       string          `json:"overall"`
	ExitCode      int             `json:"exit_code"`
	Error         string          `json:"error,omitempty"`
	Mode          string          `json:"mode"`
	StartedAt     string          `json:"started_at"`
	FinishedAt    string          `json:"finished_at"`
	Deadline      string          `json:"deadline"`
	Workspace     string          `json:"workspace,omitempty"`
	AppBundlePath string          `json:"app_bundle_path,omitempty"`
	AppBinaryPath string          `json:"app_binary_path,omitempty"`
	Artifact      *ArtifactReport `json:"artifact,omitempty"`
	CLI           *CLIReport      `json:"cli,omitempty"`
	Audit         *AuditReport    `json:"audit,omitempty"`
	Teardown      TeardownReport  `json:"teardown"`
	Steps         []StepResult    `json:"steps"`
	AppStderrTail string          `json:"app_stderr_tail,omitempty"`
}

// ComputeOverall derives the overall verdict strictly by cross-checking
// required step completeness, step statuses/exit codes, teardown convergence,
// and absence of evidence I/O errors.
func ComputeOverall(res *Result, ioErr error) (string, int) {
	if res == nil || ioErr != nil {
		return OverallFail, 1
	}

	required := RequiredSteps()
	byName := make(map[string]StepResult, len(res.Steps))
	for _, st := range res.Steps {
		if _, dup := byName[st.Name]; dup {
			return OverallFail, 1
		}
		if st.Status != StatusPass || st.RC != 0 {
			return OverallFail, 1
		}
		byName[st.Name] = st
	}

	for _, req := range required {
		st, ok := byName[req]
		if !ok || st.Status != StatusPass || st.RC != 0 {
			return OverallFail, 1
		}
	}

	td := res.Teardown
	if td.Custody != "proc_direct" || !td.Exited || td.CleanupIncomplete || !td.TermConverged || td.Residual != 0 {
		return OverallFail, 1
	}

	return OverallPass, 0
}

func (c Config) requireFrontendReady() bool {
	if c.RequireFrontendReady == nil {
		return true
	}
	return *c.RequireFrontendReady
}

// procGroupCleanupOverhead mirrors internal/proc's bounded 1s cleanup window
// after process leader exit.
const procGroupCleanupOverhead = time.Second

// defaultFinalizeReserve is the budget reserved at the end of TotalTimeout for
// synchronous evidence finalization (steps/*.json, audit.jsonl, result.json)
// without spawning detached background I/O goroutines.
const defaultFinalizeReserve = 500 * time.Millisecond

type resolvedTimeouts struct {
	total           time.Duration
	teardownReserve time.Duration
	finalizeReserve time.Duration
	termGrace       time.Duration
	cliProbe        time.Duration
	identityWindow  time.Duration
	observeTimeout  time.Duration
	postAuditWindow time.Duration
	pollInterval    time.Duration
}

func resolveTimeouts(c Config) (resolvedTimeouts, error) {
	total := c.TotalTimeout
	if total == 0 {
		total = 60 * time.Second
	}
	if c.FinalizeReserve < 0 {
		return resolvedTimeouts{}, fmt.Errorf("FinalizeReserve must be non-negative, got %s", c.FinalizeReserve)
	}
	finalizeReserve := c.FinalizeReserve
	if finalizeReserve == 0 {
		finalizeReserve = defaultFinalizeReserve
	}
	if total <= procGroupCleanupOverhead+finalizeReserve {
		return resolvedTimeouts{}, fmt.Errorf("TotalTimeout (%s) must exceed proc group cleanup overhead (%s) + FinalizeReserve (%s)", total, procGroupCleanupOverhead, finalizeReserve)
	}

	reserve := c.TeardownReserve
	if reserve == 0 {
		reserve = 8 * time.Second
		if maxDefault := total / 3; maxDefault < reserve {
			reserve = maxDefault
		}
		minDefaultReserve := procGroupCleanupOverhead + 200*time.Millisecond
		if reserve < minDefaultReserve {
			reserve = minDefaultReserve
		}
	}
	if reserve <= 0 || reserve >= total {
		return resolvedTimeouts{}, fmt.Errorf("TeardownReserve (%s) must be in (0, TotalTimeout=%s)", reserve, total)
	}
	if reserve+finalizeReserve >= total {
		return resolvedTimeouts{}, fmt.Errorf("TeardownReserve (%s) + FinalizeReserve (%s) must be less than TotalTimeout (%s)", reserve, finalizeReserve, total)
	}

	grace := c.TermGrace
	if grace == 0 {
		grace = 3 * time.Second
		if avail := reserve - procGroupCleanupOverhead; avail > 0 && grace > avail/2 {
			grace = avail / 2
		}
	}
	if grace <= 0 || grace+procGroupCleanupOverhead > reserve {
		return resolvedTimeouts{}, fmt.Errorf("TermGrace (%s) + cleanup overhead (%s) must not exceed TeardownReserve (%s)", grace, procGroupCleanupOverhead, reserve)
	}

	cliProbe := c.CLIProbeTimeout
	if cliProbe == 0 {
		cliProbe = 10 * time.Second
	}
	if cliProbe <= 0 {
		return resolvedTimeouts{}, fmt.Errorf("CLIProbeTimeout must be positive, got %s", cliProbe)
	}

	idWin := c.IdentityWindow
	if idWin == 0 {
		idWin = 300 * time.Millisecond
	}
	if idWin < 0 {
		return resolvedTimeouts{}, fmt.Errorf("IdentityWindow must be non-negative, got %s", idWin)
	}

	obs := c.ObserveTimeout
	if obs == 0 {
		obs = 15 * time.Second
	}
	if obs <= 0 {
		return resolvedTimeouts{}, fmt.Errorf("ObserveTimeout must be positive, got %s", obs)
	}

	postWin := c.PostAuditWindow
	if postWin == 0 {
		postWin = 300 * time.Millisecond
	}
	if postWin < 0 {
		return resolvedTimeouts{}, fmt.Errorf("PostAuditWindow must be non-negative, got %s", postWin)
	}

	poll := c.PollInterval
	if poll == 0 {
		poll = 50 * time.Millisecond
	}
	if poll <= 0 {
		return resolvedTimeouts{}, fmt.Errorf("PollInterval must be positive, got %s", poll)
	}

	out := resolvedTimeouts{
		total:           total,
		teardownReserve: reserve,
		finalizeReserve: finalizeReserve,
		termGrace:       grace,
		cliProbe:        cliProbe,
		identityWindow:  idWin,
		observeTimeout:  obs,
		postAuditWindow: postWin,
		pollInterval:    poll,
	}
	return out, nil
}
