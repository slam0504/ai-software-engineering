package packsmoke

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/proc"
)

func baseRunConfig(fix fakeFixture, outDir string) Config {
	return Config{
		Artifact: ArtifactInput{
			Path:                 fix.ZipPath,
			RunID:                "run-1",
			ExpectedRunID:        "run-1",
			HeadSHA:              "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
			ExpectedHeadSHA:      "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef",
			ArtifactID:           "art-1",
			ExpectedArtifactID:   "art-1",
			ArtifactName:         "wails-app-tar",
			ExpectedArtifactName: "wails-app-tar",
			APIDigest:            fix.ZipDigest,
		},
		OutputDir:       outDir,
		RepoRoot:        fix.RepoRoot,
		FakeMode:        true,
		NodePath:        fix.FakeNodeBin,
		TotalTimeout:    20 * time.Second,
		TeardownReserve: 2 * time.Second,
		TermGrace:       250 * time.Millisecond,
		CLIProbeTimeout: 5 * time.Second,
		IdentityWindow:  80 * time.Millisecond,
		ObserveTimeout:  10 * time.Second,
		PostAuditWindow: 80 * time.Millisecond,
		PollInterval:    20 * time.Millisecond,
	}
}

// @bdd-scenario: B3B-L1-03
func TestRunnerNativeGateAndEnvSanitization(t *testing.T) {
	dir := canonicalTempDir(t)
	envSnap := filepath.Join(dir, "env-snap.json")
	fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{
		Scenario:        "normal",
		EnvSnapshotPath: envSnap,
	})

	// 1. Native gate must fail closed unless BOTH AllowNative and B3B_ALLOW_NATIVE=1,
	// BEFORE executing any bundled CLI probes or launching the App.
	t.Run("native_gate_blocks_without_double_optin", func(t *testing.T) {
		cliMarker := filepath.Join(dir, "cli-probed.marker")
		gatedFix := createFakeArtifactFixture(t, filepath.Join(dir, "gate-fix"), fakeFixtureOpts{
			Scenario:        "normal",
			EnvSnapshotPath: envSnap,
			ClaudeScript:    fmt.Sprintf("#!/bin/sh\ntouch %q\necho '2.1.223 (Claude Code)'\n", cliMarker),
		})
		for _, tc := range []struct {
			name        string
			allowNative bool
			envVal      string
		}{
			{"neither_set", false, ""},
			{"only_flag", true, ""},
			{"only_env", false, "1"},
			{"wrong_env_value", true, "true"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := baseRunConfig(gatedFix, filepath.Join(dir, "out-"+tc.name))
				cfg.FakeMode = false
				cfg.AllowNative = tc.allowNative
				cfg.EnvLookup = func(k string) string {
					if k == "B3B_ALLOW_NATIVE" {
						return tc.envVal
					}
					return os.Getenv(k)
				}
				res, err := Run(context.Background(), cfg)
				if err == nil || res.Overall != OverallFail {
					t.Fatalf("expected native gate failure for %s, got err=%v overall=%s", tc.name, err, res.Overall)
				}
				if _, statErr := os.Stat(envSnap); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("app should never have spawned when native gate blocked")
				}
				if _, statErr := os.Stat(cliMarker); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("CLI probe should never have executed when native gate blocked")
				}
			})
		}
	})

	// 2. Reject symlink or non-empty workspace.
	t.Run("rejects_symlink_and_nonempty_workspace", func(t *testing.T) {
		realDir := filepath.Join(dir, "real-ws")
		_ = os.MkdirAll(realDir, 0o755)
		linkWS := filepath.Join(dir, "link-ws")
		if err := os.Symlink(realDir, linkWS); err != nil {
			t.Fatal(err)
		}
		cfgLink := baseRunConfig(fix, filepath.Join(dir, "out-link"))
		cfgLink.WorkspaceDir = linkWS
		if res, err := Run(context.Background(), cfgLink); err == nil || res.Overall != OverallFail {
			t.Fatalf("expected symlink workspace to fail, got err=%v", err)
		}

		nonEmptyWS := filepath.Join(dir, "nonempty-ws")
		_ = os.MkdirAll(nonEmptyWS, 0o755)
		_ = os.WriteFile(filepath.Join(nonEmptyWS, "stale.txt"), []byte("x"), 0o644)
		cfgNonEmpty := baseRunConfig(fix, filepath.Join(dir, "out-nonempty"))
		cfgNonEmpty.WorkspaceDir = nonEmptyWS
		if res, err := Run(context.Background(), cfgNonEmpty); err == nil || res.Overall != OverallFail {
			t.Fatalf("expected non-empty workspace to fail, got err=%v", err)
		}
	})

	// 3. Sanitize WORKBENCH_TOOLS_DIR and dev overrides while setting WORKBENCH_WORKSPACE.
	t.Run("sanitizes_env_overrides", func(t *testing.T) {
		t.Setenv("WORKBENCH_TOOLS_DIR", "/tmp/evil-dev-tools")
		t.Setenv("WORKBENCH_MCP_COMMAND_OVERRIDE", "/tmp/evil-mcp")
		t.Setenv("WORKBENCH_E2E_START_HIDDEN", "1")
		t.Setenv("WORKBENCH_APPROVAL_TIMEOUT", "999s")
		t.Setenv("B3B_ALLOW_NATIVE", "1")

		cfg := baseRunConfig(fix, filepath.Join(dir, "out-env"))
		res, err := Run(context.Background(), cfg)
		if err != nil || res.Overall != OverallPass {
			t.Fatalf("Run failed: err=%v res=%+v", err, res)
		}

		raw, err := os.ReadFile(envSnap)
		if err != nil {
			t.Fatalf("read env snapshot: %v", err)
		}
		var got map[string]string
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got["WORKBENCH_WORKSPACE"] != res.Workspace {
			t.Fatalf("child WORKBENCH_WORKSPACE=%q != %q", got["WORKBENCH_WORKSPACE"], res.Workspace)
		}
		for _, k := range []string{
			"WORKBENCH_TOOLS_DIR",
			"WORKBENCH_MCP_COMMAND_OVERRIDE",
			"WORKBENCH_E2E_START_HIDDEN",
			"WORKBENCH_APPROVAL_TIMEOUT",
			"B3B_ALLOW_NATIVE",
		} {
			if got[k] != "" {
				t.Fatalf("expected child %s to be cleared, got %q", k, got[k])
			}
		}
	})

	// 4. ExtraChildEnv cannot override protected/cleared env vars.
	t.Run("rejects_extra_child_env_protected_overrides", func(t *testing.T) {
		for _, badEnv := range [][]string{
			{"WORKBENCH_E2E_START_HIDDEN=1"},
			{"WORKBENCH_TOOLS_DIR=/tmp/override"},
			{"WORKBENCH_WORKSPACE=/tmp/override"},
		} {
			cfg := baseRunConfig(fix, filepath.Join(dir, "out-bad-env-"+badEnv[0][:12]))
			cfg.ExtraChildEnv = badEnv
			res, err := Run(context.Background(), cfg)
			if err == nil || res.Overall != OverallFail {
				t.Fatalf("expected ExtraChildEnv %v to be rejected, got err=%v overall=%s", badEnv, err, res.Overall)
			}
		}
	})
}

