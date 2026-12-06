package packsmoke

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/audit"
)

// fakeBehaviorSpec configures the in-bundle fake sdlc-workbench binary used by
// offline fake-only tests via TestMain.
type fakeBehaviorSpec struct {
	Scenario        string `json:"scenario"`
	EnvSnapshotPath string `json:"env_snapshot_path,omitempty"`
	ToolsDirSubpath string `json:"tools_dir_subpath,omitempty"`
}

const fakeAppResourcesFlagPrefix = "--packsmoke-fake-resources="

func TestMain(m *testing.M) {
	if resDir, ok := fakeAppResourcesDirFromArgs(os.Args[1:]); ok {
		os.Exit(runFakeWorkbenchApp(resDir))
	}
	if filepath.Base(os.Args[0]) == "sdlc-workbench" {
		os.Exit(runFakeWorkbenchApp(""))
	}
	os.Exit(m.Run())
}

func fakeAppResourcesDirFromArgs(args []string) (string, bool) {
	for _, arg := range args {
		if resDir, ok := strings.CutPrefix(arg, fakeAppResourcesFlagPrefix); ok && resDir != "" {
			return resDir, true
		}
	}
	return "", false
}

func runFakeWorkbenchApp(resDir string) int {
	if resDir == "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake-app executable:", err)
			return 2
		}
		resDir = filepath.Clean(filepath.Join(filepath.Dir(exe), "..", "Resources"))
	}
	specBytes, err := os.ReadFile(filepath.Join(resDir, "fake-app-behavior.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake-app behavior read:", err)
		return 2
	}
	var spec fakeBehaviorSpec
	if err := json.Unmarshal(specBytes, &spec); err != nil {
		fmt.Fprintln(os.Stderr, "fake-app behavior decode:", err)
		return 2
	}

	if spec.EnvSnapshotPath != "" {
		snap := map[string]string{
			"WORKBENCH_WORKSPACE":            os.Getenv("WORKBENCH_WORKSPACE"),
			"WORKBENCH_TOOLS_DIR":            os.Getenv("WORKBENCH_TOOLS_DIR"),
			"WORKBENCH_MCP_COMMAND_OVERRIDE": os.Getenv("WORKBENCH_MCP_COMMAND_OVERRIDE"),
			"WORKBENCH_E2E_START_HIDDEN":     os.Getenv("WORKBENCH_E2E_START_HIDDEN"),
			"WORKBENCH_APPROVAL_TIMEOUT":     os.Getenv("WORKBENCH_APPROVAL_TIMEOUT"),
			"B3B_ALLOW_NATIVE":               os.Getenv("B3B_ALLOW_NATIVE"),
		}
		if b, merr := json.Marshal(snap); merr == nil {
			_ = os.WriteFile(spec.EnvSnapshotPath, b, 0o644)
		}
	}

	switch spec.Scenario {
	case "crash_immediate":
		fmt.Fprintln(os.Stderr, "simulated immediate crash")
		return 42
	}

	ws := os.Getenv("WORKBENCH_WORKSPACE")
	if ws == "" {
		fmt.Fprintln(os.Stderr, "WORKBENCH_WORKSPACE not set")
		return 3
	}
	canonicalWS, err := filepath.EvalSymlinks(ws)
	if err != nil {
		canonicalWS = ws
	}
	toolsDir := filepath.Join(resDir, "tools")
	if canonicalTools, err := filepath.EvalSymlinks(toolsDir); err == nil {
		toolsDir = canonicalTools
	}
	toolsSource := "bundle"
	if envTools := os.Getenv("WORKBENCH_TOOLS_DIR"); envTools != "" {
		toolsDir = envTools
		toolsSource = "env"
	}
	if spec.Scenario == "wrong_tools_source" {
		toolsSource = "dev-repo"
	}
	if spec.Scenario == "wrong_workspace" {
		canonicalWS = "/tmp/wrong-workspace"
	}

	stateDir := filepath.Join(canonicalWS, ".workbench")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mkdir stateDir:", err)
		return 4
	}
	auditPath := filepath.Join(stateDir, "audit.jsonl")

	if spec.Scenario == "crash_after_frontend_ready_with_orphan" {
		time.Sleep(30 * time.Millisecond)
	}

	var grandchild *exec.Cmd
	if spec.Scenario == "spawn_orphan_grandchild" || spec.Scenario == "crash_after_frontend_ready_with_orphan" {
		grandchild = exec.Command("/bin/sh", "-c", "trap '' TERM; sleep 30")
		_ = grandchild.Start()
	}

	if spec.Scenario == "ignore_sigterm" || spec.Scenario == "no_audit_ignore_sigterm" {
		signal.Ignore(syscall.SIGTERM)
	}

	if spec.Scenario == "fifo_audit" {
		if err := syscall.Mkfifo(auditPath, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "mkfifo audit:", err)
			return 5
		}
	} else if spec.Scenario != "no_audit" && spec.Scenario != "no_audit_ignore_sigterm" {
		f, err := os.OpenFile(auditPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			fmt.Fprintln(os.Stderr, "open audit:", err)
			return 5
		}
		cw := audit.NewChainWriter()
		startupErr := ""
		if spec.Scenario == "nonempty_startup_error" {
			startupErr = "simulated startup error"
		}
		startupData := map[string]any{
			"workspace":        canonicalWS,
			"workspace_source": "env",
			"startup_error":    startupErr,
			"tools_dir":        toolsDir,
			"tools_source":     toolsSource,
			"node_path":        "/usr/local/bin/node",
			"node":             "v26.0.0",
		}
		if _, err := cw.AppendEvent(f, "startup", startupData); err != nil {
			_ = f.Close()
			return 6
		}
		if spec.Scenario == "duplicate_startup" {
			_, _ = cw.AppendEvent(f, "startup", startupData)
		}
		if spec.Scenario == "crash_after_startup" {
			_ = f.Close()
			return 7
		}
		if spec.Scenario != "no_frontend_ready" {
			readyData := map[string]any{
				"workspace":        canonicalWS,
				"workspace_source": "env",
				"startup_error":    startupErr,
				"tools_dir":        toolsDir,
				"tools_source":     toolsSource,
			}
			if _, err := cw.AppendEvent(f, "frontend_ready", readyData); err != nil {
				_ = f.Close()
				return 8
			}
			if spec.Scenario == "duplicate_frontend_ready" {
				_, _ = cw.AppendEvent(f, "frontend_ready", readyData)
			}
		}
		if spec.Scenario == "missing_trailing_newline" {
			_, _ = f.WriteString(`{"ts":"2026-01-01T00:00:00Z","kind":"extra","data":{}}`)
		}
		if spec.Scenario == "corrupt_chain" {
			_, _ = f.WriteString("{\"ts\":\"2026-01-01T00:00:00Z\",\"kind\":\"tampered\",\"data\":{},\"chain_v\":1,\"chain_seq\":99,\"prev_hash\":\"sha256:0000000000000000000000000000000000000000000000000000000000000000\",\"entry_hash\":\"sha256:0000000000000000000000000000000000000000000000000000000000000000\"}\n")
		}
		_ = f.Close()
	}

	if spec.Scenario == "crash_after_frontend_ready_with_orphan" {
		return 10
	}

	if spec.Scenario == "crash_in_post_audit" {
		time.Sleep(150 * time.Millisecond)
		return 9
	}

	sigCh := make(chan os.Signal, 1)
	if spec.Scenario == "ignore_sigterm" || spec.Scenario == "no_audit_ignore_sigterm" {
		// Wait on a signal we will not send (SIGUSR1) so Go's runtime does not
		// report all-goroutines-asleep deadlock; SIGKILL terminates us cleanly.
		signal.Notify(sigCh, syscall.SIGUSR1)
	} else {
		signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	}
	<-sigCh
	if spec.Scenario == "delete_audit_on_term" {
		_ = os.Remove(auditPath)
	}
	if grandchild != nil && grandchild.Process != nil {
		_ = grandchild.Wait()
	}
	return 0
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func fakeAppWrapperScript(t *testing.T) []byte {
	t.Helper()
	exePath, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	script := fmt.Sprintf(
		"#!/bin/sh\nres_dir=$(CDPATH= cd -- \"$(dirname -- \"$0\")/../Resources\" && pwd) || exit 2\nexec %s %s\"$res_dir\" \"$@\"\n",
		shellSingleQuote(exePath),
		fakeAppResourcesFlagPrefix,
	)
	return []byte(script)
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	c, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatalf("canonicalize temp dir: %v", err)
	}
	return c
}

