package packsmoke

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/proc"
)

// @bdd-scenario: B3B-L1-06
func TestVerifyBundledCLIs(t *testing.T) {
	dir := canonicalTempDir(t)
	fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{DummyAppBinary: true})

	extractDir := filepath.Join(dir, "ext")
	bundle, err := SafeExtract(context.Background(), fix.ZipPath, extractDir, ExtractLimits{}, nil)
	if err != nil {
		t.Fatalf("extract fixture: %v", err)
	}

	pins, err := ReadCLIPins(fix.RepoRoot)
	if err != nil {
		t.Fatalf("ReadCLIPins: %v", err)
	}
	if pins.ClaudeVersion != "2.1.223" || pins.CodexVersion != "0.146.1" {
		t.Fatalf("unexpected pins: %+v", pins)
	}

	rep, err := VerifyBundledCLIs(context.Background(), bundle.ToolsDir, pins, CLIProbeOptions{
		NodePath:  fix.FakeNodeBin,
		TermGrace: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("VerifyBundledCLIs failed: %v", err)
	}
	if rep.Claude.ActualVersion != "2.1.223" || rep.Codex.ActualVersion != "0.146.1" {
		t.Fatalf("unexpected probe versions: %+v", rep)
	}
	if rep.NodePath != fix.FakeNodeBin || rep.NodeVersion != "v26.0.0" {
		t.Fatalf("unexpected node record: path=%q ver=%q", rep.NodePath, rep.NodeVersion)
	}
}