// @bdd-scenario: B3B-L1-07
func TestRunnerDirectCustodyDeadlineAndTeardown(t *testing.T) {
	t.Run("happy_path_full_pipeline", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{Scenario: "normal"})
		outDir := filepath.Join(dir, "out")
		res, err := Run(context.Background(), baseRunConfig(fix, outDir))
		if err != nil || res.Overall != OverallPass || res.ExitCode != 0 {
			t.Fatalf("expected PASS, got err=%v overall=%s rc=%d", err, res.Overall, res.ExitCode)
		}
		if res.Teardown.Custody != "proc_direct" || !res.Teardown.Exited || res.Teardown.CleanupIncomplete || !res.Teardown.TermConverged || res.Teardown.Residual != 0 {
			t.Fatalf("unexpected teardown report: %+v", res.Teardown)
		}
		if res.Audit == nil || res.Audit.StartupCount != 1 || res.Audit.FrontendReadyCount != 1 {
			t.Fatalf("unexpected audit report: %+v", res.Audit)
		}
	})

	t.Run("escalates_sigkill_and_reaps_orphan_grandchild", func(t *testing.T) {
		for _, scenario := range []string{"ignore_sigterm", "spawn_orphan_grandchild"} {
			t.Run(scenario, func(t *testing.T) {
				dir := canonicalTempDir(t)
				fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{Scenario: scenario})
				cfg := baseRunConfig(fix, filepath.Join(dir, "out"))
				res, err := Run(context.Background(), cfg)
				if err != nil || res.Overall != OverallPass {
					t.Fatalf("%s failed: err=%v overall=%s teardown=%+v", scenario, err, res.Overall, res.Teardown)
				}
				if !res.Teardown.TermConverged || res.Teardown.Residual != 0 || res.Teardown.CleanupIncomplete {
					t.Fatalf("teardown did not converge cleanly: %+v", res.Teardown)
				}
			})
		}
	})

	t.Run("premature_crashes_fail_closed_with_teardown", func(t *testing.T) {
		for _, scenario := range []string{"crash_immediate", "crash_after_startup", "crash_in_post_audit"} {
			t.Run(scenario, func(t *testing.T) {
				dir := canonicalTempDir(t)
				fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{Scenario: scenario})
				cfg := baseRunConfig(fix, filepath.Join(dir, "out"))
				cfg.IdentityWindow = 100 * time.Millisecond
				cfg.PostAuditWindow = 300 * time.Millisecond
				res, err := Run(context.Background(), cfg)
				if err == nil || res.Overall != OverallFail {
					t.Fatalf("expected crash scenario %s to fail, got err=%v overall=%s", scenario, err, res.Overall)
				}
				if res.Teardown.Custody != "proc_direct" || !res.Teardown.Exited || res.Teardown.Residual != 0 {
					t.Fatalf("expected bounded teardown on failure for %s, got %+v", scenario, res.Teardown)
				}
			})
		}
	})

	t.Run("single_monotonic_deadline_not_extended", func(t *testing.T) {
		for _, scenario := range []string{"no_audit", "no_audit_ignore_sigterm"} {
			t.Run(scenario, func(t *testing.T) {
				dir := canonicalTempDir(t)
				fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{Scenario: scenario})
				cfg := baseRunConfig(fix, filepath.Join(dir, "out"))
				cfg.TotalTimeout = 6 * time.Second
				cfg.TeardownReserve = 1500 * time.Millisecond
				cfg.TermGrace = 250 * time.Millisecond
				cfg.ObserveTimeout = 30 * time.Second // must be clamped by workDeadline, never extending TotalTimeout

				start := time.Now()
				res, err := Run(context.Background(), cfg)
				elapsed := time.Since(start)
				if err == nil || res.Overall != OverallFail {
					t.Fatalf("expected timeout failure, got err=%v overall=%s", err, res.Overall)
				}
				if elapsed > cfg.TotalTimeout {
					t.Fatalf("runner exceeded single monotonic deadline budget: elapsed=%s total=%s", elapsed, cfg.TotalTimeout)
				}
				if res.Teardown.Custody != "proc_direct" || !res.Teardown.TermConverged || res.Teardown.Residual != 0 {
					t.Fatalf("teardown should still converge inside reserve: error=%q teardown=%+v", res.Error, res.Teardown)
				}
			})
		}
	})

	t.Run("rejects_insufficient_timeout_configuration", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{DummyAppBinary: true})

		cfgSmallTotal := baseRunConfig(fix, filepath.Join(dir, "out-small-total"))
		cfgSmallTotal.TotalTimeout = 900 * time.Millisecond
		if res, err := Run(context.Background(), cfgSmallTotal); err == nil || res.Overall != OverallFail {
			t.Fatalf("expected TotalTimeout <= 1s to fail, got err=%v", err)
		}

		cfgBelowCleanupPlusFinalize := baseRunConfig(fix, filepath.Join(dir, "out-below-cleanup-plus-finalize"))
		cfgBelowCleanupPlusFinalize.TotalTimeout = 1400 * time.Millisecond
		if res, err := Run(context.Background(), cfgBelowCleanupPlusFinalize); err == nil || res.Overall != OverallFail {
			t.Fatalf("expected TotalTimeout <= cleanup+defaultFinalizeReserve to fail, got err=%v", err)
		}

		cfgSmallReserve := baseRunConfig(fix, filepath.Join(dir, "out-small-reserve"))
		cfgSmallReserve.TotalTimeout = 5 * time.Second
		cfgSmallReserve.TeardownReserve = 1100 * time.Millisecond
		cfgSmallReserve.TermGrace = 250 * time.Millisecond
		if res, err := Run(context.Background(), cfgSmallReserve); err == nil || res.Overall != OverallFail {
			t.Fatalf("expected TeardownReserve < TermGrace+1s to fail, got err=%v", err)
		}

		cfgReservePlusFinalizeExceedsTotal := baseRunConfig(fix, filepath.Join(dir, "out-reserve-plus-finalize-exceeds"))
		cfgReservePlusFinalizeExceedsTotal.TotalTimeout = 2 * time.Second
		cfgReservePlusFinalizeExceedsTotal.TeardownReserve = 1600 * time.Millisecond
		cfgReservePlusFinalizeExceedsTotal.TermGrace = 250 * time.Millisecond
		if res, err := Run(context.Background(), cfgReservePlusFinalizeExceedsTotal); err == nil || res.Overall != OverallFail {
			t.Fatalf("expected TeardownReserve + default FinalizeReserve > TotalTimeout to fail, got err=%v", err)
		}

		cfgReservePlusFinalizeEqualsTotal := baseRunConfig(fix, filepath.Join(dir, "out-reserve-plus-finalize-equals"))
		cfgReservePlusFinalizeEqualsTotal.TotalTimeout = 2 * time.Second
		cfgReservePlusFinalizeEqualsTotal.TeardownReserve = 1500 * time.Millisecond
		cfgReservePlusFinalizeEqualsTotal.FinalizeReserve = 500 * time.Millisecond
		cfgReservePlusFinalizeEqualsTotal.TermGrace = 250 * time.Millisecond
		if res, err := Run(context.Background(), cfgReservePlusFinalizeEqualsTotal); err == nil || res.Overall != OverallFail {
			t.Fatalf("expected TeardownReserve + FinalizeReserve == TotalTimeout to fail, got err=%v", err)
		}

		cfgNegFinalize := baseRunConfig(fix, filepath.Join(dir, "out-neg-finalize"))
		cfgNegFinalize.FinalizeReserve = -100 * time.Millisecond
		if res, err := Run(context.Background(), cfgNegFinalize); err == nil || res.Overall != OverallFail {
			t.Fatalf("expected negative FinalizeReserve to fail, got err=%v", err)
		}
	})

	t.Run("corrupt_chain_and_fifo_audit_fail_closed_without_blocking", func(t *testing.T) {
		for _, scenario := range []string{"corrupt_chain", "fifo_audit"} {
			t.Run(scenario, func(t *testing.T) {
				dir := canonicalTempDir(t)
				fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{Scenario: scenario})
				cfg := baseRunConfig(fix, filepath.Join(dir, "out-"+scenario))
				cfg.ObserveTimeout = 10 * time.Second
				start := time.Now()
				res, err := Run(context.Background(), cfg)
				elapsed := time.Since(start)
				if err == nil || res.Overall != OverallFail {
					t.Fatalf("expected %s to fail closed, got err=%v overall=%s", scenario, err, res.Overall)
				}
				if scenario == "fifo_audit" {
					var sawNonRegularErr bool
					for _, st := range res.Steps {
						if st.Name == StepAuditCheckpoint && st.Status == StatusFail && strings.Contains(st.Message, "not a regular file") {
							sawNonRegularErr = true
						}
					}
					if !sawNonRegularErr {
						t.Fatalf("expected fifo_audit StepAuditCheckpoint to fail citing non-regular file, steps=%+v err=%v", res.Steps, err)
					}
					if elapsed >= 8*time.Second {
						t.Fatalf("fifo_audit blocked instead of failing fast well before AuditTimeout (elapsed=%s audit_timeout=%s)", elapsed, cfg.ObserveTimeout)
					}
				}
				if res.Teardown.Custody != "proc_direct" || !res.Teardown.TermConverged || res.Teardown.Residual != 0 {
					t.Fatalf("expected clean teardown for %s, got %+v", scenario, res.Teardown)
				}
			})
		}
	})

	t.Run("leader_exited_while_group_cleanup_pending_fails_closed", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{Scenario: "crash_after_frontend_ready_with_orphan"})
		cfg := baseRunConfig(fix, filepath.Join(dir, "out-leader-exited"))
		cfg.IdentityWindow = 15 * time.Millisecond
		cfg.PostAuditWindow = 250 * time.Millisecond
		cfg.PollInterval = 10 * time.Millisecond

		released := make(chan struct{})
		var releaseOnce sync.Once
		release := func() {
			releaseOnce.Do(func() {
				close(released)
			})
		}
		t.Cleanup(release)

		startAppProcMu.Lock()
		origStart := startAppProcFn
		startAppProcFn = func(ctx context.Context, pcfg proc.Config) (appProc, error) {
			realProc, err := origStart(ctx, pcfg)
			if err != nil {
				return nil, err
			}
			return &delayedDoneProc{
				inner:    realProc,
				released: released,
				onTerm:   release,
			}, nil
		}
		startAppProcMu.Unlock()
		t.Cleanup(func() {
			startAppProcMu.Lock()
			startAppProcFn = origStart
			startAppProcMu.Unlock()
		})

		res, err := Run(context.Background(), cfg)
		if err == nil || res.Overall != OverallFail {
			t.Fatalf("expected FAIL when leader exited while cleanup pending, got err=%v overall=%s", err, res.Overall)
		}
		var sawAuditFail bool
		for _, st := range res.Steps {
			if st.Name == StepAuditCheckpoint && st.Status == StatusFail && strings.Contains(st.Message, "leader exited prematurely") {
				sawAuditFail = true
			}
		}
		if !sawAuditFail {
			t.Fatalf("expected StepAuditCheckpoint to fail citing premature leader exit, steps=%+v err=%v", res.Steps, err)
		}
		if res.Teardown.Custody != "proc_direct" || !res.Teardown.Exited || res.Teardown.CleanupIncomplete || res.Teardown.Residual != 0 {
			t.Fatalf("expected clean teardown convergence after premature leader exit, got %+v", res.Teardown)
		}
	})

	t.Run("node_probe_cleanup_incomplete_fails_overall_even_when_clis_and_app_pass", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{Scenario: "normal"})
		cfg := baseRunConfig(fix, filepath.Join(dir, "out-node-cleanup-incomplete"))

		runNodeProbeMu.Lock()
		origNodeFn := runNodeProbeFn
		runNodeProbeFn = func(ctx context.Context, pcfg proc.Config, maxStdoutBytes int) ([]byte, proc.Exit, error) {
			out, ex, err := origNodeFn(ctx, pcfg, maxStdoutBytes)
			ex.CleanupIncomplete = true
			return out, ex, err
		}
		runNodeProbeMu.Unlock()
		t.Cleanup(func() {
			runNodeProbeMu.Lock()
			runNodeProbeFn = origNodeFn
			runNodeProbeMu.Unlock()
		})

		res, err := Run(context.Background(), cfg)
		if err == nil || res.Overall != OverallFail || res.ExitCode != 1 {
			t.Fatalf("expected overall FAIL when node probe reports CleanupIncomplete, got err=%v overall=%s rc=%d", err, res.Overall, res.ExitCode)
		}
		var bundleStep *StepResult
		for i := range res.Steps {
			if res.Steps[i].Name == StepBundleCLI {
				bundleStep = &res.Steps[i]
				break
			}
		}
		if bundleStep == nil || bundleStep.Status != StatusFail {
			t.Fatalf("expected StepBundleCLI to FAIL, got %+v", bundleStep)
		}
	})
}

