package main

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
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/slam0504/sdlc-workbench/internal/audit"
	"github.com/slam0504/sdlc-workbench/internal/packsmoke"
)

type fakeAppSpec struct {
	EmitFrontendReady bool `json:"emit_frontend_ready"`
}

const fakeAppResourcesFlagPrefix = "--packsmoke-fake-resources="

func TestMain(m *testing.M) {
	if resDir, ok := fakeAppResourcesDirFromArgs(os.Args[1:]); ok {
		os.Exit(runFakePackagedApp(resDir))
	}
	if filepath.Base(os.Args[0]) == "sdlc-workbench" {
		os.Exit(runFakePackagedApp(""))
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

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func runFakePackagedApp(resDir string) int {
	if resDir == "" {
		exe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, "executable:", err)
			return 2
		}
		resDir = filepath.Clean(filepath.Join(filepath.Dir(exe), "..", "Resources"))
	}
	rawSpec, err := os.ReadFile(filepath.Join(resDir, "fake-app-spec.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "read spec:", err)
		return 2
	}
	var spec fakeAppSpec
	if err := json.Unmarshal(rawSpec, &spec); err != nil {
		fmt.Fprintln(os.Stderr, "decode spec:", err)
		return 2
	}

	ws := os.Getenv("WORKBENCH_WORKSPACE")
	if ws == "" {
		fmt.Fprintln(os.Stderr, "WORKBENCH_WORKSPACE missing")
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

	stateDir := filepath.Join(canonicalWS, ".workbench")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "mkdir stateDir:", err)
		return 4
	}
	f, err := os.OpenFile(filepath.Join(stateDir, "audit.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open audit:", err)
		return 5
	}

	cw := audit.NewChainWriter()
	writeEvent := func(kind string) error {
		_, werr := cw.AppendEvent(f, kind, map[string]any{
			"workspace":        canonicalWS,
			"workspace_source": "env",
			"startup_error":    "",
			"tools_dir":        toolsDir,
			"tools_source":     "bundle",
		})
		return werr
	}

	if err := writeEvent("startup"); err != nil {
		_ = f.Close()
		return 6
	}
	if spec.EmitFrontendReady {
		if err := writeEvent("frontend_ready"); err != nil {
			_ = f.Close()
			return 6
		}
	}
	_ = f.Sync()
	_ = f.Close()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	<-sigCh
	return 0
}

type cliFixture struct {
	ZipPath   string
	ZipDigest string
	TGZPath   string
	RepoRoot  string
}

