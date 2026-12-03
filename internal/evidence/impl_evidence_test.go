package evidence

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/plan"
)

type commitMapLoader struct {
	plans map[string]plan.Plan
}

func (l commitMapLoader) LoadAt(commitOID, planID string) (plan.Plan, plan.RiskPolicy, error) {
	pl, ok := l.plans[commitOID]
	if !ok {
		return plan.Plan{}, plan.RiskPolicy{}, os.ErrNotExist
	}
	return pl, plan.RiskPolicy{}, nil
}

func TestRunImplementationEvidenceGreenAndFailedAndWorktreeIsolation(t *testing.T) {
	root := newRunnerFixtureRepo(t)
	planCommit := headOID(t, root)
	baseCommit := commitRunTestSh(t, root, "#!/bin/sh\necho failing\nexit 1\n")

	// Advance HEAD with implementation making tests green, and also dirty the
	// user's worktree to prove runner checks out detached worktree at head_commit.
	headCommit := commitRunTestSh(t, root, "#!/bin/sh\necho all-green\nexit 0\n")
	writeFileT(t, root, "run_test.sh", "#!/bin/sh\necho dirty-worktree\nexit 99\n")

	casDir := filepath.Join(t.TempDir(), "cas")
	regPath := filepath.Join(t.TempDir(), "wt.jsonl")
	ld := commitMapLoader{
		plans: map[string]plan.Plan{
			planCommit: testPlan(),
		},
	}

	ev, err := RunImplementationEvidence(
		context.Background(),
		root, casDir, regPath,
		ld,
		ImplRunSpec{
			TaskRunID:  "01ARZ3NDEKTSV4RRFFQ69G5FAV",
			PlanID:     "P1",
			TaskID:     "T1",
			PlanCommit: planCommit,
			BaseCommit: baseCommit,
			HeadRef:    "HEAD", // rev-parsed to full OID by runner
		},
		func() string { return "01ARZ3NDEKTSV4RRFFQ69G5FB1" },
		testNow,
	)
	if err != nil {
		t.Fatalf("RunImplementationEvidence: %v", err)
	}
	if ev.SchemaVersion != 1 || ev.Kind != "test_run" {
		t.Fatalf("unexpected schema/kind: %+v", ev)
	}
	if ev.PlanCommit != planCommit || ev.BaseCommit != baseCommit {
		t.Fatalf("commits mismatch: plan=%s base=%s", ev.PlanCommit, ev.BaseCommit)
	}
	if ev.HeadCommit != headCommit {
		t.Fatalf("HeadCommit should be rev-parsed to %s, got %s", headCommit, ev.HeadCommit)
	}
	if ev.Result != "green" || ev.ExitCode != 0 {
		t.Fatalf("expected green/0 (must ignore dirty worktree), got result=%q exit=%d", ev.Result, ev.ExitCode)
	}
	outBytes, err := OpenCAS(casDir, ev.StdoutDigest)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(outBytes), "all-green") {
		t.Fatalf("expected stdout from committed head_commit, got %q", string(outBytes))
	}

	// Non-zero exit at baseCommit -> Result == "failed"
	evFail, err := RunImplementationEvidence(
		context.Background(),
		root, casDir, regPath,
		ld,
		ImplRunSpec{
			TaskRunID:  "01ARZ3NDEKTSV4RRFFQ69G5FAV",
			PlanID:     "P1",
			TaskID:     "T1",
			PlanCommit: planCommit,
			BaseCommit: baseCommit,
			HeadRef:    baseCommit[:12], // short ref rev-parsed to full OID
		},
		func() string { return "01ARZ3NDEKTSV4RRFFQ69G5FB2" },
		testNow,
	)
	if err != nil {
		t.Fatalf("RunImplementationEvidence (failed run): %v", err)
	}
	if evFail.HeadCommit != baseCommit || evFail.Result != "failed" || evFail.ExitCode != 1 {
		t.Fatalf("expected failed/1 at %s, got %+v", baseCommit, evFail)
	}
}