// @bdd-scenario: B3B-L1-08
func TestComputeOverallCrossCheckAndResultIOFailClosed(t *testing.T) {
	allPassSteps := make([]StepResult, 0, len(RequiredSteps()))
	for _, name := range RequiredSteps() {
		allPassSteps = append(allPassSteps, StepResult{Name: name, Status: StatusPass, RC: 0})
	}
	validRes := &Result{
		Steps: allPassSteps,
		Teardown: TeardownReport{
			Custody:           "proc_direct",
			Exited:            true,
			CleanupIncomplete: false,
			TermConverged:     true,
			Residual:          0,
		},
	}

	if ov, rc := ComputeOverall(validRes, nil); ov != OverallPass || rc != 0 {
		t.Fatalf("expected PASS/0, got %s/%d", ov, rc)
	}
	if ov, rc := ComputeOverall(validRes, errors.New("disk full")); ov != OverallFail || rc != 1 {
		t.Fatalf("expected FAIL/1 on ioErr, got %s/%d", ov, rc)
	}

	// Missing required step -> FAIL.
	missingRes := *validRes
	missingRes.Steps = append([]StepResult(nil), allPassSteps[:len(allPassSteps)-1]...)
	if ov, rc := ComputeOverall(&missingRes, nil); ov != OverallFail || rc != 1 {
		t.Fatalf("expected FAIL/1 on missing step, got %s/%d", ov, rc)
	}

	// Non-zero RC even with PASS status -> FAIL.
	badRC := *validRes
	badRC.Steps = append([]StepResult(nil), allPassSteps...)
	badRC.Steps[0].RC = 2
	if ov, rc := ComputeOverall(&badRC, nil); ov != OverallFail || rc != 1 {
		t.Fatalf("expected FAIL/1 on non-zero rc, got %s/%d", ov, rc)
	}

	// CleanupIncomplete or residual > 0 -> FAIL even if all steps claim PASS.
	badTD := *validRes
	badTD.Teardown.CleanupIncomplete = true
	if ov, rc := ComputeOverall(&badTD, nil); ov != OverallFail || rc != 1 {
		t.Fatalf("expected FAIL/1 on CleanupIncomplete, got %s/%d", ov, rc)
	}

	// Result IO failure during Run -> fail closed.
	dir := canonicalTempDir(t)
	fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{Scenario: "normal"})
	outDir := filepath.Join(dir, "out-io-fail")
	if err := os.MkdirAll(filepath.Join(outDir, "result.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	res, err := Run(context.Background(), baseRunConfig(fix, outDir))
	if err == nil || res.Overall != OverallFail || res.ExitCode != 1 {
		t.Fatalf("expected result IO failure to fail closed, got err=%v overall=%s rc=%d", err, res.Overall, res.ExitCode)
	}

	// Verify evidence files exist on normal run.
	goodOut := filepath.Join(dir, "out-good")
	resGood, err := Run(context.Background(), baseRunConfig(fix, goodOut))
	if err != nil || resGood.Overall != OverallPass {
		t.Fatalf("expected good run PASS, got err=%v res=%+v", err, resGood)
	}
	if _, err := os.Stat(filepath.Join(goodOut, "result.json")); err != nil {
		t.Fatalf("result.json missing: %v", err)
	}
	for _, name := range RequiredSteps() {
		if _, err := os.Stat(filepath.Join(goodOut, "steps", name+".json")); err != nil {
			t.Fatalf("step evidence %s missing: %v", name, err)
		}
	}

	// App deleting audit.jsonl during TERM must still preserve verified audit evidence.
	t.Run("preserves_verified_audit_bytes_when_deleted_on_term", func(t *testing.T) {
		fixDel := createFakeArtifactFixture(t, filepath.Join(dir, "del-fix"), fakeFixtureOpts{Scenario: "delete_audit_on_term"})
		outDel := filepath.Join(dir, "out-del-audit")
		resDel, err := Run(context.Background(), baseRunConfig(fixDel, outDel))
		if err != nil || resDel.Overall != OverallPass {
			t.Fatalf("expected PASS when verified audit deleted on TERM, got err=%v res=%+v", err, resDel)
		}
		evAudit := filepath.Join(outDel, "audit.jsonl")
		if _, err := VerifyAuditFile(evAudit, AuditVerifyOptions{
			ExpectedWorkspace:    resDel.Workspace,
			ExpectedToolsDir:     resDel.CLI.ToolsDir,
			RequireFrontendReady: true,
		}); err != nil {
			t.Fatalf("preserved audit.jsonl failed verification: %v", err)
		}
	})

	// Failure to write audit.jsonl evidence must fail closed.
	t.Run("audit_evidence_write_failure_fails_closed", func(t *testing.T) {
		outBadAudit := filepath.Join(dir, "out-bad-audit-ev")
		if err := os.MkdirAll(filepath.Join(outBadAudit, "audit.jsonl"), 0o755); err != nil {
			t.Fatal(err)
		}
		resBad, err := Run(context.Background(), baseRunConfig(fix, outBadAudit))
		if err == nil || resBad.Overall != OverallFail || resBad.ExitCode != 1 {
			t.Fatalf("expected audit evidence write error to fail closed, got err=%v overall=%s rc=%d", err, resBad.Overall, resBad.ExitCode)
		}
	})

	// Expired context in finalizeResult must fail closed.
	t.Run("finalize_result_expired_context_fails_closed", func(t *testing.T) {
		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		outExpired := filepath.Join(dir, "out-expired-fin")
		resCopy := *validRes
		fin, err := finalizeResult(cctx, Config{OutputDir: outExpired}, &resCopy, []byte("{}\n"), nil)
		if err == nil || fin.Overall != OverallFail || fin.ExitCode != 1 {
			t.Fatalf("expected expired finalizeResult to fail closed, got err=%v overall=%s rc=%d", err, fin.Overall, fin.ExitCode)
		}
		assertNoPassResultOnDisk(t, outExpired)
	})

	t.Run("finalize_result_mkdir_cancel_stops_immediately_and_writes_no_evidence", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			cancelAt    string
			cancelAfter bool
		}{
			{name: "cancelled_before_steps_mkdir", cancelAt: "steps", cancelAfter: false},
			{name: "cancelled_during_steps_mkdir", cancelAt: "steps", cancelAfter: true},
			{name: "cancelled_during_result_dir_mkdir", cancelAt: "result_dir", cancelAfter: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				outCancelDir := filepath.Join(dir, "out-mkdir-cancel-"+tc.name)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				var hookEntered atomic.Bool
				var stepWriteAttempted atomic.Bool
				var resultWriteAttempted atomic.Bool

				mkdirAllMu.Lock()
				origMkdir := mkdirAllFn
				mkdirAllFn = func(mctx context.Context, d string, perm os.FileMode) error {
					match := (tc.cancelAt == "steps" && filepath.Base(d) == "steps") ||
						(tc.cancelAt == "result_dir" && d == outCancelDir)
					if !match {
						return origMkdir(mctx, d, perm)
					}
					hookEntered.Store(true)
					if !tc.cancelAfter {
						cancel()
					}
					err := origMkdir(mctx, d, perm)
					if tc.cancelAfter {
						cancel()
					}
					return err
				}
				mkdirAllMu.Unlock()
				t.Cleanup(func() {
					mkdirAllMu.Lock()
					mkdirAllFn = origMkdir
					mkdirAllMu.Unlock()
				})

				writeFileSyncedMu.Lock()
				origWrite := writeFileSyncedFn
				writeFileSyncedFn = func(wctx context.Context, path string, data []byte) error {
					if filepath.Base(path) == "result.json" {
						resultWriteAttempted.Store(true)
					} else {
						stepWriteAttempted.Store(true)
					}
					return origWrite(wctx, path, data)
				}
				writeFileSyncedMu.Unlock()
				t.Cleanup(func() {
					writeFileSyncedMu.Lock()
					writeFileSyncedFn = origWrite
					writeFileSyncedMu.Unlock()
				})

				resCopy := *validRes
				fin, err := finalizeResult(ctx, Config{OutputDir: outCancelDir}, &resCopy, []byte("{}\n"), nil)
				if err == nil || fin.Overall != OverallFail || fin.ExitCode != 1 {
					t.Fatalf("expected mkdir cancellation to FAIL, got err=%v overall=%s rc=%d", err, fin.Overall, fin.ExitCode)
				}
				if !hookEntered.Load() {
					t.Fatal("expected mkdirAllFn hook to be entered")
				}
				if tc.cancelAt == "steps" && stepWriteAttempted.Load() {
					t.Fatal("finalizeResult must not write any evidence files after steps mkdir cancellation")
				}
				if resultWriteAttempted.Load() {
					t.Fatal("finalizeResult must not attempt result.json write after mkdir cancellation")
				}
				if _, statErr := os.Stat(filepath.Join(outCancelDir, "result.json")); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("expected result.json not to exist after mkdir cancellation, got %v", statErr)
				}
				assertNoPassResultOnDisk(t, outCancelDir)
			})
		}
	})

	t.Run("finalize_result_aux_write_cancel_aborts_before_result_json", func(t *testing.T) {
		outAuxCancel := filepath.Join(dir, "out-aux-cancel")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var resultJSONAttempted atomic.Bool
		var hookEntered atomic.Bool

		writeFileSyncedMu.Lock()
		origWrite := writeFileSyncedFn
		writeFileSyncedFn = func(wctx context.Context, path string, data []byte) error {
			if filepath.Base(path) == "result.json" {
				resultJSONAttempted.Store(true)
			}
			return origWrite(wctx, path, data)
		}
		writeFileSyncedMu.Unlock()
		t.Cleanup(func() {
			writeFileSyncedMu.Lock()
			writeFileSyncedFn = origWrite
			writeFileSyncedMu.Unlock()
		})

		writeFileStepMu.Lock()
		origHook := writeFileStepHook
		writeFileStepHook = func(_ context.Context, stage, path, _ string) error {
			if filepath.Base(path) != "result.json" && stage == "after_open" {
				hookEntered.Store(true)
				cancel()
			}
			return nil
		}
		writeFileStepMu.Unlock()
		t.Cleanup(func() {
			writeFileStepMu.Lock()
			writeFileStepHook = origHook
			writeFileStepMu.Unlock()
		})

		resCopy := *validRes
		fin, err := finalizeResult(ctx, Config{OutputDir: outAuxCancel}, &resCopy, []byte("{}\n"), nil)
		if err == nil || fin.Overall != OverallFail || fin.ExitCode != 1 {
			t.Fatalf("expected aux write cancel to FAIL, got err=%v overall=%s rc=%d", err, fin.Overall, fin.ExitCode)
		}
		if !hookEntered.Load() {
			t.Fatal("expected aux writeFileStepHook to be entered")
		}
		if resultJSONAttempted.Load() {
			t.Fatal("finalizeResult must not start result.json write after aux write cancellation")
		}
		assertNoLeftoverTempFiles(t, filepath.Join(outAuxCancel, "steps"))
		assertNoPassResultOnDisk(t, outAuxCancel)
	})

	t.Run("finalize_result_result_json_cancel_before_rename_never_publishes", func(t *testing.T) {
		t.Run("cancelled_during_chunked_write", func(t *testing.T) {
			outChunk := filepath.Join(dir, "out-cancel-chunk")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var chunkCount atomic.Int32
			var reachedBeforeSync atomic.Bool
			var reachedBeforeRename atomic.Bool
			var reachedAfterRename atomic.Bool

			writeFileStepMu.Lock()
			origHook := writeFileStepHook
			writeFileStepHook = func(_ context.Context, stage, path, _ string) error {
				if filepath.Base(path) != "result.json" {
					return nil
				}
				switch stage {
				case "after_chunk":
					if chunkCount.Add(1) == 1 {
						cancel()
					}
				case "before_sync":
					reachedBeforeSync.Store(true)
				case "before_rename":
					reachedBeforeRename.Store(true)
				case "after_rename":
					reachedAfterRename.Store(true)
				}
				return nil
			}
			writeFileStepMu.Unlock()
			t.Cleanup(func() {
				writeFileStepMu.Lock()
				writeFileStepHook = origHook
				writeFileStepMu.Unlock()
			})

			resLarge := *validRes
			resLarge.AppStderrTail = strings.Repeat("x", evidenceWriteChunkSize+4096)
			fin, err := finalizeResult(ctx, Config{OutputDir: outChunk}, &resLarge, []byte("{}\n"), nil)
			if err == nil || fin.Overall != OverallFail || fin.ExitCode != 1 {
				t.Fatalf("expected chunked result.json cancel to FAIL, got err=%v overall=%s rc=%d", err, fin.Overall, fin.ExitCode)
			}
			if gotChunks := chunkCount.Load(); gotChunks != 1 {
				t.Fatalf("expected chunked writer to stop after chunk 1 on cancel, wrote %d chunks", gotChunks)
			}
			if reachedBeforeSync.Load() || reachedBeforeRename.Load() || reachedAfterRename.Load() {
				t.Fatal("chunked writer must not proceed to sync or rename after ctx cancellation")
			}
			if _, statErr := os.Stat(filepath.Join(outChunk, "result.json")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("expected result.json not to exist after chunked write cancel, got %v", statErr)
			}
			assertNoPassResultOnDisk(t, outChunk)
		})

		t.Run("cancelled_before_rename_with_pass_bytes_written", func(t *testing.T) {
			outPreRename := filepath.Join(dir, "out-cancel-before-rename")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			var reachedBeforeRename atomic.Bool
			var reachedAfterRename atomic.Bool

			writeFileStepMu.Lock()
			origHook := writeFileStepHook
			writeFileStepHook = func(_ context.Context, stage, path, _ string) error {
				if filepath.Base(path) != "result.json" {
					return nil
				}
				switch stage {
				case "before_rename":
					reachedBeforeRename.Store(true)
					cancel()
				case "after_rename":
					reachedAfterRename.Store(true)
				}
				return nil
			}
			writeFileStepMu.Unlock()
			t.Cleanup(func() {
				writeFileStepMu.Lock()
				writeFileStepHook = origHook
				writeFileStepMu.Unlock()
			})

			resCopy := *validRes
			fin, err := finalizeResult(ctx, Config{OutputDir: outPreRename}, &resCopy, []byte("{}\n"), nil)
			if err == nil || fin.Overall != OverallFail || fin.ExitCode != 1 {
				t.Fatalf("expected pre-rename cancel to FAIL, got err=%v overall=%s rc=%d", err, fin.Overall, fin.ExitCode)
			}
			if !reachedBeforeRename.Load() {
				t.Fatal("expected writeFileSynced to reach before_rename stage for result.json")
			}
			if reachedAfterRename.Load() {
				t.Fatal("writeFileSynced must not rename temp file to result.json after ctx cancellation")
			}
			if _, statErr := os.Stat(filepath.Join(outPreRename, "result.json")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("expected result.json not to exist after pre-rename cancel, got %v", statErr)
			}
			assertNoPassResultOnDisk(t, outPreRename)
		})

		t.Run("deadline_elapsed_before_rename_caught_synchronously", func(t *testing.T) {
			outDeadlinePre := filepath.Join(dir, "out-deadline-before-rename")
			mctx := &mutableDeadlineCtx{
				Context:  context.Background(),
				deadline: time.Now().Add(time.Minute),
			}
			var reachedBeforeRename atomic.Bool
			var reachedAfterRename atomic.Bool

			writeFileStepMu.Lock()
			origHook := writeFileStepHook
			writeFileStepHook = func(_ context.Context, stage, path, _ string) error {
				if filepath.Base(path) != "result.json" {
					return nil
				}
				switch stage {
				case "before_rename":
					reachedBeforeRename.Store(true)
					mctx.expireNow()
				case "after_rename":
					reachedAfterRename.Store(true)
				}
				return nil
			}
			writeFileStepMu.Unlock()
			t.Cleanup(func() {
				writeFileStepMu.Lock()
				writeFileStepHook = origHook
				writeFileStepMu.Unlock()
			})

			resCopy := *validRes
			fin, err := finalizeResult(mctx, Config{OutputDir: outDeadlinePre}, &resCopy, []byte("{}\n"), nil)
			if err == nil || fin.Overall != OverallFail || fin.ExitCode != 1 {
				t.Fatalf("expected pre-rename deadline expiry to FAIL, got err=%v overall=%s rc=%d", err, fin.Overall, fin.ExitCode)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected context.DeadlineExceeded, got %v", err)
			}
			if !reachedBeforeRename.Load() {
				t.Fatal("expected before_rename hook to be reached")
			}
			if reachedAfterRename.Load() {
				t.Fatal("must not rename after deadline elapsed")
			}
			if _, statErr := os.Stat(filepath.Join(outDeadlinePre, "result.json")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("expected result.json not to exist after deadline expiry, got %v", statErr)
			}
			assertNoPassResultOnDisk(t, outDeadlinePre)
		})
	})

	t.Run("finalize_result_cancelled_after_rename_invalidates_synchronously", func(t *testing.T) {
		t.Run("cancelled_immediately_after_rename_inside_writeFileSynced", func(t *testing.T) {
			outExpireRename := filepath.Join(dir, "out-expire-after-rename")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			writeFileStepMu.Lock()
			origHook := writeFileStepHook
			writeFileStepHook = func(_ context.Context, stage, path, _ string) error {
				if filepath.Base(path) == "result.json" && stage == "after_rename" {
					cancel()
				}
				return nil
			}
			writeFileStepMu.Unlock()
			t.Cleanup(func() {
				writeFileStepMu.Lock()
				writeFileStepHook = origHook
				writeFileStepMu.Unlock()
			})

			resCopy := *validRes
			fin, err := finalizeResult(ctx, Config{OutputDir: outExpireRename}, &resCopy, []byte("{}\n"), nil)
			if err == nil || fin.Overall != OverallFail || fin.ExitCode != 1 {
				t.Fatalf("expected expired ctx after rename to force FAIL, got err=%v overall=%s rc=%d", err, fin.Overall, fin.ExitCode)
			}
			if _, statErr := os.Stat(filepath.Join(outExpireRename, "result.json")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("expected result.json to be invalidated synchronously before finalizeResult returned, got statErr=%v", statErr)
			}
			assertNoPassResultOnDisk(t, outExpireRename)
		})

		t.Run("cancelled_immediately_after_write_fn_returns", func(t *testing.T) {
			outExpireAfter := filepath.Join(dir, "out-expire-after-result")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			writeFileSyncedMu.Lock()
			origWrite := writeFileSyncedFn
			writeFileSyncedFn = func(ioCtx context.Context, path string, data []byte) error {
				err := origWrite(ioCtx, path, data)
				if filepath.Base(path) == "result.json" {
					cancel()
				}
				return err
			}
			writeFileSyncedMu.Unlock()
			t.Cleanup(func() {
				writeFileSyncedMu.Lock()
				writeFileSyncedFn = origWrite
				writeFileSyncedMu.Unlock()
			})

			resCopy := *validRes
			fin, err := finalizeResult(ctx, Config{OutputDir: outExpireAfter}, &resCopy, []byte("{}\n"), nil)
			if err == nil || fin.Overall != OverallFail || fin.ExitCode != 1 {
				t.Fatalf("expected expired ctx after result.json write to force FAIL, got err=%v overall=%s rc=%d", err, fin.Overall, fin.ExitCode)
			}
			if _, statErr := os.Stat(filepath.Join(outExpireAfter, "result.json")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("expected result.json to be invalidated synchronously on disk, got statErr=%v", statErr)
			}
			assertNoPassResultOnDisk(t, outExpireAfter)
		})

		t.Run("deadline_elapsed_during_rename_invalidates_synchronously", func(t *testing.T) {
			outDeadlinePost := filepath.Join(dir, "out-deadline-after-rename")
			mctx := &mutableDeadlineCtx{
				Context:  context.Background(),
				deadline: time.Now().Add(time.Minute),
			}
			var reachedAfterRename atomic.Bool

			writeFileStepMu.Lock()
			origHook := writeFileStepHook
			writeFileStepHook = func(_ context.Context, stage, path, _ string) error {
				if filepath.Base(path) == "result.json" && stage == "after_rename" {
					reachedAfterRename.Store(true)
					mctx.expireNow()
				}
				return nil
			}
			writeFileStepMu.Unlock()
			t.Cleanup(func() {
				writeFileStepMu.Lock()
				writeFileStepHook = origHook
				writeFileStepMu.Unlock()
			})

			resCopy := *validRes
			fin, err := finalizeResult(mctx, Config{OutputDir: outDeadlinePost}, &resCopy, []byte("{}\n"), nil)
			if err == nil || fin.Overall != OverallFail || fin.ExitCode != 1 {
				t.Fatalf("expected deadline elapsed during rename to force FAIL, got err=%v overall=%s rc=%d", err, fin.Overall, fin.ExitCode)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected context.DeadlineExceeded, got %v", err)
			}
			if !reachedAfterRename.Load() {
				t.Fatal("expected after_rename hook to be reached")
			}
			if _, statErr := os.Stat(filepath.Join(outDeadlinePost, "result.json")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("expected result.json to be invalidated synchronously after deadline during rename, got %v", statErr)
			}
			assertNoPassResultOnDisk(t, outDeadlinePost)
		})
	})

	t.Run("finalize_result_invalidation_failure_is_never_swallowed", func(t *testing.T) {
		t.Run("post_rename_cancel_invalidation_error_propagated", func(t *testing.T) {
			outInvFail := filepath.Join(dir, "out-inv-fail-post-rename")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			injectedErr := errors.New("injected unlink EACCES")

			writeFileStepMu.Lock()
			origHook := writeFileStepHook
			writeFileStepHook = func(_ context.Context, stage, path, _ string) error {
				if filepath.Base(path) == "result.json" && stage == "after_rename" {
					cancel()
				}
				return nil
			}
			writeFileStepMu.Unlock()
			t.Cleanup(func() {
				writeFileStepMu.Lock()
				writeFileStepHook = origHook
				writeFileStepMu.Unlock()
			})

			removeRegularFileMu.Lock()
			origRemove := removeRegularFileFn
			removeRegularFileFn = func(path string) error {
				if filepath.Base(path) == "result.json" {
					return injectedErr
				}
				return origRemove(path)
			}
			removeRegularFileMu.Unlock()
			t.Cleanup(func() {
				removeRegularFileMu.Lock()
				removeRegularFileFn = origRemove
				removeRegularFileMu.Unlock()
			})

			resCopy := *validRes
			fin, err := finalizeResult(ctx, Config{OutputDir: outInvFail}, &resCopy, []byte("{}\n"), nil)
			if err == nil || fin.Overall != OverallFail || fin.ExitCode != 1 {
				t.Fatalf("expected FAIL when invalidation fails, got err=%v overall=%s rc=%d", err, fin.Overall, fin.ExitCode)
			}
			if !errors.Is(err, injectedErr) {
				t.Fatalf("expected returned error to wrap invalidation failure %v, got %v", injectedErr, err)
			}
			if !strings.Contains(fin.Error, injectedErr.Error()) {
				t.Fatalf("expected Result.Error to report invalidation failure %q, got %q", injectedErr.Error(), fin.Error)
			}
		})

		t.Run("post_write_fn_cancel_invalidation_error_propagated", func(t *testing.T) {
			outInvFail2 := filepath.Join(dir, "out-inv-fail-post-write")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			injectedErr := errors.New("injected unlink EPERM")

			writeFileSyncedMu.Lock()
			origWrite := writeFileSyncedFn
			writeFileSyncedFn = func(ioCtx context.Context, path string, data []byte) error {
				err := origWrite(ioCtx, path, data)
				if filepath.Base(path) == "result.json" {
					cancel()
				}
				return err
			}
			writeFileSyncedMu.Unlock()
			t.Cleanup(func() {
				writeFileSyncedMu.Lock()
				writeFileSyncedFn = origWrite
				writeFileSyncedMu.Unlock()
			})

			removeRegularFileMu.Lock()
			origRemove := removeRegularFileFn
			removeRegularFileFn = func(path string) error {
				if filepath.Base(path) == "result.json" {
					return injectedErr
				}
				return origRemove(path)
			}
			removeRegularFileMu.Unlock()
			t.Cleanup(func() {
				removeRegularFileMu.Lock()
				removeRegularFileFn = origRemove
				removeRegularFileMu.Unlock()
			})

			resCopy := *validRes
			fin, err := finalizeResult(ctx, Config{OutputDir: outInvFail2}, &resCopy, []byte("{}\n"), nil)
			if err == nil || fin.Overall != OverallFail || fin.ExitCode != 1 {
				t.Fatalf("expected FAIL when invalidation fails after write, got err=%v overall=%s rc=%d", err, fin.Overall, fin.ExitCode)
			}
			if !errors.Is(err, injectedErr) {
				t.Fatalf("expected returned error to wrap invalidation failure %v, got %v", injectedErr, err)
			}
			if !strings.Contains(fin.Error, injectedErr.Error()) {
				t.Fatalf("expected Result.Error to report invalidation failure %q, got %q", injectedErr.Error(), fin.Error)
			}
		})
	})

	t.Run("writeFileSynced_rejects_symlink_and_fifo_and_leaves_no_temp", func(t *testing.T) {
		atomicDir := filepath.Join(dir, "atomic-checks")
		if err := os.MkdirAll(atomicDir, 0o755); err != nil {
			t.Fatal(err)
		}

		realTarget := filepath.Join(atomicDir, "real.txt")
		if err := os.WriteFile(realTarget, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		symTarget := filepath.Join(atomicDir, "link.json")
		if err := os.Symlink(realTarget, symTarget); err != nil {
			t.Fatal(err)
		}
		if err := writeFileSynced(context.Background(), symTarget, []byte("overwrite")); err == nil {
			t.Fatal("expected writeFileSynced to reject symlink target")
		}
		gotReal, err := os.ReadFile(realTarget)
		if err != nil || string(gotReal) != "keep" {
			t.Fatalf("symlink target was modified: err=%v content=%q", err, string(gotReal))
		}

		fifoTarget := filepath.Join(atomicDir, "pipe.json")
		if err := syscall.Mkfifo(fifoTarget, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := writeFileSynced(context.Background(), fifoTarget, []byte("blocked")); err == nil {
			t.Fatal("expected writeFileSynced to reject FIFO target")
		}

		normalTarget := filepath.Join(atomicDir, "result.json")
		if err := writeFileSynced(context.Background(), normalTarget, []byte("{\"overall\":\"PASS\"}\n")); err != nil {
			t.Fatalf("expected normal writeFileSynced to succeed, got %v", err)
		}
		assertNoLeftoverTempFiles(t, atomicDir)
	})
}

func assertNoPassResultOnDisk(t *testing.T, outDir string) {
	t.Helper()
	assertNoLeftoverTempFiles(t, outDir)
	resultPath := filepath.Join(outDir, "result.json")
	raw, err := os.ReadFile(resultPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		t.Fatalf("unexpected error reading %s: %v", resultPath, err)
	}
	var diskRes Result
	if jerr := json.Unmarshal(raw, &diskRes); jerr != nil {
		t.Fatalf("result.json exists on disk and failed to unmarshal: %v (raw=%q)", jerr, string(raw))
	}
	if diskRes.Overall == OverallPass || diskRes.ExitCode == 0 {
		t.Fatalf("disk result.json must never record PASS when run/finalize failed: overall=%s exit_code=%d raw=%s", diskRes.Overall, diskRes.ExitCode, string(raw))
	}
}

func assertNoLeftoverTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp-") {
			t.Fatalf("unexpected leftover temp file %q in %s", entry.Name(), dir)
		}
	}
}

