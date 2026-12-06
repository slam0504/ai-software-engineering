package packsmoke

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/proc"
)

// Run executes the complete B3b L1 packaged-app smoke pipeline under a single
// monotonic deadline and single-layer direct process custody via internal/proc.
func Run(ctx context.Context, cfg Config) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	now := time.Now().UTC()
	res := &Result{
		Overall:   OverallFail,
		ExitCode:  1,
		Mode:      modeLabel(cfg.FakeMode),
		StartedAt: now.Format(time.RFC3339Nano),
		Teardown: TeardownReport{
			Custody: "none",
		},
	}

	timeouts, err := resolveTimeouts(cfg)
	if err != nil {
		return finalizeFailEarly(ctx, cfg, res, err)
	}

	absoluteDeadline := time.Now().Add(timeouts.total)
	if parentDeadline, ok := ctx.Deadline(); ok && parentDeadline.Before(absoluteDeadline) {
		absoluteDeadline = parentDeadline
	}
	res.Deadline = absoluteDeadline.UTC().Format(time.RFC3339Nano)

	remaining := time.Until(absoluteDeadline)
	if remaining <= timeouts.teardownReserve+timeouts.finalizeReserve {
		return finalizeFailEarly(ctx, cfg, res, fmt.Errorf("remaining budget (%s) does not exceed teardown + finalize reserve (%s + %s)", remaining, timeouts.teardownReserve, timeouts.finalizeReserve))
	}

	teardownDeadline := absoluteDeadline.Add(-timeouts.finalizeReserve)
	workDeadline := teardownDeadline.Add(-timeouts.teardownReserve)
	runCtx, runCancel := context.WithDeadline(ctx, absoluteDeadline)
	defer runCancel()
	teardownCtx, teardownCancel := context.WithDeadline(ctx, teardownDeadline)
	defer teardownCancel()
	workCtx, workCancel := context.WithDeadline(ctx, workDeadline)
	defer workCancel()

	workRoot, cleanupRoot, err := prepareWorkRoot(cfg.WorkRoot)
	if err != nil {
		return finalizeFailEarly(runCtx, cfg, res, err)
	}
	if cleanupRoot && !cfg.KeepArtifacts {
		defer os.RemoveAll(workRoot)
	}

	extractDir := cfg.ExtractDir
	if strings.TrimSpace(extractDir) == "" {
		extractDir = filepath.Join(workRoot, "extract")
	}

	var (
		bundle             *ExtractedBundle
		canonicalWS        string
		childEnv           []string
		verifiedAuditBytes []byte
		pipelineFailed     bool
		firstErr           error
	)
	recordFailure := func(err error) {
		pipelineFailed = true
		if firstErr == nil && err != nil {
			firstErr = err
		}
	}

	// Step 1: Artifact verification.
	t0 := time.Now()
	artRep, artErr := VerifyArtifact(workCtx, cfg.Artifact)
	res.Artifact = artRep
	if artErr != nil {
		res.Steps = append(res.Steps, StepResult{
			Name:       StepArtifactVerify,
			Status:     StatusFail,
			RC:         1,
			Message:    artErr.Error(),
			DurationMS: time.Since(t0).Milliseconds(),
		})
		recordFailure(artErr)
	} else {
		res.Steps = append(res.Steps, StepResult{
			Name:       StepArtifactVerify,
			Status:     StatusPass,
			RC:         0,
			DurationMS: time.Since(t0).Milliseconds(),
			Details:    artRep,
		})
	}

	// Step 2: Safe extraction.
	if pipelineFailed {
		res.Steps = append(res.Steps, skippedStep(StepSafeExtract, "skipped after artifact verification failure"))
	} else {
		t0 = time.Now()
		bundle, err = SafeExtract(workCtx, cfg.Artifact.Path, extractDir, cfg.Limits, res.Artifact)
		if err != nil {
			res.Steps = append(res.Steps, StepResult{
				Name:       StepSafeExtract,
				Status:     StatusFail,
				RC:         1,
				Message:    err.Error(),
				DurationMS: time.Since(t0).Milliseconds(),
			})
			recordFailure(err)
		} else {
			res.AppBundlePath = bundle.AppBundlePath
			res.AppBinaryPath = bundle.AppBinaryPath
			res.Steps = append(res.Steps, StepResult{
				Name:       StepSafeExtract,
				Status:     StatusPass,
				RC:         0,
				DurationMS: time.Since(t0).Milliseconds(),
				Details:    bundle,
			})
		}
	}

	// Step 3: Double native gate, isolated workspace preparation, and env sanitization
	// BEFORE executing any extracted binary (bundle CLIs or App).
	if pipelineFailed {
		res.Steps = append(res.Steps, skippedStep(StepNativeGate, "skipped after previous failure"))
	} else {
		t0 = time.Now()
		if gateErr := checkNativeGate(cfg); gateErr != nil {
			res.Steps = append(res.Steps, StepResult{
				Name:       StepNativeGate,
				Status:     StatusFail,
				RC:         1,
				Message:    gateErr.Error(),
				DurationMS: time.Since(t0).Milliseconds(),
			})
			recordFailure(gateErr)
		} else {
			ws, wsErr := prepareWorkspace(cfg.WorkspaceDir, workRoot)
			if wsErr != nil {
				res.Steps = append(res.Steps, StepResult{
					Name:       StepNativeGate,
					Status:     StatusFail,
					RC:         1,
					Message:    wsErr.Error(),
					DurationMS: time.Since(t0).Milliseconds(),
				})
				recordFailure(wsErr)
			} else {
				canonicalWS = ws
				res.Workspace = canonicalWS
				builtEnv, envErr := buildChildEnv(canonicalWS, cfg.ExtraChildEnv)
				if envErr != nil {
					res.Steps = append(res.Steps, StepResult{
						Name:       StepNativeGate,
						Status:     StatusFail,
						RC:         1,
						Message:    envErr.Error(),
						DurationMS: time.Since(t0).Milliseconds(),
					})
					recordFailure(envErr)
				} else {
					childEnv = builtEnv
					res.Steps = append(res.Steps, StepResult{
						Name:       StepNativeGate,
						Status:     StatusPass,
						RC:         0,
						DurationMS: time.Since(t0).Milliseconds(),
						Details: map[string]any{
							"mode":      res.Mode,
							"workspace": canonicalWS,
						},
					})
				}
			}
		}
	}

	// Step 4: Bundle CLI validation & --version probes.
	if pipelineFailed {
		res.Steps = append(res.Steps, skippedStep(StepBundleCLI, "skipped after previous failure"))
	} else {
		t0 = time.Now()
		repoRoot := resolveRepoRoot(cfg.RepoRoot)
		pins, pinErr := ReadCLIPins(repoRoot)
		if pinErr != nil {
			res.Steps = append(res.Steps, StepResult{
				Name:       StepBundleCLI,
				Status:     StatusFail,
				RC:         1,
				Message:    pinErr.Error(),
				DurationMS: time.Since(t0).Milliseconds(),
			})
			recordFailure(pinErr)
		} else {
			cliDeadline := time.Now().Add(timeouts.cliProbe)
			if workDeadline.Before(cliDeadline) {
				cliDeadline = workDeadline
			}
			cliCtx, cliCancel := context.WithDeadline(workCtx, cliDeadline)
			cliRep, cliErr := VerifyBundledCLIs(cliCtx, bundle.ToolsDir, pins, CLIProbeOptions{
				NodePath:  cfg.NodePath,
				TermGrace: timeouts.termGrace,
				EnvLookup: cfg.EnvLookup,
			})
			cliCancel()
			res.CLI = cliRep
			if cliErr != nil {
				res.Steps = append(res.Steps, StepResult{
					Name:       StepBundleCLI,
					Status:     StatusFail,
					RC:         1,
					Message:    cliErr.Error(),
					DurationMS: time.Since(t0).Milliseconds(),
					Details:    cliRep,
				})
				recordFailure(cliErr)
			} else {
				res.Steps = append(res.Steps, StepResult{
					Name:       StepBundleCLI,
					Status:     StatusPass,
					RC:         0,
					DurationMS: time.Since(t0).Milliseconds(),
					Details:    cliRep,
				})
			}
		}
	}

	// Step 5 & 6: Direct custody launch + identity/audit/post-audit observation.
	var (
		childProc appProc
		stdoutWG  sync.WaitGroup
	)
	if pipelineFailed {
		res.Steps = append(res.Steps,
			skippedStep(StepAppLaunch, "skipped after previous failure"),
			skippedStep(StepAuditCheckpoint, "skipped after previous failure"),
		)
	} else {
		t0 = time.Now()
		p, startErr := startAppProc(teardownCtx, proc.Config{
			Binary:    bundle.AppBinaryPath,
			Dir:       canonicalWS,
			Env:       childEnv,
			TermGrace: timeouts.termGrace,
		})
		if startErr != nil {
			res.Steps = append(res.Steps, StepResult{
				Name:       StepAppLaunch,
				Status:     StatusFail,
				RC:         1,
				Message:    fmt.Sprintf("start app: %v", startErr),
				DurationMS: time.Since(t0).Milliseconds(),
			})
			res.Steps = append(res.Steps, skippedStep(StepAuditCheckpoint, "skipped after launch failure"))
			recordFailure(startErr)
		} else {
			childProc = p
			_ = p.StdinClose()
			stdoutWG.Add(1)
			go func() {
				defer stdoutWG.Done()
				_, _ = io.Copy(io.Discard, p.StdoutReader())
			}()

			pgid := p.PGID()
			if pgid <= 0 {
				err := fmt.Errorf("invalid child pgid %d", pgid)
				res.Steps = append(res.Steps, StepResult{
					Name:       StepAppLaunch,
					Status:     StatusFail,
					RC:         1,
					Message:    err.Error(),
					DurationMS: time.Since(t0).Milliseconds(),
				})
				res.Steps = append(res.Steps, skippedStep(StepAuditCheckpoint, "skipped after invalid custody"))
				recordFailure(err)
			} else if idErr := waitAliveWindow(workCtx, p, timeouts.identityWindow, "identity"); idErr != nil {
				res.Steps = append(res.Steps, StepResult{
					Name:       StepAppLaunch,
					Status:     StatusFail,
					RC:         1,
					Message:    idErr.Error(),
					DurationMS: time.Since(t0).Milliseconds(),
				})
				res.Steps = append(res.Steps, skippedStep(StepAuditCheckpoint, "skipped after identity window failure"))
				recordFailure(idErr)
			} else {
				res.Steps = append(res.Steps, StepResult{
					Name:       StepAppLaunch,
					Status:     StatusPass,
					RC:         0,
					DurationMS: time.Since(t0).Milliseconds(),
					Details: map[string]any{
						"pgid":    pgid,
						"custody": "proc_direct",
					},
				})

				// Step 6: Audit checkpoint observation + post-audit survival window.
				auditT0 := time.Now()
				auditPath := filepath.Join(canonicalWS, ".workbench", "audit.jsonl")
				auditOpts := AuditVerifyOptions{
					ExpectedWorkspace:    canonicalWS,
					ExpectedToolsDir:     bundle.ToolsDir,
					RequireFrontendReady: cfg.requireFrontendReady(),
				}

				auditRep, rawAudit, obsErr := observeAuditCheckpoints(workCtx, p, auditPath, auditOpts, timeouts.observeTimeout, timeouts.pollInterval, workDeadline)
				if obsErr == nil {
					if postErr := waitAliveWindow(workCtx, p, timeouts.postAuditWindow, "post-audit"); postErr != nil {
						obsErr = postErr
					} else {
						auditRep, rawAudit, obsErr = VerifyAuditFileContext(workCtx, auditPath, auditOpts)
						if obsErr == nil {
							if perr := checkPrematureExit(p, "before teardown"); perr != nil {
								obsErr = perr
							}
						}
					}
				}
				if obsErr == nil {
					verifiedAuditBytes = rawAudit
				}
				res.Audit = auditRep
				if obsErr != nil {
					res.Steps = append(res.Steps, StepResult{
						Name:       StepAuditCheckpoint,
						Status:     StatusFail,
						RC:         1,
						Message:    obsErr.Error(),
						DurationMS: time.Since(auditT0).Milliseconds(),
						Details:    auditRep,
					})
					recordFailure(obsErr)
				} else {
					res.Steps = append(res.Steps, StepResult{
						Name:       StepAuditCheckpoint,
						Status:     StatusPass,
						RC:         0,
						DurationMS: time.Since(auditT0).Milliseconds(),
						Details:    auditRep,
					})
				}
			}
		}
	}

	// Step 7: Shared bounded teardown (runs on both success and failure).
	tdT0 := time.Now()
	if childProc != nil {
		var prematureBeforeTeardownErr error
		if !pipelineFailed {
			prematureBeforeTeardownErr = checkPrematureExit(childProc, "before teardown")
		}
		td := teardownProc(teardownCtx, childProc, &stdoutWG, res)
		if prematureBeforeTeardownErr != nil && td.Error == "" {
			td.Error = prematureBeforeTeardownErr.Error()
		}
		res.Teardown = td
		if prematureBeforeTeardownErr == nil && td.Custody == "proc_direct" && td.Exited && !td.CleanupIncomplete && td.TermConverged && td.Residual == 0 {
			res.Steps = append(res.Steps, StepResult{
				Name:       StepTeardown,
				Status:     StatusPass,
				RC:         0,
				DurationMS: time.Since(tdT0).Milliseconds(),
				Details:    td,
			})
		} else {
			msg := td.Error
			if prematureBeforeTeardownErr != nil {
				msg = prematureBeforeTeardownErr.Error()
			}
			if msg == "" {
				msg = fmt.Sprintf("teardown failed: exited=%v cleanup_incomplete=%v term_converged=%v residual=%d",
					td.Exited, td.CleanupIncomplete, td.TermConverged, td.Residual)
			}
			res.Steps = append(res.Steps, StepResult{
				Name:       StepTeardown,
				Status:     StatusFail,
				RC:         1,
				Message:    msg,
				DurationMS: time.Since(tdT0).Milliseconds(),
				Details:    td,
			})
			recordFailure(errors.New(msg))
		}
	} else {
		res.Steps = append(res.Steps, skippedStep(StepTeardown, "skipped because app process was not started"))
	}

	return finalizeResult(runCtx, cfg, res, verifiedAuditBytes, firstErr)
}