func buildCLIFixture(t *testing.T, emitFrontendReady bool) cliFixture {
	t.Helper()
	dir := t.TempDir()
	canonicalDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}

	repoRoot := filepath.Join(canonicalDir, "repo")
	if err := os.MkdirAll(filepath.Join(repoRoot, "tools", "claude-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoRoot, "tools", "codex-cli"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(repoRoot, "tools", "claude-cli", "package.json"),
		[]byte(`{"private":true,"dependencies":{"@anthropic-ai/claude-code":"2.1.223"}}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(repoRoot, "tools", "codex-cli", "package.json"),
		[]byte(`{"private":true,"dependencies":{"@openai/codex":"0.146.1"}}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	exePath, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapperScript := []byte(fmt.Sprintf(
		"#!/bin/sh\nres_dir=$(CDPATH= cd -- \"$(dirname -- \"$0\")/../Resources\" && pwd) || exit 2\nexec %s %s\"$res_dir\" \"$@\"\n",
		shellSingleQuote(exePath),
		fakeAppResourcesFlagPrefix,
	))
	specBytes, err := json.Marshal(fakeAppSpec{EmitFrontendReady: emitFrontendReady})
	if err != nil {
		t.Fatal(err)
	}

	var tgzBuf bytes.Buffer
	gz := gzip.NewWriter(&tgzBuf)
	tw := tar.NewWriter(gz)

	addDir := func(name string) {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Typeflag: tar.TypeDir,
			Mode:     0o755,
		}); err != nil {
			t.Fatal(err)
		}
	}
	addFile := func(name string, mode int64, body []byte) {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     mode,
			Size:     int64(len(body)),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	addSymlink := func(name, target string) {
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Typeflag: tar.TypeSymlink,
			Mode:     0o777,
			Linkname: target,
		}); err != nil {
			t.Fatal(err)
		}
	}

	addDir("sdlc-workbench.app/")
	addDir("sdlc-workbench.app/Contents/")
	addDir("sdlc-workbench.app/Contents/MacOS/")
	addFile("sdlc-workbench.app/Contents/MacOS/sdlc-workbench", 0o755, wrapperScript)
	addDir("sdlc-workbench.app/Contents/Resources/")
	addFile("sdlc-workbench.app/Contents/Resources/fake-app-spec.json", 0o644, specBytes)
	addDir("sdlc-workbench.app/Contents/Resources/tools/")
	addDir("sdlc-workbench.app/Contents/Resources/tools/claude-cli/")
	addDir("sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/")
	addDir("sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/.bin/")
	addDir("sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/@anthropic-ai/")
	addDir("sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/@anthropic-ai/claude-code/")
	addFile("sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/@anthropic-ai/claude-code/cli.sh", 0o755, []byte("#!/bin/sh\necho '2.1.223 (Claude Code)'\n"))
	addSymlink("sdlc-workbench.app/Contents/Resources/tools/claude-cli/node_modules/.bin/claude", "../@anthropic-ai/claude-code/cli.sh")
	addDir("sdlc-workbench.app/Contents/Resources/tools/codex-cli/")
	addDir("sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/")
	addDir("sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/.bin/")
	addDir("sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/@openai/")
	addDir("sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/@openai/codex/")
	addFile("sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/@openai/codex/codex.sh", 0o755, []byte("#!/bin/sh\necho 'codex-cli 0.146.1'\n"))
	addSymlink("sdlc-workbench.app/Contents/Resources/tools/codex-cli/node_modules/.bin/codex", "../@openai/codex/codex.sh")

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	tgzPath := filepath.Join(canonicalDir, "sdlc-workbench.app.tgz")
	if err := os.WriteFile(tgzPath, tgzBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	zipPath := filepath.Join(canonicalDir, "wails-app-tar.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("sdlc-workbench.app.tgz")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(tgzBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}

	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(zipBytes)

	return cliFixture{
		ZipPath:   zipPath,
		ZipDigest: "sha256:" + hex.EncodeToString(sum[:]),
		TGZPath:   tgzPath,
		RepoRoot:  repoRoot,
	}
}

func TestRunCLIMissingRequiredFlags(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "no_artifact_flag",
			args: []string{"--out-dir", t.TempDir()},
			want: "missing required flag",
		},
		{
			name: "mutually_exclusive_artifact_flags",
			args: []string{"--artifact-zip", "/tmp/a.zip", "--artifact-tgz", "/tmp/a.tgz"},
			want: "mutually exclusive",
		},
		{
			name: "unexpected_positional_arg",
			args: []string{"--artifact-zip", "/tmp/a.zip", "extra"},
			want: "unexpected positional arguments",
		},
		{
			name: "unknown_flag",
			args: []string{"--definitely-unknown-flag"},
			want: "flag provided but not defined",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			rc := runCLI(tc.args, nil, &out, &errBuf)
			if rc == 0 {
				t.Fatalf("expected non-zero exit code for %s, got 0 (stdout=%q stderr=%q)", tc.name, out.String(), errBuf.String())
			}
			if !strings.Contains(errBuf.String(), tc.want) {
				t.Fatalf("expected stderr to contain %q, got %q", tc.want, errBuf.String())
			}
		})
	}
}