func TestRunImplementationEvidenceRejectsNonAncestorAndTimeout(t *testing.T) {
	root := newRunnerFixtureRepo(t)
	planCommit := headOID(t, root)
	runGitT(t, root, "checkout", "-q", "-b", "branchA")
	branchACommit := commitRunTestSh(t, root, "#!/bin/sh\nsleep 5\n")
	runGitT(t, root, "checkout", "-q", "-b", "branchB", planCommit)
	branchBCommit := commitRunTestSh(t, root, "#!/bin/sh\necho branchB\nexit 0\n")

	casDir := filepath.Join(t.TempDir(), "cas")
	regPath := filepath.Join(t.TempDir(), "wt.jsonl")
	ld := commitMapLoader{plans: map[string]plan.Plan{planCommit: testPlan()}}

	// Non-ancestor rejected fail-closed.
	if _, err := RunImplementationEvidence(
		context.Background(),
		root, casDir, regPath,
		ld,
		ImplRunSpec{
			TaskRunID:  "01ARZ3NDEKTSV4RRFFQ69G5FAV",
			PlanID:     "P1",
			TaskID:     "T1",
			PlanCommit: planCommit,
			BaseCommit: branchACommit,
			HeadRef:    branchBCommit,
		},
		func() string { return "01ARZ3NDEKTSV4RRFFQ69G5FB3" },
		testNow,
	); err == nil {
		t.Fatal("expected error when base_commit is not an ancestor of head_commit")
	}

	// Timeout -> Result == "error"
	evTimeout, err := RunImplementationEvidence(
		context.Background(),
		root, casDir, regPath,
		ld,
		ImplRunSpec{
			TaskRunID:  "01ARZ3NDEKTSV4RRFFQ69G5FAV",
			PlanID:     "P1",
			TaskID:     "T1",
			PlanCommit: planCommit,
			BaseCommit: planCommit,
			HeadRef:    branchACommit,
			Timeout:    100 * time.Millisecond,
		},
		func() string { return "01ARZ3NDEKTSV4RRFFQ69G5FB4" },
		testNow,
	)
	if err != nil {
		t.Fatalf("unexpected runner error on timeout: %v", err)
	}
	if evTimeout.Result != "error" {
		t.Fatalf("expected result=error on timeout, got %q", evTimeout.Result)
	}
}