func modeLabel(fakeMode bool) string {
	if fakeMode {
		return "fake"
	}
	return "native"
}

func skippedStep(name, msg string) StepResult {
	return StepResult{
		Name:    name,
		Status:  StatusSkip,
		RC:      1,
		Message: msg,
	}
}

func resolveRepoRoot(configured string) string {
	if strings.TrimSpace(configured) != "" {
		return configured
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

func prepareWorkRoot(configured string) (string, bool, error) {
	if strings.TrimSpace(configured) != "" {
		if err := os.MkdirAll(configured, 0o755); err != nil {
			return "", false, fmt.Errorf("create work root %q: %w", configured, err)
		}
		abs, err := filepath.Abs(configured)
		if err != nil {
			return "", false, err
		}
		canonical, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return "", false, err
		}
		dir, err := os.MkdirTemp(canonical, "packsmoke-*")
		if err != nil {
			return "", false, err
		}
		return dir, true, nil
	}
	dir, err := os.MkdirTemp("", "packsmoke-*")
	if err != nil {
		return "", false, fmt.Errorf("create temp work root: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", false, err
	}
	return canonical, true, nil
}

func prepareWorkspace(configured, workRoot string) (string, error) {
	wsPath := strings.TrimSpace(configured)
	if wsPath == "" {
		wsPath = filepath.Join(workRoot, "workspace")
		if err := os.MkdirAll(wsPath, 0o755); err != nil {
			return "", fmt.Errorf("create isolated workspace: %w", err)
		}
	} else {
		info, err := os.Lstat(wsPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("lstat workspace %q: %w", wsPath, err)
			}
			if merr := os.MkdirAll(wsPath, 0o755); merr != nil {
				return "", fmt.Errorf("create workspace %q: %w", wsPath, merr)
			}
		} else {
			if info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("workspace %q must not be a symlink", wsPath)
			}
			if !info.IsDir() {
				return "", fmt.Errorf("workspace %q is not a directory", wsPath)
			}
		}
	}

	absWS, err := filepath.Abs(wsPath)
	if err != nil {
		return "", fmt.Errorf("resolve workspace %q: %w", wsPath, err)
	}
	canonicalWS, err := filepath.EvalSymlinks(absWS)
	if err != nil {
		return "", fmt.Errorf("canonicalize workspace %q: %w", absWS, err)
	}
	if absWS != canonicalWS {
		return "", fmt.Errorf("workspace %q is not canonical (resolves to %q)", absWS, canonicalWS)
	}
	entries, err := os.ReadDir(canonicalWS)
	if err != nil {
		return "", fmt.Errorf("read workspace %q: %w", canonicalWS, err)
	}
	if len(entries) != 0 {
		return "", fmt.Errorf("workspace %q must be empty before launch (found %d entries)", canonicalWS, len(entries))
	}
	return canonicalWS, nil
}