func TestRunCLINativeGateBlocksWithoutDoubleOptIn(t *testing.T) {
	fix := buildCLIFixture(t, true)

	cases := []struct {
		name        string
		allowNative bool
		env         map[string]string
	}{
		{
			name:        "neither_flag_nor_env",
			allowNative: false,
			env:         map[string]string{},
		},
		{
			name:        "flag_only",
			allowNative: true,
			env:         map[string]string{},
		},
		{
			name:        "env_only",
			allowNative: false,
			env:         map[string]string{"B3B_ALLOW_NATIVE": "1"},
		},
		{
			name:        "env_wrong_value",
			allowNative: true,
			env:         map[string]string{"B3B_ALLOW_NATIVE": "true"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outDir := filepath.Join(t.TempDir(), "evidence")
			args := []string{
				"--artifact-zip", fix.ZipPath,
				"--run-id", "1001",
				"--head-sha", "abc123",
				"--artifact-id", "2002",
				"--artifact-name", "wails-app-tar",
				"--api-digest", fix.ZipDigest,
				"--expected-run-id", "1001",
				"--expected-head-sha", "abc123",
				"--expected-artifact-id", "2002",
				"--expected-artifact-name", "wails-app-tar",
				"--repo-root", fix.RepoRoot,
				"--out-dir", outDir,
				"--total-timeout", "10s",
				"--teardown-reserve", "2s",
			}
			if tc.allowNative {
				args = append(args, "--allow-native")
			}

			var out, errBuf bytes.Buffer
			rc := runCLI(args, tc.env, &out, &errBuf)
			if rc == 0 {
				t.Fatalf("expected non-zero exit code when native gate is blocked, got 0")
			}
			if !strings.Contains(out.String(), "overall=FAIL") {
				t.Fatalf("expected overall=FAIL in stdout, got %q", out.String())
			}
			if !strings.Contains(errBuf.String(), "native gate blocked") {
				t.Fatalf("expected native gate error in stderr, got %q", errBuf.String())
			}
			if _, err := os.Stat(filepath.Join(outDir, "result.json")); err != nil {
				t.Fatalf("expected result.json to be written on native gate failure: %v", err)
			}
		})
	}
}

func TestRunCLIZipProvenanceMismatchFailsClosed(t *testing.T) {
	fix := buildCLIFixture(t, true)

	cases := []struct {
		name        string
		expectedRun string
		expectedSHA string
		apiDigest   string
		wantErr     string
	}{
		{
			name:        "run_id_mismatch",
			expectedRun: "9999",
			expectedSHA: "abc123",
			apiDigest:   fix.ZipDigest,
			wantErr:     "run_id",
		},
		{
			name:        "head_sha_mismatch",
			expectedRun: "1001",
			expectedSHA: "deadbeef",
			apiDigest:   fix.ZipDigest,
			wantErr:     "head_sha",
		},
		{
			name:        "digest_mismatch",
			expectedRun: "1001",
			expectedSHA: "abc123",
			apiDigest:   "sha256:" + strings.Repeat("0", 64),
			wantErr:     "mismatch",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outDir := filepath.Join(t.TempDir(), "evidence")
			args := []string{
				"--allow-native",
				"--artifact-zip", fix.ZipPath,
				"--run-id", "1001",
				"--head-sha", "abc123",
				"--artifact-id", "2002",
				"--artifact-name", "wails-app-tar",
				"--api-digest", tc.apiDigest,
				"--expected-run-id", tc.expectedRun,
				"--expected-head-sha", tc.expectedSHA,
				"--expected-artifact-id", "2002",
				"--expected-artifact-name", "wails-app-tar",
				"--repo-root", fix.RepoRoot,
				"--out-dir", outDir,
				"--total-timeout", "10s",
				"--teardown-reserve", "2s",
			}

			var out, errBuf bytes.Buffer
			rc := runCLI(args, map[string]string{"B3B_ALLOW_NATIVE": "1"}, &out, &errBuf)
			if rc == 0 {
				t.Fatalf("expected non-zero exit code for %s", tc.name)
			}
			if !strings.Contains(out.String(), "overall=FAIL") {
				t.Fatalf("expected overall=FAIL in stdout, got %q", out.String())
			}
			if !strings.Contains(errBuf.String(), tc.wantErr) {
				t.Fatalf("expected %q in stderr, got %q", tc.wantErr, errBuf.String())
			}
		})
	}
}