type tarEntrySpec struct {
	Name     string
	Typeflag byte
	Body     []byte
	Mode     int64
	Linkname string
}

func buildTGZFromEntries(t *testing.T, tgzPath string, entries []tarEntrySpec) string {
	t.Helper()
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		mode := e.Mode
		if mode == 0 {
			switch e.Typeflag {
			case tar.TypeDir:
				mode = 0o755
			case tar.TypeSymlink:
				mode = 0o777
			default:
				mode = 0o644
			}
		}
		hdr := &tar.Header{
			Name:     e.Name,
			Typeflag: e.Typeflag,
			Size:     int64(len(e.Body)),
			Mode:     mode,
			Linkname: e.Linkname,
		}
		if e.Typeflag != tar.TypeReg && e.Typeflag != tar.TypeRegA {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if len(e.Body) > 0 && (e.Typeflag == tar.TypeReg || e.Typeflag == tar.TypeRegA) {
			if _, err := tw.Write(e.Body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	if err := os.WriteFile(tgzPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func wrapFileInZip(t *testing.T, zipPath string, files map[string][]byte) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		fh := &zip.FileHeader{
			Name:   name,
			Method: zip.Store,
		}
		fh.SetMode(0o644)
		w, err := zw.CreateHeader(fh)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	if err := os.WriteFile(zipPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

type fakeFixtureOpts struct {
	Scenario        string
	EnvSnapshotPath string
	ClaudeVersion   string
	CodexVersion    string
	ClaudePinned    string
	CodexPinned     string
	ClaudeExitCode  int
	CodexExitCode   int
	ClaudeSleepSec  string
	ClaudeScript    string
	CodexScript     string
	NodeVersion     string
	DummyAppBinary  bool
}

type fakeFixture struct {
	ZipPath     string
	ZipDigest   string
	TGZPath     string
	TGZDigest   string
	RepoRoot    string
	FakeNodeBin string
}

func createFakeArtifactFixture(t *testing.T, dir string, opts fakeFixtureOpts) fakeFixture {
	t.Helper()
	if opts.Scenario == "" {
		opts.Scenario = "normal"
	}
	if opts.ClaudeVersion == "" {
		opts.ClaudeVersion = "2.1.223"
	}
	if opts.CodexVersion == "" {
		opts.CodexVersion = "0.146.1"
	}
	if opts.ClaudePinned == "" {
		opts.ClaudePinned = opts.ClaudeVersion
	}
	if opts.CodexPinned == "" {
		opts.CodexPinned = opts.CodexVersion
	}
	if opts.NodeVersion == "" {
		opts.NodeVersion = "v26.0.0"
	}

	repoRoot := filepath.Join(dir, "repo")
	if err := os.MkdirAll(filepath.Join(repoRoot, "tools", "claude-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoRoot, "tools", "codex-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	claudePkg := fmt.Sprintf(`{"private":true,"dependencies":{"@anthropic-ai/claude-code":%q}}`, opts.ClaudePinned)
	codexPkg := fmt.Sprintf(`{"private":true,"dependencies":{"@openai/codex":%q}}`, opts.CodexPinned)
	if err := os.WriteFile(filepath.Join(repoRoot, "tools", "claude-cli", "package.json"), []byte(claudePkg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoRoot, "tools", "codex-cli", "package.json"), []byte(codexPkg), 0o644); err != nil {
		t.Fatal(err)
	}

	fakeNode := filepath.Join(dir, "fake-node")
	nodeScript := fmt.Sprintf("#!/bin/sh\necho %q\n", opts.NodeVersion)
	if err := os.WriteFile(fakeNode, []byte(nodeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	behaviorBytes, err := json.Marshal(fakeBehaviorSpec{
		Scenario:        opts.Scenario,
		EnvSnapshotPath: opts.EnvSnapshotPath,
	})
	if err != nil {
		t.Fatal(err)
	}

	claudeScript := fmt.Sprintf("#!/bin/sh\n%secho '%s (Claude Code)'\nexit %d\n",
		sleepLine(opts.ClaudeSleepSec), opts.ClaudeVersion, opts.ClaudeExitCode)
	if opts.ClaudeScript != "" {
		claudeScript = opts.ClaudeScript
	}
	codexScript := fmt.Sprintf("#!/bin/sh\necho 'codex-cli %s'\nexit %d\n",
		opts.CodexVersion, opts.CodexExitCode)
	if opts.CodexScript != "" {
		codexScript = opts.CodexScript
	}

	var appBinBody []byte
	if opts.DummyAppBinary {
		appBinBody = []byte("#!/bin/sh\nexit 0\n")
	} else {
		appBinBody = fakeAppWrapperScript(t)
	}

	entries := []tarEntrySpec{
		{Name: "sdlc-workbench.app/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/MacOS/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/MacOS/sdlc-workbench", Typeflag: tar.TypeReg, Mode: 0o755, Body: appBinBody},
		{Name: "sdlc-workbench.app/Contents/Resources/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/fake-app-behavior.json", Typeflag: tar.TypeReg, Mode: 0o644, Body: behaviorBytes},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/claude-cli/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/.bin/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/@anthropic-ai/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/@anthropic-ai/claude-code/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/@anthropic-ai/claude-code/cli.sh", Typeflag: tar.TypeReg, Mode: 0o755, Body: []byte(claudeScript)},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/.bin/claude", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "../@anthropic-ai/claude-code/cli.sh"},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/codex-cli/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/.bin/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/@openai/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/@openai/codex/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/@openai/codex/codex.sh", Typeflag: tar.TypeReg, Mode: 0o755, Body: []byte(codexScript)},
		{Name: "sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/.bin/codex", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "../@openai/codex/codex.sh"},
	}

	tgzPath := filepath.Join(dir, "sdlc-workbench.app.tgz")
	tgzDigest := buildTGZFromEntries(t, tgzPath, entries)
	tgzBytes, err := os.ReadFile(tgzPath)
	if err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(dir, "wails-app-tar.zip")
	zipDigest := wrapFileInZip(t, zipPath, map[string][]byte{
		"sdlc-workbench.app.tgz": tgzBytes,
	})

	return fakeFixture{
		ZipPath:     zipPath,
		ZipDigest:   zipDigest,
		TGZPath:     tgzPath,
		TGZDigest:   tgzDigest,
		RepoRoot:    repoRoot,
		FakeNodeBin: fakeNode,
	}
}

func sleepLine(sec string) string {
	if sec == "" {
		return ""
	}
	return fmt.Sprintf("sleep %s\n", sec)
}