func checkNativeGate(cfg Config) error {
	if cfg.FakeMode {
		return nil
	}
	envLookup := cfg.EnvLookup
	if envLookup == nil {
		envLookup = os.Getenv
	}
	if !cfg.AllowNative || envLookup("B3B_ALLOW_NATIVE") != "1" {
		return errors.New("native gate blocked: both AllowNative=true and B3B_ALLOW_NATIVE=1 are required")
	}
	return nil
}

var clearedChildEnvNames = []string{
	"WORKBENCH_TOOLS_DIR",
	"WORKBENCH_MCP_COMMAND_OVERRIDE",
	"WORKBENCH_E2E_START_HIDDEN",
	"WORKBENCH_APPROVAL_TIMEOUT",
	"WORKBENCH_GITHUB_API_URL",
	"WORKBENCH_GITHUB_OWNER",
	"WORKBENCH_GITHUB_REPO",
	"WAILS_DEV",
	"VITE_DEV_SERVER_URL",
	"B3B_ALLOW_NATIVE",
}

func buildChildEnv(canonicalWorkspace string, extra []string) ([]string, error) {
	protected := make(map[string]struct{}, len(clearedChildEnvNames)+1)
	protected["WORKBENCH_WORKSPACE"] = struct{}{}
	for _, name := range clearedChildEnvNames {
		protected[name] = struct{}{}
	}
	for _, entry := range extra {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(key) == "" {
			return nil, fmt.Errorf("invalid ExtraChildEnv entry %q (expected KEY=VALUE)", entry)
		}
		if _, blocked := protected[key]; blocked {
			return nil, fmt.Errorf("ExtraChildEnv cannot override protected env var %q", key)
		}
	}

	env := make([]string, 0, len(extra)+len(clearedChildEnvNames)+1)
	env = append(env, extra...)
	for _, name := range clearedChildEnvNames {
		env = append(env, name+"=")
	}
	env = append(env, "WORKBENCH_WORKSPACE="+canonicalWorkspace)
	return env, nil
}