func TestVerifyImplementationEvidenceSet(t *testing.T) {
	root := newRunnerFixtureRepo(t)
	planCommit := headOID(t, root)
	baseCommit := commitRunTestSh(t, root, "#!/bin/sh\nexit 1\n")
	headCommit := commitRunTestSh(t, root, "#!/bin/sh\necho ok\nexit 0\n")

	casDir := filepath.Join(t.TempDir(), "cas")
	regPath := filepath.Join(t.TempDir(), "wt.jsonl")
	ld := commitMapLoader{plans: map[string]plan.Plan{planCommit: testPlan()}}

	evGreen, err := RunImplementationEvidence(
		context.Background(), root, casDir, regPath, ld,
		ImplRunSpec{
			TaskRunID:  "TR1",
			PlanID:     "P1",
			TaskID:     "T1",
			PlanCommit: planCommit,
			BaseCommit: baseCommit,
			HeadRef:    headCommit,
		},
		func() string { return "EV1" },
		testNow,
	)
	if err != nil {
		t.Fatal(err)
	}
	evRed, err := RunImplementationEvidence(
		context.Background(), root, casDir, regPath, ld,
		ImplRunSpec{
			TaskRunID:  "TR1",
			PlanID:     "P1",
			TaskID:     "T1",
			PlanCommit: planCommit,
			BaseCommit: baseCommit,
			HeadRef:    baseCommit,
		},
		func() string { return "EV0" },
		testNow,
	)
	if err != nil {
		t.Fatal(err)
	}

	// Valid set containing a failed run at baseCommit plus a green run at headCommit passes.
	if err := VerifyImplementationEvidenceSet(casDir, ld, "TR1", "P1", "T1", planCommit, baseCommit, headCommit, []ImplementationEvidence{evRed, evGreen}); err != nil {
		t.Fatalf("VerifyImplementationEvidenceSet valid: %v", err)
	}

	// Empty set fails.
	if err := VerifyImplementationEvidenceSet(casDir, ld, "TR1", "P1", "T1", planCommit, baseCommit, headCommit, nil); err == nil {
		t.Fatal("expected empty set rejection")
	}

	// Only failed run fails.
	if err := VerifyImplementationEvidenceSet(casDir, ld, "TR1", "P1", "T1", planCommit, baseCommit, headCommit, []ImplementationEvidence{evRed}); err == nil {
		t.Fatal("expected rejection when no green run at promotionHead")
	}

	// Forged command fails.
	forgedCmd := evGreen
	forgedCmd.Command = plan.Command{Executable: "true"}
	if err := VerifyImplementationEvidenceSet(casDir, ld, "TR1", "P1", "T1", planCommit, baseCommit, headCommit, []ImplementationEvidence{forgedCmd}); err == nil {
		t.Fatal("expected rejection when command differs from committed TestContract")
	}

	// Foreign TaskRunID fails.
	foreign := evGreen
	foreign.TaskRunID = "TR_OTHER"
	if err := VerifyImplementationEvidenceSet(casDir, ld, "TR1", "P1", "T1", planCommit, baseCommit, headCommit, []ImplementationEvidence{foreign}); err == nil {
		t.Fatal("expected rejection for foreign task_run_id")
	}

	// Missing CAS artifact fails closed.
	missingCAS := evGreen
	missingCAS.StdoutDigest = "sha256:" + strings.Repeat("f", 64)
	if err := VerifyImplementationEvidenceSet(casDir, ld, "TR1", "P1", "T1", planCommit, baseCommit, headCommit, []ImplementationEvidence{missingCAS}); err == nil {
		t.Fatal("expected rejection when CAS artifact is missing")
	}
}

type spyPlanContextLoader struct {
	inner  PlanContextLoader
	called *bool
}

func (s spyPlanContextLoader) LoadAt(commitOID, planID string) (plan.Plan, plan.RiskPolicy, error) {
	*s.called = true
	return s.inner.LoadAt(commitOID, planID)
}

