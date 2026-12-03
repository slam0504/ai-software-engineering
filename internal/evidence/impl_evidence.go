package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/plan"
)

// PlanContextLoader loads the committed plan and risk policy at a given commit OID.
// ContextLoader already satisfies this interface.
type PlanContextLoader interface {
	LoadAt(commitOID, planID string) (plan.Plan, plan.RiskPolicy, error)
}

// ImplRunSpec identifies a TaskRun implementation test execution (B5 §5.1(6)).
// Deliberately carries NO Command field: the runner loads TestContract.Command
// exclusively from LoadAt(PlanCommit, PlanID).
type ImplRunSpec struct {
	TaskRunID   string
	PlanID      string
	TaskID      string
	PlanCommit  string        // authoritative gate2 base_commit OID
	BaseCommit  string        // snapshot implementation_base_commit OID
	HeadRef     string        // ref or commit OID; rev-parsed to full OID by runner
	Timeout     time.Duration // default 10m
	OutputLimit int           // default 4MB
}

type exitCoder interface{ ExitCode() int }

// RunImplementationEvidence executes the committed TestContract.Command for
// (PlanID, TaskID) at PlanCommit inside a detached worktree checked out at
// the rev-parsed HeadRef commit, verifies BaseCommit is an ancestor of
// HeadCommit, persists stdout/stderr to CAS, and returns a schema v1
// ImplementationEvidence record (B5 §5.1(6)).
func RunImplementationEvidence(
	ctx context.Context,
	repoRoot, casDir, registryPath string,
	ld PlanContextLoader,
	rs ImplRunSpec,
	ulid func() string,
	now func() string,
) (ev ImplementationEvidence, err error) {
	timeout := rs.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	outputLimit := rs.OutputLimit
	if outputLimit <= 0 {
		outputLimit = defaultOutputLimit
	}

	// Enforce the immediate D3 trust-boundary guard before loading or
	// spawning any git/test subprocess.
	canonicalRoot, err := validateTrustedRepo(repoRoot)
	if err != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: %w", err)
	}
	if err := validateTrustedImplInputs(casDir, registryPath, rs); err != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: %w", err)
	}
	if ld == nil || ulid == nil || now == nil {
		return ImplementationEvidence{}, errors.New("evidence: impl run: loader, ulid, and now callbacks are required")
	}

	planCommitOID, err := revParseCommit(canonicalRoot, rs.PlanCommit)
	if err != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: resolve plan_commit %q: %w", rs.PlanCommit, err)
	}
	baseCommitOID, err := revParseCommit(canonicalRoot, rs.BaseCommit)
	if err != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: resolve base_commit %q: %w", rs.BaseCommit, err)
	}
	headCommitOID, err := revParseCommit(canonicalRoot, rs.HeadRef)
	if err != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: resolve head_ref %q: %w", rs.HeadRef, err)
	}

	if err := verifyAncestor(canonicalRoot, baseCommitOID, headCommitOID); err != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: %w", err)
	}

	pl, _, err := ld.LoadAt(planCommitOID, rs.PlanID)
	if err != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: load plan at %s: %w", planCommitOID, err)
	}
	task, ok := findTask(pl, rs.TaskID)
	if !ok {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: task %q not found in plan %q at %s", rs.TaskID, rs.PlanID, planCommitOID)
	}
	if err := validateImplWorktreeCommand(canonicalRoot, task.TestContract.Command); err != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: %w", err)
	}

	evidenceID := ulid()
	w, err := NewWorktree(canonicalRoot, headCommitOID, registryPath, evidenceID)
	if err != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: new worktree: %w", err)
	}
	defer func() {
		if rmErr := w.Remove(canonicalRoot, registryPath); rmErr != nil && err == nil {
			err = fmt.Errorf("evidence: impl run: remove worktree: %w", rmErr)
			ev = ImplementationEvidence{}
		}
	}()
	if err := validateImplWorktreeCommand(w.Dir, task.TestContract.Command); err != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: %w", err)
	}

	startedAt := now()
	exitCode, stdoutBytes, stderrBytes, abortReason, rErr := runCommand(ctx, w.Dir, task.TestContract.Command, timeout, outputLimit)
	finishedAt := now()
	if rErr != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: %w", rErr)
	}

	stdoutDigest, _, cErr := PutCAS(casDir, stdoutBytes)
	if cErr != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: store stdout in CAS: %w", cErr)
	}
	stderrDigest, _, cErr := PutCAS(casDir, stderrBytes)
	if cErr != nil {
		return ImplementationEvidence{}, fmt.Errorf("evidence: impl run: store stderr in CAS: %w", cErr)
	}

	result := "failed"
	if abortReason != "" {
		result = "error"
	} else if exitCode == 0 {
		result = "green"
	}

	ev = ImplementationEvidence{
		SchemaVersion: 1,
		EvidenceID:    evidenceID,
		TaskRunID:     rs.TaskRunID,
		Kind:          "test_run",
		PlanCommit:    planCommitOID,
		BaseCommit:    baseCommitOID,
		HeadCommit:    headCommitOID,
		Command:       task.TestContract.Command,
		CWD:           "worktree:" + evidenceID,
		ExitCode:      exitCode,
		StdoutDigest:  stdoutDigest,
		StderrDigest:  stderrDigest,
		StartedAt:     startedAt,
		FinishedAt:    finishedAt,
		Result:        result,
	}
	return ev, nil
}