type appProc interface {
	PGID() int
	StdinClose() error
	StdoutReader() io.ReadCloser
	Done() <-chan struct{}
	LeaderExited() bool
	Wait() proc.Exit
	Terminate() error
	StderrSnapshot() string
}

type procAdapter struct {
	*proc.Proc
}

func (a procAdapter) StdinClose() error           { return a.Proc.Stdin.Close() }
func (a procAdapter) StdoutReader() io.ReadCloser { return a.Proc.Stdout }

var (
	startAppProcMu sync.RWMutex
	startAppProcFn = func(ctx context.Context, cfg proc.Config) (appProc, error) {
		p, err := proc.Start(ctx, cfg)
		if err != nil {
			return nil, err
		}
		return procAdapter{Proc: p}, nil
	}
)

func startAppProc(ctx context.Context, cfg proc.Config) (appProc, error) {
	startAppProcMu.RLock()
	fn := startAppProcFn
	startAppProcMu.RUnlock()
	return fn(ctx, cfg)
}

func checkPrematureExit(p appProc, phase string) error {
	if p == nil {
		return nil
	}
	select {
	case <-p.Done():
		ex := p.Wait()
		return fmt.Errorf("app exited prematurely %s (code=%d err=%v)", phase, ex.Code, ex.Err)
	default:
	}
	if p.LeaderExited() {
		return fmt.Errorf("app leader exited prematurely %s (process group cleanup in progress)", phase)
	}
	return nil
}