func TestRunImplementationEvidence_D3RejectsUntrustedRepoRootsAndInputsBeforeSubprocess(t *testing.T) {
	realRepo := newRunnerFixtureRepo(t)
	commit := headOID(t, realRepo)
	casDir, registryPath := runFixtureDirs(t)

	nonGitDir := t.TempDir()
	symlinkRepo := filepath.Join(t.TempDir(), "symlink-repo")
	if err := os.Symlink(realRepo, symlinkRepo); err != nil {
		t.Fatal(err)
	}
	outsideGit := t.TempDir()
	escapingGitRepo := t.TempDir()
	if err := os.Symlink(outsideGit, filepath.Join(escapingGitRepo, ".git")); err != nil {
		t.Fatal(err)
	}

	gitMarker := filepath.Join(t.TempDir(), "git-invoked")
	prependFakeGitToPath(t, gitMarker)

	validRS := ImplRunSpec{
		TaskRunID:  "01ARZ3NDEKTSV4RRFFQ69G5FAV",
		PlanID:     "P1",
		TaskID:     "T1",
		PlanCommit: commit,
		BaseCommit: commit,
		HeadRef:    "HEAD",
	}

	cases := []struct {
		name         string
		repoRoot     string
		casDir       string
		registryPath string
		rs           ImplRunSpec
	}{
		{name: "empty repoRoot", repoRoot: "", casDir: casDir, registryPath: registryPath, rs: validRS},
		{name: "non-existent repoRoot", repoRoot: filepath.Join(t.TempDir(), "missing"), casDir: casDir, registryPath: registryPath, rs: validRS},
		{name: "non-git directory", repoRoot: nonGitDir, casDir: casDir, registryPath: registryPath, rs: validRS},
		{name: "symlinked repoRoot", repoRoot: symlinkRepo, casDir: casDir, registryPath: registryPath, rs: validRS},
		{name: "escaping .git symlink", repoRoot: escapingGitRepo, casDir: casDir, registryPath: registryPath, rs: validRS},
		{name: "dot-dot traversal repoRoot", repoRoot: realRepo + "/../" + filepath.Base(realRepo), casDir: casDir, registryPath: registryPath, rs: validRS},
		{name: "nul byte repoRoot", repoRoot: realRepo + "\x00evil", casDir: casDir, registryPath: registryPath, rs: validRS},
		{name: "UNC backslash repoRoot", repoRoot: `\\fileserver\share\repo`, casDir: casDir, registryPath: registryPath, rs: validRS},
		{name: "https remote repoRoot", repoRoot: "https://github.com/untrusted/repo.git", casDir: casDir, registryPath: registryPath, rs: validRS},
		{name: "scp remote repoRoot", repoRoot: "git@github.com:untrusted/repo.git", casDir: casDir, registryPath: registryPath, rs: validRS},
		{name: "remote casDir", repoRoot: realRepo, casDir: "https://evil.example/cas", registryPath: registryPath, rs: validRS},
		{name: "traversal registryPath", repoRoot: realRepo, casDir: casDir, registryPath: "../outside/wt.jsonl", rs: validRS},
		{name: "traversal PlanID", repoRoot: realRepo, casDir: casDir, registryPath: registryPath, rs: ImplRunSpec{TaskRunID: "TR1", PlanID: "../P1", TaskID: "T1", PlanCommit: commit, BaseCommit: commit, HeadRef: "HEAD"}},
		{name: "slash in TaskRunID", repoRoot: realRepo, casDir: casDir, registryPath: registryPath, rs: ImplRunSpec{TaskRunID: "TR1/evil", PlanID: "P1", TaskID: "T1", PlanCommit: commit, BaseCommit: commit, HeadRef: "HEAD"}},
		{name: "traversal HeadRef", repoRoot: realRepo, casDir: casDir, registryPath: registryPath, rs: ImplRunSpec{TaskRunID: "TR1", PlanID: "P1", TaskID: "T1", PlanCommit: commit, BaseCommit: commit, HeadRef: "../HEAD"}},
		{name: "remote HeadRef", repoRoot: realRepo, casDir: casDir, registryPath: registryPath, rs: ImplRunSpec{TaskRunID: "TR1", PlanID: "P1", TaskID: "T1", PlanCommit: commit, BaseCommit: commit, HeadRef: "https://evil.example/head"}},
		{name: "scp HeadRef", repoRoot: realRepo, casDir: casDir, registryPath: registryPath, rs: ImplRunSpec{TaskRunID: "TR1", PlanID: "P1", TaskID: "T1", PlanCommit: commit, BaseCommit: commit, HeadRef: "git@github.com:untrusted/repo.git"}},
		{name: "flag injection BaseCommit", repoRoot: realRepo, casDir: casDir, registryPath: registryPath, rs: ImplRunSpec{TaskRunID: "TR1", PlanID: "P1", TaskID: "T1", PlanCommit: commit, BaseCommit: "--upload-pack=evil", HeadRef: "HEAD"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loaderCalled := false
			ulidCalled := false
			ld := spyPlanContextLoader{inner: commitMapLoader{plans: map[string]plan.Plan{commit: testPlan()}}, called: &loaderCalled}
			_, err := RunImplementationEvidence(context.Background(), tc.repoRoot, tc.casDir, tc.registryPath, ld, tc.rs, func() string {
				ulidCalled = true
				return evID(t, "impld3")
			}, testNow)
			if !errors.Is(err, ErrUntrustedTarget) {
				t.Fatalf("expected ErrUntrustedTarget, got %v", err)
			}
			if loaderCalled {
				t.Fatal("PlanContextLoader must not be called when repoRoot/inputs fail D3 trust boundary")
			}
			if ulidCalled {
				t.Fatal("ulid callback must not be called when repoRoot/inputs fail D3 trust boundary")
			}
			assertMarkerUntouched(t, gitMarker, "git")
		})
	}
}