func validateTrustedImplInputs(casDir, registryPath string, rs ImplRunSpec) error {
	if err := validateTrustedStatePath("cas_dir", casDir); err != nil {
		return err
	}
	if err := validateTrustedStatePath("registry_path", registryPath); err != nil {
		return err
	}
	if err := validateTrustedIdentifier("task_run_id", rs.TaskRunID); err != nil {
		return err
	}
	if err := validateTrustedIdentifier("plan_id", rs.PlanID); err != nil {
		return err
	}
	if err := validateTrustedIdentifier("task_id", rs.TaskID); err != nil {
		return err
	}
	if err := validateTrustedCommitRef("plan_commit", rs.PlanCommit); err != nil {
		return err
	}
	if err := validateTrustedCommitRef("base_commit", rs.BaseCommit); err != nil {
		return err
	}
	if err := validateTrustedCommitRef("head_ref", rs.HeadRef); err != nil {
		return err
	}
	return nil
}

func validateImplWorktreeCommand(root string, cmd plan.Command) error {
	if err := validateTrustedCommand(root, cmd); err != nil {
		return err
	}
	if err := rejectAbsoluteCommandToken("executable", cmd.Executable); err != nil {
		return err
	}
	for i, arg := range cmd.Argv {
		label := fmt.Sprintf("argv[%d]", i)
		if err := rejectAbsoluteCommandToken(label, arg); err != nil {
			return err
		}
		if _, val, hasEq := strings.Cut(arg, "="); hasEq && val != "" {
			if err := rejectAbsoluteCommandToken(label+" value", val); err != nil {
				return err
			}
		}
	}
	return nil
}

func rejectAbsoluteCommandToken(label, token string) error {
	if filepath.IsAbs(token) || strings.HasPrefix(token, "/") || strings.HasPrefix(token, `\`) {
		return fmt.Errorf("%w: %s %q uses absolute path; implementation evidence commands must run inside detached worktree", ErrUntrustedTarget, label, token)
	}
	return nil
}

func revParseCommit(repoRoot, ref string) (string, error) {
	out, err := runGit(repoRoot, nil, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	oid := strings.TrimSpace(string(out))
	if oid == "" {
		return "", fmt.Errorf("empty OID for %q", ref)
	}
	return oid, nil
}

func verifyAncestor(repoRoot, ancestor, descendant string) error {
	if _, err := runGit(repoRoot, nil, "merge-base", "--is-ancestor", ancestor, descendant); err != nil {
		var ec exitCoder
		if errors.As(err, &ec) && ec.ExitCode() == 1 {
			return fmt.Errorf("base_commit %s is not an ancestor of head_commit %s", ancestor, descendant)
		}
		return fmt.Errorf("merge-base check %s..%s: %w", ancestor, descendant, err)
	}
	return nil
}

// ImplementationEvidenceDigest computes the canonical JSON SHA-256 digest of ev.
func ImplementationEvidenceDigest(ev ImplementationEvidence) (string, error) {
	if ev.SchemaVersion != 1 {
		return "", fmt.Errorf("evidence: implementation_evidence schema_version must be 1, got %d", ev.SchemaVersion)
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// VerifyImplementationEvidenceSet verifies Gate 3 provenance requirements for
// a TaskRun's complete implementation_evidence set (B5 §§5.1(6), 5.3(5)):
//   - evs must be non-empty;
//   - every record must belong to taskRunID, have schema_version == 1, and pass
//     CAS artifact re-read verification (stdout_digest & stderr_digest);
//   - at least one "test_run" record must match planCommit, baseCommit,
//     promotionHead, result=="green" (exit_code==0), and Command == reloaded
//     task.TestContract.Command from LoadAt(planCommit, planID).
func VerifyImplementationEvidenceSet(
	casDir string,
	ld PlanContextLoader,
	taskRunID, planID, taskID, planCommit, baseCommit, promotionHead string,
	evs []ImplementationEvidence,
) error {
	if len(evs) == 0 {
		return fmt.Errorf("evidence: taskrun %s has no implementation_evidence records", taskRunID)
	}
	if ld == nil {
		return errors.New("evidence: verify implementation evidence: nil PlanContextLoader")
	}
	pl, _, err := ld.LoadAt(planCommit, planID)
	if err != nil {
		return fmt.Errorf("evidence: verify implementation evidence: load plan at %s: %w", planCommit, err)
	}
	task, ok := findTask(pl, taskID)
	if !ok {
		return fmt.Errorf("evidence: verify implementation evidence: task %q not found in plan %q at %s", taskID, planID, planCommit)
	}

	hasQualifyingGreen := false
	for _, ev := range evs {
		if err := validateImplementationEvidence(ev); err != nil {
			return fmt.Errorf("evidence: %s: %w", ev.EvidenceID, err)
		}
		if ev.TaskRunID != taskRunID {
			return fmt.Errorf("evidence: record %s belongs to task_run_id %q, want %q", ev.EvidenceID, ev.TaskRunID, taskRunID)
		}
		if _, err := OpenCAS(casDir, ev.StdoutDigest); err != nil {
			return fmt.Errorf("evidence: verify stdout CAS for %s: %w", ev.EvidenceID, err)
		}
		if _, err := OpenCAS(casDir, ev.StderrDigest); err != nil {
			return fmt.Errorf("evidence: verify stderr CAS for %s: %w", ev.EvidenceID, err)
		}
		if ev.Kind == "test_run" &&
			ev.PlanCommit == planCommit &&
			ev.BaseCommit == baseCommit &&
			ev.HeadCommit == promotionHead &&
			ev.Result == "green" &&
			ev.ExitCode == 0 &&
			ev.Command.Executable == task.TestContract.Command.Executable &&
			slices.Equal(ev.Command.Argv, task.TestContract.Command.Argv) {
			hasQualifyingGreen = true
		}
	}
	if !hasQualifyingGreen {
		return fmt.Errorf("evidence: taskrun %s lacks qualifying green test_run for plan_commit=%s base=%s head=%s", taskRunID, planCommit, baseCommit, promotionHead)
	}
	return nil
}