func waitAliveWindow(ctx context.Context, p appProc, d time.Duration, windowName string) error {
	if err := checkPrematureExit(p, "before "+windowName+" window"); err != nil {
		return err
	}
	if d <= 0 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("deadline exceeded before %s window: %w", windowName, err)
		}
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	pollInterval := 10 * time.Millisecond
	if d < pollInterval {
		pollInterval = d
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-p.Done():
			ex := p.Wait()
			return fmt.Errorf("app exited prematurely during %s window (code=%d err=%v)", windowName, ex.Code, ex.Err)
		case <-ctx.Done():
			return fmt.Errorf("deadline exceeded during %s window: %w", windowName, ctx.Err())
		case <-ticker.C:
			if err := checkPrematureExit(p, "during "+windowName+" window"); err != nil {
				return err
			}
		case <-timer.C:
			if err := checkPrematureExit(p, "during "+windowName+" window"); err != nil {
				return err
			}
			return nil
		}
	}
}

func observeAuditCheckpoints(
	ctx context.Context,
	p appProc,
	auditPath string,
	opts AuditVerifyOptions,
	observeTimeout time.Duration,
	pollInterval time.Duration,
	workDeadline time.Time,
) (*AuditReport, []byte, error) {
	obsDeadline := time.Now().Add(observeTimeout)
	if workDeadline.Before(obsDeadline) {
		obsDeadline = workDeadline
	}
	obsCtx, cancel := context.WithDeadline(ctx, obsDeadline)
	defer cancel()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	var lastErr error
	for {
		if err := checkPrematureExit(p, "during audit observation"); err != nil {
			return nil, nil, err
		}

		rep, raw, err := VerifyAuditFileContext(obsCtx, auditPath, opts)
		if err == nil {
			if perr := checkPrematureExit(p, "during audit observation"); perr != nil {
				return nil, nil, perr
			}
			return rep, raw, nil
		}
		if errors.Is(err, errAuditNonRegularFile) || errors.Is(err, errAuditTooLarge) {
			return nil, nil, err
		}
		lastErr = err

		select {
		case <-p.Done():
			ex := p.Wait()
			return nil, nil, fmt.Errorf("app exited prematurely during audit observation (code=%d err=%v): %w", ex.Code, ex.Err, lastErr)
		case <-obsCtx.Done():
			if perr := checkPrematureExit(p, "during audit observation"); perr != nil {
				return nil, nil, perr
			}
			if ctx.Err() == nil {
				rep, raw, finalErr := VerifyAuditFileContext(ctx, auditPath, opts)
				if finalErr == nil {
					if perr := checkPrematureExit(p, "during audit observation"); perr != nil {
						return nil, nil, perr
					}
					return rep, raw, nil
				}
				return nil, nil, fmt.Errorf("audit checkpoint observation failed (%w): %v", obsCtx.Err(), finalErr)
			}
			return nil, nil, fmt.Errorf("audit checkpoint observation failed (%w): %v", obsCtx.Err(), lastErr)
		case <-ticker.C:
		}
	}
}