type mutableDeadlineCtx struct {
	context.Context
	mu       sync.RWMutex
	deadline time.Time
}

func (m *mutableDeadlineCtx) Deadline() (time.Time, bool) {
	m.mu.RLock()
	d := m.deadline
	m.mu.RUnlock()
	return d, true
}

func (m *mutableDeadlineCtx) expireNow() {
	m.mu.Lock()
	m.deadline = time.Now().Add(-time.Millisecond)
	m.mu.Unlock()
}

type delayedDoneProc struct {
	inner    appProc
	released <-chan struct{}
	onTerm   func()
	doneOnce sync.Once
	doneCh   chan struct{}
}

func (d *delayedDoneProc) PGID() int                   { return d.inner.PGID() }
func (d *delayedDoneProc) StdinClose() error           { return d.inner.StdinClose() }
func (d *delayedDoneProc) StdoutReader() io.ReadCloser { return d.inner.StdoutReader() }
func (d *delayedDoneProc) LeaderExited() bool          { return d.inner.LeaderExited() }
func (d *delayedDoneProc) Wait() proc.Exit             { return d.inner.Wait() }
func (d *delayedDoneProc) StderrSnapshot() string      { return d.inner.StderrSnapshot() }

func (d *delayedDoneProc) Terminate() error {
	if d.onTerm != nil {
		d.onTerm()
	}
	return d.inner.Terminate()
}

func (d *delayedDoneProc) Done() <-chan struct{} {
	d.doneOnce.Do(func() {
		d.doneCh = make(chan struct{})
		go func() {
			<-d.released
			<-d.inner.Done()
			close(d.doneCh)
		}()
	})
	return d.doneCh
}