func TestRunImplementationEvidence_D3RejectsUntrustedCommandsBeforeWorktree(t *testing.T) {
	baseDir := t.TempDir()
	root := filepath.Join(baseDir, "repo")
	outsideDir := filepath.Join(baseDir, "outside")
	for _, d := range []string{filepath.Join(root, "scripts"), outsideDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runGitT(t, root, "init", "-q")
	runGitT(t, root, "config", "user.email", "t@t.com")
	runGitT(t, root, "config", "user.name", "t")
	writeFileT(t, root, "run_test.sh", "#!/bin/sh\nexit 0\n")
	runGitT(t, root, "add", "-A")
	runGitT(t, root, "commit", "-q", "-m", "baseline")
	planCommit := headOID(t, root)

	cmdMarker := filepath.Join(t.TempDir(), "impl-cmd-invoked")
	outsideScript := plantMarkerScript(t, outsideDir, "evil.sh", cmdMarker)
	if err := os.Symlink(outsideScript, filepath.Join(root, "escaped-file.sh")); err != nil {
		t.Fatal(err)
	}

	casDir, registryPath := runFixtureDirs(t)
	cases := []struct {
		name string
		cmd  plan.Command
	}{
		{name: "empty executable", cmd: plan.Command{Executable: ""}},
		{name: "dot-dot traversal argv", cmd: plan.Command{Executable: "sh", Argv: []string{"../outside/evil.sh"}}},
		{name: "external absolute executable", cmd: plan.Command{Executable: outsideScript}},
		{name: "symlink file escape bare argv", cmd: plan.Command{Executable: "sh", Argv: []string{"escaped-file.sh"}}},
		{name: "https remote executable", cmd: plan.Command{Executable: "https://evil.example/payload.sh"}},
		{name: "scp remote argv", cmd: plan.Command{Executable: "git", Argv: []string{"clone", "git@github.com:untrusted/repo.git"}}},
		{name: "UNC path argv", cmd: plan.Command{Executable: "sh", Argv: []string{`\\fileserver\share\evil.sh`}}},
		{name: "nul byte in argv", cmd: plan.Command{Executable: "sh", Argv: []string{"run_test.sh\x00evil"}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pl := plan.Plan{
				PlanID: "P1",
				Tasks: []plan.Task{{
					ID: "T1",
					TestContract: plan.TestContract{
						Command:         tc.cmd,
						ExpectedFailure: plan.ExpectedFailure{TestIDs: []string{"TestX"}, Matcher: "FAIL"},
					},
				}},
			}
			ld := commitMapLoader{plans: map[string]plan.Plan{planCommit: pl}}
			rs := ImplRunSpec{
				TaskRunID:  "01ARZ3NDEKTSV4RRFFQ69G5FAV",
				PlanID:     "P1",
				TaskID:     "T1",
				PlanCommit: planCommit,
				BaseCommit: planCommit,
				HeadRef:    "HEAD",
			}
			ulidCalled := false
			_, err := RunImplementationEvidence(context.Background(), root, casDir, registryPath, ld, rs, func() string {
				ulidCalled = true
				return evID(t, "implcmd")
			}, testNow)
			if !errors.Is(err, ErrUntrustedTarget) {
				t.Fatalf("expected ErrUntrustedTarget for cmd %+v, got %v", tc.cmd, err)
			}
			if ulidCalled {
				t.Fatal("ulid/worktree allocation must not run for untrusted command")
			}
			assertMarkerUntouched(t, cmdMarker, "command")
			assertNoZombieWorktrees(t, root)
		})
	}
}

func TestRunImplementationEvidence_RejectsRepoRootAbsolutePathBypass(t *testing.T) {
	root := newRunnerFixtureRepo(t)
	planCommit := headOID(t, root)

	// Commit a failing script at HeadCommit, then overwrite the same path in
	// the original worktree with a passing script.
	headCommit := commitRunTestSh(t, root, "#!/bin/sh\necho head-fails\nexit 1\n")
	writeFileT(t, root, "run_test.sh", "#!/bin/sh\necho worktree-green\nexit 0\n")

	absScript := filepath.Join(root, "run_test.sh")
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	canonicalScript := filepath.Join(canonicalRoot, "run_test.sh")

	cases := []struct {
		name string
		cmd  plan.Command
	}{
		{
			name: "sh with abs repoRoot script in argv",
			cmd:  plan.Command{Executable: "sh", Argv: []string{absScript}},
		},
		{
			name: "sh with canonical abs repoRoot script in argv",
			cmd:  plan.Command{Executable: "sh", Argv: []string{canonicalScript}},
		},
		{
			name: "abs repoRoot script as executable",
			cmd:  plan.Command{Executable: absScript},
		},
		{
			name: "abs repoRoot script in key=value argv",
			cmd:  plan.Command{Executable: "sh", Argv: []string{"--script=" + absScript}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			casDir, registryPath := runFixtureDirs(t)
			pl := plan.Plan{
				PlanID: "P1",
				Tasks: []plan.Task{{
					ID: "T1",
					TestContract: plan.TestContract{
						Command:         tc.cmd,
						ExpectedFailure: plan.ExpectedFailure{TestIDs: []string{"TestX"}, Matcher: "FAIL"},
					},
				}},
			}
			ld := commitMapLoader{plans: map[string]plan.Plan{planCommit: pl}}
			rs := ImplRunSpec{
				TaskRunID:  "01ARZ3NDEKTSV4RRFFQ69G5FAV",
				PlanID:     "P1",
				TaskID:     "T1",
				PlanCommit: planCommit,
				BaseCommit: planCommit,
				HeadRef:    headCommit,
			}
			ulidCalled := false
			ev, err := RunImplementationEvidence(context.Background(), root, casDir, registryPath, ld, rs, func() string {
				ulidCalled = true
				return evID(t, "absbypass")
			}, testNow)
			if !errors.Is(err, ErrUntrustedTarget) {
				t.Fatalf("expected ErrUntrustedTarget for %+v, got err=%v ev=%+v", tc.cmd, err, ev)
			}
			if ev.Result == "green" || ev.EvidenceID != "" {
				t.Fatalf("must not produce green or non-empty evidence on rejected command: %+v", ev)
			}
			if ulidCalled {
				t.Fatal("ulid/worktree allocation must not run for repoRoot absolute path")
			}
			assertNoZombieWorktrees(t, root)
		})
	}
}

func plantMarkerScript(t *testing.T, dir, name, markerPath string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	body := fmt.Sprintf("#!/bin/sh\ntouch %q\nexit 1\n", markerPath)
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatalf("write marker script %s: %v", p, err)
	}
	return p
}

func prependFakeGitToPath(t *testing.T, gitMarkerPath string) {
	t.Helper()
	binDir := t.TempDir()
	plantMarkerScript(t, binDir, "git", gitMarkerPath)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func assertMarkerUntouched(t *testing.T, markerPath, label string) {
	t.Helper()
	if _, err := os.Stat(markerPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s marker %q exists (err=%v): subprocess must NOT have been invoked", label, markerPath, err)
	}
}