func teardownProc(runCtx context.Context, p appProc, stdoutWG *sync.WaitGroup, res *Result) TeardownReport {
	pgid := p.PGID()
	td := TeardownReport{
		Custody:  "proc_direct",
		PGID:     pgid,
		ExitCode: -1,
		Residual: -1,
	}
	if pgid <= 0 {
		td.Custody = "none"
		td.Error = "invalid pgid; custody unknown"
		return td
	}

	termErr := p.Terminate()
	if termErr != nil && errors.Is(termErr, syscall.ESRCH) {
		termErr = nil
	}

	select {
	case <-p.Done():
		ex := p.Wait()
		td.Exited = true
		td.ExitCode = ex.Code
		td.CleanupIncomplete = ex.CleanupIncomplete
		res.AppStderrTail = ex.StderrTail

		waitStdoutDone(runCtx, stdoutWG)

		td.Residual = probeGroupResidual(pgid)
		td.TermConverged = td.Exited && !td.CleanupIncomplete && td.Residual == 0 && termErr == nil
		if termErr != nil {
			td.Error = termErr.Error()
		} else if td.CleanupIncomplete {
			td.Error = proc.ErrCleanupIncomplete.Error()
		} else if td.Residual != 0 {
			td.Error = fmt.Sprintf("process group %d still has residual processes", pgid)
		}
	case <-runCtx.Done():
		td.Exited = false
		td.TermConverged = false
		td.Residual = probeGroupResidual(pgid)
		res.AppStderrTail = p.StderrSnapshot()
		td.Error = fmt.Sprintf("teardown did not converge before absolute deadline: %v", runCtx.Err())
	}

	return td
}

func waitStdoutDone(ctx context.Context, wg *sync.WaitGroup) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func probeGroupResidual(pgid int) int {
	if pgid <= 0 {
		return 1
	}
	err := syscall.Kill(-pgid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return 0
	}
	return 1
}

func finalizeFailEarly(ctx context.Context, cfg Config, res *Result, err error) (*Result, error) {
	for _, req := range RequiredSteps() {
		res.Steps = append(res.Steps, skippedStep(req, err.Error()))
	}
	return finalizeResult(ctx, cfg, res, nil, err)
}

// checkEvidenceCtx verifies both context cancellation/expiry and wall-clock
// deadline adherence so that an elapsed deadline is caught immediately even
// before Go's runtime timer closes ctx.Done().
func checkEvidenceCtx(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func finalizeResult(ctx context.Context, cfg Config, res *Result, verifiedAuditBytes []byte, runErr error) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)

	var ioErr error
	if err := checkEvidenceCtx(ctx); err != nil {
		ioErr = fmt.Errorf("finalize evidence under expired context: %w", err)
	} else if strings.TrimSpace(cfg.OutputDir) != "" {
		ioErr = writeAuxiliaryEvidence(ctx, cfg.OutputDir, res, verifiedAuditBytes)
		if ioErr == nil {
			if cerr := checkEvidenceCtx(ctx); cerr != nil {
				ioErr = fmt.Errorf("finalize evidence exceeded deadline: %w", cerr)
			}
		}
	}

	overall, code := ComputeOverall(res, ioErr)
	res.Overall = overall
	res.ExitCode = code

	if ioErr != nil {
		if runErr != nil {
			res.Error = fmt.Sprintf("%v (run error: %v)", ioErr, runErr)
		} else {
			res.Error = ioErr.Error()
		}
	} else if res.Overall != OverallPass {
		if runErr != nil {
			res.Error = runErr.Error()
		} else {
			res.Error = summarizeFailureReason(res)
		}
	}

	if strings.TrimSpace(cfg.OutputDir) != "" {
		if cerr := checkEvidenceCtx(ctx); cerr != nil {
			return failExpiredResultJSON(cfg.OutputDir, res, fmt.Sprintf("finalize result.json under expired context: %v", cerr), cerr, false)
		}
		if werr := writeResultJSON(ctx, cfg.OutputDir, res); werr != nil {
			res.Overall = OverallFail
			res.ExitCode = 1
			if rmErr := invalidateResultJSON(cfg.OutputDir); rmErr != nil {
				joined := errors.Join(fmt.Errorf("write result.json: %w", werr), fmt.Errorf("invalidate result.json: %w", rmErr))
				res.Error = joined.Error()
				return res, joined
			}
			res.Error = fmt.Sprintf("write result.json: %v", werr)
			return res, fmt.Errorf("write result.json: %w", werr)
		}
		if cerr := checkEvidenceCtx(ctx); cerr != nil {
			return failExpiredResultJSON(cfg.OutputDir, res, fmt.Sprintf("finalize evidence exceeded deadline after result.json: %v", cerr), cerr, true)
		}
	}

	if cerr := checkEvidenceCtx(ctx); cerr != nil {
		return failExpiredResultJSON(cfg.OutputDir, res, fmt.Sprintf("finalize evidence exceeded deadline: %v", cerr), cerr, false)
	}

	if res.Overall != OverallPass {
		if res.Error == "" {
			res.Error = "packsmoke failed"
		}
		return res, errors.New(res.Error)
	}
	return res, nil
}