// @bdd-scenario: B3B-L1-06
func TestVerifyBundledCLIsFailureCases(t *testing.T) {
	t.Run("version_mismatch", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{
			ClaudeVersion:  "2.1.200",
			ClaudePinned:   "2.1.223",
			DummyAppBinary: true,
		})
		bundle, err := SafeExtract(context.Background(), fix.TGZPath, filepath.Join(dir, "ext"), ExtractLimits{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		pins, err := ReadCLIPins(fix.RepoRoot)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBundledCLIs(context.Background(), bundle.ToolsDir, pins, CLIProbeOptions{NodePath: fix.FakeNodeBin}); err == nil {
			t.Fatal("expected version mismatch to fail")
		}
	})

	t.Run("nonzero_exit_code", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{CodexExitCode: 2, DummyAppBinary: true})
		bundle, err := SafeExtract(context.Background(), fix.TGZPath, filepath.Join(dir, "ext"), ExtractLimits{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		pins, err := ReadCLIPins(fix.RepoRoot)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBundledCLIs(context.Background(), bundle.ToolsDir, pins, CLIProbeOptions{NodePath: fix.FakeNodeBin}); err == nil {
			t.Fatal("expected nonzero exit code to fail")
		}
	})

	t.Run("escaping_symlink_in_tools", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{DummyAppBinary: true})
		bundle, err := SafeExtract(context.Background(), fix.TGZPath, filepath.Join(dir, "ext"), ExtractLimits{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(dir, "outside-claude")
		if err := os.WriteFile(outside, []byte("#!/bin/sh\necho 2.1.223\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		claudeBin := filepath.Join(bundle.ToolsDir, "claude-cli", "node_modules", ".bin", "claude")
		_ = os.Remove(claudeBin)
		if err := os.Symlink(outside, claudeBin); err != nil {
			t.Fatal(err)
		}
		pins, err := ReadCLIPins(fix.RepoRoot)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBundledCLIs(context.Background(), bundle.ToolsDir, pins, CLIProbeOptions{NodePath: fix.FakeNodeBin}); err == nil {
			t.Fatal("expected escaping CLI symlink to fail")
		}
	})

	t.Run("non_executable_target", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{DummyAppBinary: true})
		bundle, err := SafeExtract(context.Background(), fix.TGZPath, filepath.Join(dir, "ext"), ExtractLimits{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(bundle.ToolsDir, "codex-cli", "node_modules", "@openai", "codex", "codex.sh")
		if err := os.Chmod(target, 0o644); err != nil {
			t.Fatal(err)
		}
		pins, err := ReadCLIPins(fix.RepoRoot)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBundledCLIs(context.Background(), bundle.ToolsDir, pins, CLIProbeOptions{NodePath: fix.FakeNodeBin}); err == nil {
			t.Fatal("expected non-executable CLI to fail")
		}
	})

	t.Run("bounded_probe_timeout_respects_deadline", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{ClaudeSleepSec: "5", DummyAppBinary: true})
		bundle, err := SafeExtract(context.Background(), fix.TGZPath, filepath.Join(dir, "ext"), ExtractLimits{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		pins, err := ReadCLIPins(fix.RepoRoot)
		if err != nil {
			t.Fatal(err)
		}
		budget := 1300 * time.Millisecond
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		start := time.Now()
		if _, err := VerifyBundledCLIs(ctx, bundle.ToolsDir, pins, CLIProbeOptions{
			NodePath:  fix.FakeNodeBin,
			TermGrace: 50 * time.Millisecond,
		}); err == nil {
			t.Fatal("expected timed-out CLI probe to fail")
		}
		if elapsed := time.Since(start); elapsed > budget {
			t.Fatalf("probe exceeded deadline budget %s (elapsed=%s)", budget, elapsed)
		}
	})

	t.Run("insufficient_deadline_refuses_to_spawn", func(t *testing.T) {
		dir := canonicalTempDir(t)
		marker := filepath.Join(dir, "claude-ran.marker")
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{
			ClaudeScript:   fmt.Sprintf("#!/bin/sh\ntouch %q\necho '2.1.223 (Claude Code)'\n", marker),
			DummyAppBinary: true,
		})
		bundle, err := SafeExtract(context.Background(), fix.TGZPath, filepath.Join(dir, "ext"), ExtractLimits{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		pins, err := ReadCLIPins(fix.RepoRoot)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if _, err := VerifyBundledCLIs(ctx, bundle.ToolsDir, pins, CLIProbeOptions{
			NodePath:  fix.FakeNodeBin,
			TermGrace: 50 * time.Millisecond,
		}); err == nil {
			t.Fatal("expected insufficient deadline to refuse probe")
		}
		if _, statErr := os.Stat(marker); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("CLI binary should not have spawned when remaining budget < termGrace+cleanupOverhead")
		}
	})

	t.Run("rejects_truncated_version_0_146_1_999", func(t *testing.T) {
		for _, out := range []string{"codex-cli 0.146.1.999", "0.146.1.999", "codex-cli 0.146.1\nextra"} {
			dir := canonicalTempDir(t)
			fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{
				CodexScript:    fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' %q\n", out),
				DummyAppBinary: true,
			})
			bundle, err := SafeExtract(context.Background(), fix.TGZPath, filepath.Join(dir, "ext"), ExtractLimits{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			pins, err := ReadCLIPins(fix.RepoRoot)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := VerifyBundledCLIs(context.Background(), bundle.ToolsDir, pins, CLIProbeOptions{NodePath: fix.FakeNodeBin}); err == nil {
				t.Fatalf("expected version output %q to be rejected", out)
			}
		}
	})

	t.Run("rejects_oversized_stdout", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{
			CodexScript:    "#!/bin/sh\nhead -c 81920 /dev/zero | tr '\\0' 'a'\necho 'codex-cli 0.146.1'\n",
			DummyAppBinary: true,
		})
		bundle, err := SafeExtract(context.Background(), fix.TGZPath, filepath.Join(dir, "ext"), ExtractLimits{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		pins, err := ReadCLIPins(fix.RepoRoot)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyBundledCLIs(context.Background(), bundle.ToolsDir, pins, CLIProbeOptions{NodePath: fix.FakeNodeBin}); err == nil {
			t.Fatal("expected oversized CLI stdout to fail")
		}
	})

	t.Run("parent_cancel_reaps_probe_and_converges_reader", func(t *testing.T) {
		dir := canonicalTempDir(t)
		pgidFile := filepath.Join(dir, "probe.pgid")
		probeScript := filepath.Join(dir, "ignore-term-probe.sh")
		scriptBody := fmt.Sprintf("#!/bin/sh\ntrap '' TERM\nsh -c \"trap '' TERM; sleep 30\" &\necho $$ > %q\necho 'ready'\nsleep 30\n", pgidFile)
		if err := os.WriteFile(probeScript, []byte(scriptBody), 0o755); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		type probeResult struct {
			out []byte
			ex  proc.Exit
			err error
		}
		done := make(chan probeResult, 1)
		go func() {
			out, ex, err := runBoundedProbe(ctx, proc.Config{
				Binary:    probeScript,
				TermGrace: 80 * time.Millisecond,
			}, maxProbeOutputBytes)
			done <- probeResult{out: out, ex: ex, err: err}
		}()

		var pgid int
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			raw, rerr := os.ReadFile(pgidFile)
			if rerr == nil {
				if parsed, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && parsed > 0 {
					pgid = parsed
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		if pgid <= 0 {
			cancel()
			<-done
			t.Fatal("probe did not record its pgid in time")
		}
		if kerr := syscall.Kill(-pgid, 0); kerr != nil {
			cancel()
			<-done
			t.Fatalf("expected probe group %d to be alive before cancel, got: %v", pgid, kerr)
		}

		cancel()
		var res probeResult
		select {
		case res = <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("runBoundedProbe did not converge after parent cancel")
		}

		if !errors.Is(res.err, context.Canceled) {
			t.Fatalf("expected context.Canceled error, got: %v", res.err)
		}
		if kerr := syscall.Kill(-pgid, 0); !errors.Is(kerr, syscall.ESRCH) {
			t.Fatalf("expected process group %d to be reaped (ESRCH) before return, got: %v", pgid, kerr)
		}

		stackBuf := make([]byte, 1<<20)
		stackLen := runtime.Stack(stackBuf, true)
		if bytes.Contains(stackBuf[:stackLen], []byte("readBoundedAndDrain")) {
			t.Fatalf("stdout reader goroutine still running after runBoundedProbe returned")
		}
	})

	t.Run("node_probe_cleanup_incomplete_fails_verify_bundled_clis", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{DummyAppBinary: true})
		bundle, err := SafeExtract(context.Background(), fix.TGZPath, filepath.Join(dir, "ext"), ExtractLimits{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		pins, err := ReadCLIPins(fix.RepoRoot)
		if err != nil {
			t.Fatal(err)
		}

		runNodeProbeMu.Lock()
		origFn := runNodeProbeFn
		runNodeProbeFn = func(ctx context.Context, cfg proc.Config, maxStdoutBytes int) ([]byte, proc.Exit, error) {
			out, ex, err := origFn(ctx, cfg, maxStdoutBytes)
			ex.CleanupIncomplete = true
			return out, ex, err
		}
		runNodeProbeMu.Unlock()
		t.Cleanup(func() {
			runNodeProbeMu.Lock()
			runNodeProbeFn = origFn
			runNodeProbeMu.Unlock()
		})

		_, err = VerifyBundledCLIs(context.Background(), bundle.ToolsDir, pins, CLIProbeOptions{
			NodePath:  fix.FakeNodeBin,
			TermGrace: 100 * time.Millisecond,
		})
		if !errors.Is(err, proc.ErrCleanupIncomplete) {
			t.Fatalf("expected VerifyBundledCLIs to fail with ErrCleanupIncomplete, got: %v", err)
		}
	})

	t.Run("node_probe_timeout_fails_verify_bundled_clis", func(t *testing.T) {
		dir := canonicalTempDir(t)
		fix := createFakeArtifactFixture(t, dir, fakeFixtureOpts{DummyAppBinary: true})
		bundle, err := SafeExtract(context.Background(), fix.TGZPath, filepath.Join(dir, "ext"), ExtractLimits{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		pins, err := ReadCLIPins(fix.RepoRoot)
		if err != nil {
			t.Fatal(err)
		}

		slowNode := filepath.Join(dir, "slow-node")
		if err := os.WriteFile(slowNode, []byte("#!/bin/sh\ntrap '' TERM\nsleep 5\n"), 0o755); err != nil {
			t.Fatal(err)
		}

		budget := 1300 * time.Millisecond
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		start := time.Now()
		_, err = VerifyBundledCLIs(ctx, bundle.ToolsDir, pins, CLIProbeOptions{
			NodePath:  slowNode,
			TermGrace: 50 * time.Millisecond,
		})
		if err == nil {
			t.Fatal("expected timed-out node probe to fail VerifyBundledCLIs")
		}
		if elapsed := time.Since(start); elapsed > budget {
			t.Fatalf("VerifyBundledCLIs exceeded deadline %s (elapsed=%s)", budget, elapsed)
		}
	})
}