func TestRunCLIFixtureEndToEndPassAndRequireFrontendReadyFlag(t *testing.T) {
	t.Run("full_pass_with_frontend_ready", func(t *testing.T) {
		fix := buildCLIFixture(t, true)
		outDir := filepath.Join(t.TempDir(), "evidence")
		args := []string{
			"--allow-native",
			"--artifact-zip", fix.ZipPath,
			"--run-id", "1001",
			"--attempt", "1",
			"--head-sha", "abc123",
			"--artifact-id", "2002",
			"--artifact-name", "wails-app-tar",
			"--api-digest", fix.ZipDigest,
			"--expected-run-id", "1001",
			"--expected-head-sha", "abc123",
			"--expected-artifact-id", "2002",
			"--expected-artifact-name", "wails-app-tar",
			"--repo-root", fix.RepoRoot,
			"--out-dir", outDir,
			"--total-timeout", "20s",
			"--teardown-reserve", "2500ms",
			"--finalize-reserve", "500ms",
			"--identity-window", "80ms",
			"--audit-timeout", "10s",
			"--post-audit-window", "80ms",
		}

		var out, errBuf bytes.Buffer
		rc := runCLI(args, map[string]string{"B3B_ALLOW_NATIVE": "1"}, &out, &errBuf)
		if rc != 0 {
			t.Fatalf("expected exit code 0, got %d\nstdout:\n%s\nstderr:\n%s", rc, out.String(), errBuf.String())
		}
		if errBuf.Len() != 0 {
			t.Fatalf("expected empty stderr on pass, got %q", errBuf.String())
		}

		stdoutStr := out.String()
		for _, want := range []string{
			"overall=PASS exit_code=0",
			"result_json=" + filepath.Join(outDir, "result.json"),
			"step=artifact_verify status=PASS",
			"step=safe_extract status=PASS",
			"step=native_gate status=PASS",
			"step=bundle_cli status=PASS",
			"step=app_launch status=PASS",
			"step=audit_checkpoint status=PASS",
			"step=teardown status=PASS",
		} {
			if !strings.Contains(stdoutStr, want) {
				t.Fatalf("stdout missing %q:\n%s", want, stdoutStr)
			}
		}

		raw, err := os.ReadFile(filepath.Join(outDir, "result.json"))
		if err != nil {
			t.Fatalf("read result.json: %v", err)
		}
		var res packsmoke.Result
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatalf("unmarshal result.json: %v", err)
		}
		if res.Overall != packsmoke.OverallPass || res.ExitCode != 0 {
			t.Fatalf("unexpected result.json verdict: overall=%s exit_code=%d", res.Overall, res.ExitCode)
		}
	})

	t.Run("missing_frontend_ready_fails_by_default_and_passes_when_disabled", func(t *testing.T) {
		fix := buildCLIFixture(t, false)
		baseArgs := []string{
			"--allow-native",
			"--artifact-tgz", fix.TGZPath,
			"--repo-root", fix.RepoRoot,
			"--total-timeout", "20s",
			"--teardown-reserve", "2s",
			"--identity-window", "50ms",
			"--audit-timeout", "2s",
			"--post-audit-window", "50ms",
		}

		var outFail, errFail bytes.Buffer
		rcFail := runCLI(append(append([]string{}, baseArgs...), "--out-dir", filepath.Join(t.TempDir(), "fail")), map[string]string{"B3B_ALLOW_NATIVE": "1"}, &outFail, &errFail)
		if rcFail == 0 {
			t.Fatalf("expected failure when frontend_ready is required by default, got 0")
		}
		if !strings.Contains(outFail.String(), "overall=FAIL") {
			t.Fatalf("expected overall=FAIL, got %q", outFail.String())
		}

		var outPass, errPass bytes.Buffer
		rcPass := runCLI(append(append([]string{}, baseArgs...), "--require-frontend-ready=false", "--out-dir", filepath.Join(t.TempDir(), "pass")), map[string]string{"B3B_ALLOW_NATIVE": "1"}, &outPass, &errPass)
		if rcPass != 0 {
			t.Fatalf("expected pass with --require-frontend-ready=false, got rc=%d stdout=%q stderr=%q", rcPass, outPass.String(), errPass.String())
		}
	})
}