func failExpiredResultJSON(outputDir string, res *Result, msg string, cerr error, overwriteErr bool) (*Result, error) {
	res.Overall = OverallFail
	res.ExitCode = 1
	if rmErr := invalidateResultJSON(outputDir); rmErr != nil {
		joined := errors.Join(fmt.Errorf("%s: %w", msg, cerr), fmt.Errorf("invalidate result.json: %w", rmErr))
		res.Error = joined.Error()
		return res, joined
	}
	if overwriteErr || res.Error == "" {
		res.Error = msg
	}
	return res, fmt.Errorf("%s: %w", msg, cerr)
}

func invalidateResultJSON(outputDir string) error {
	if strings.TrimSpace(outputDir) == "" {
		return nil
	}
	return callRemoveRegularFile(filepath.Join(outputDir, "result.json"))
}

func removeRegularFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func summarizeFailureReason(res *Result) string {
	for _, st := range res.Steps {
		if st.Status != StatusPass || st.RC != 0 {
			if st.Message != "" {
				return fmt.Sprintf("step %s (%s rc=%d): %s", st.Name, st.Status, st.RC, st.Message)
			}
			return fmt.Sprintf("step %s failed (%s rc=%d)", st.Name, st.Status, st.RC)
		}
	}
	if res.Teardown.Error != "" {
		return res.Teardown.Error
	}
	return "smoke verification failed"
}

func writeAuxiliaryEvidence(ctx context.Context, outputDir string, res *Result, verifiedAuditBytes []byte) error {
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	if err := callMkdirAll(ctx, filepath.Join(outputDir, "steps"), 0o755); err != nil {
		return fmt.Errorf("create steps evidence dir: %w", err)
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	for _, st := range res.Steps {
		if err := checkEvidenceCtx(ctx); err != nil {
			return err
		}
		b, err := json.MarshalIndent(st, "", "  ")
		if err != nil {
			return fmt.Errorf("marshal step %s: %w", st.Name, err)
		}
		b = append(b, '\n')
		if err := callWriteFileSynced(ctx, filepath.Join(outputDir, "steps", st.Name+".json"), b); err != nil {
			return fmt.Errorf("write step %s evidence: %w", st.Name, err)
		}
		if err := checkEvidenceCtx(ctx); err != nil {
			return err
		}
	}
	if res.AppStderrTail != "" {
		if err := checkEvidenceCtx(ctx); err != nil {
			return err
		}
		if err := callWriteFileSynced(ctx, filepath.Join(outputDir, "app-stderr.log"), []byte(res.AppStderrTail)); err != nil {
			return fmt.Errorf("write app-stderr.log: %w", err)
		}
		if err := checkEvidenceCtx(ctx); err != nil {
			return err
		}
	}
	if len(verifiedAuditBytes) > 0 {
		if err := checkEvidenceCtx(ctx); err != nil {
			return err
		}
		if werr := callWriteFileSynced(ctx, filepath.Join(outputDir, "audit.jsonl"), verifiedAuditBytes); werr != nil {
			return fmt.Errorf("write audit.jsonl evidence: %w", werr)
		}
		if err := checkEvidenceCtx(ctx); err != nil {
			return err
		}
	} else if res.Audit != nil {
		return errors.New("missing verified audit bytes for evidence output")
	}
	return nil
}

func writeResultJSON(ctx context.Context, outputDir string, res *Result) error {
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	if err := callMkdirAll(ctx, outputDir, 0o755); err != nil {
		return err
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	return callWriteFileSynced(ctx, filepath.Join(outputDir, "result.json"), b)
}

const evidenceWriteChunkSize = 32 * 1024

var (
	mkdirAllMu sync.RWMutex
	mkdirAllFn = mkdirAll

	writeFileSyncedMu sync.RWMutex
	writeFileSyncedFn = writeFileSynced

	removeRegularFileMu sync.RWMutex
	removeRegularFileFn = removeRegularFile

	writeFileStepMu   sync.RWMutex
	writeFileStepHook func(ctx context.Context, stage, path, tmpPath string) error
)

func callMkdirAll(ctx context.Context, dir string, perm os.FileMode) error {
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	mkdirAllMu.RLock()
	fn := mkdirAllFn
	mkdirAllMu.RUnlock()
	if err := fn(ctx, dir, perm); err != nil {
		return err
	}
	return checkEvidenceCtx(ctx)
}

func mkdirAll(ctx context.Context, dir string, perm os.FileMode) error {
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, perm); err != nil {
		return err
	}
	return checkEvidenceCtx(ctx)
}

func callWriteFileSynced(ctx context.Context, path string, data []byte) error {
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	writeFileSyncedMu.RLock()
	fn := writeFileSyncedFn
	writeFileSyncedMu.RUnlock()
	return fn(ctx, path, data)
}

func callRemoveRegularFile(path string) error {
	removeRegularFileMu.RLock()
	fn := removeRegularFileFn
	removeRegularFileMu.RUnlock()
	return fn(path)
}

func runWriteStepHook(ctx context.Context, stage, path, tmpPath string) error {
	writeFileStepMu.RLock()
	hook := writeFileStepHook
	writeFileStepMu.RUnlock()
	if hook != nil {
		return hook(ctx, stage, path, tmpPath)
	}
	return nil
}

func checkEvidenceTargetRegular(path string) error {
	if linfo, err := os.Lstat(path); err == nil {
		if !linfo.Mode().IsRegular() {
			return fmt.Errorf("evidence path %q must be a regular file (mode=%s)", path, linfo.Mode())
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func createPrivateTempFile(dir, base string) (*os.File, string, error) {
	var rnd [8]byte
	for range 16 {
		if _, err := rand.Read(rnd[:]); err != nil {
			return nil, "", fmt.Errorf("generate temp filename entropy: %w", err)
		}
		candidate := filepath.Join(dir, fmt.Sprintf(".%s.tmp-%s", base, hex.EncodeToString(rnd[:])))
		f, err := os.OpenFile(candidate, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return nil, "", err
		}
		return f, candidate, nil
	}
	return nil, "", fmt.Errorf("failed to create unique private temp file in %q", dir)
}

// writeFileSynced writes data atomically via a private same-directory temp file
// and os.Rename, strictly synchronously on the caller's goroutine.
//
// OS boundary note: POSIX regular-file syscalls (MkdirAll, OpenFile, Write,
// Chmod, Sync, Close, Rename, Lstat, Remove) cannot be forcibly interrupted
// mid-syscall by Go's context within the same process. Offloading them to a
// detached background goroutine and returning on ctx.Done() would leak the
// goroutine/fd and allow a late Rename to publish PASS after FAIL is returned.
// Instead, we reserve FinalizeReserve up front, enforce checkEvidenceCtx (both
// ctx.Err() and time.Now().Before(deadline)) before/after every step and chunk,
// never Rename once cancelled/expired, and synchronously invalidate the target
// file (propagating any removal error) if cancellation occurs during Rename.
func writeFileSynced(ctx context.Context, path string, data []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	if err := checkEvidenceTargetRegular(path); err != nil {
		return err
	}
	if err := runWriteStepHook(ctx, "after_lstat", path, ""); err != nil {
		return err
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}

	f, tmpPath, err := createPrivateTempFile(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return err
	}
	cleanup := func() {
		if f != nil {
			_ = f.Close()
			f = nil
		}
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
			tmpPath = ""
		}
	}
	defer cleanup()

	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	if err := runWriteStepHook(ctx, "after_open", path, tmpPath); err != nil {
		return err
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}

	finfo, err := f.Stat()
	if err != nil {
		return err
	}
	if !finfo.Mode().IsRegular() {
		return fmt.Errorf("evidence temp path %q must be a regular file (mode=%s)", tmpPath, finfo.Mode())
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}

	for offset := 0; offset < len(data); {
		if err := checkEvidenceCtx(ctx); err != nil {
			return err
		}
		end := offset + evidenceWriteChunkSize
		if end > len(data) {
			end = len(data)
		}
		n, werr := f.Write(data[offset:end])
		if werr != nil {
			return werr
		}
		if n != end-offset {
			return io.ErrShortWrite
		}
		offset += n
		if err := runWriteStepHook(ctx, "after_chunk", path, tmpPath); err != nil {
			return err
		}
		if err := checkEvidenceCtx(ctx); err != nil {
			return err
		}
	}

	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	if err := runWriteStepHook(ctx, "before_sync", path, tmpPath); err != nil {
		return err
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		return err
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}

	if err := runWriteStepHook(ctx, "before_close", path, tmpPath); err != nil {
		return err
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		f = nil
		return err
	}
	f = nil
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}

	if err := checkEvidenceTargetRegular(path); err != nil {
		return err
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}
	if err := runWriteStepHook(ctx, "before_rename", path, tmpPath); err != nil {
		return err
	}
	if err := checkEvidenceCtx(ctx); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	tmpPath = ""

	hookErr := runWriteStepHook(ctx, "after_rename", path, "")
	ctxErr := checkEvidenceCtx(ctx)
	if hookErr != nil || ctxErr != nil {
		var errs []error
		if hookErr != nil {
			errs = append(errs, hookErr)
		}
		if ctxErr != nil {
			errs = append(errs, ctxErr)
		}
		if rmErr := callRemoveRegularFile(path); rmErr != nil {
			errs = append(errs, fmt.Errorf("invalidate %s after post-rename cancellation: %w", path, rmErr))
		}
		return errors.Join(errs...)
	}
	return nil
}
