package packsmoke

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/proc"
)

const maxProbeOutputBytes = 64 * 1024

var exactSemverRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$`)

// CLIProbeOptions configures bounded bundle CLI probing.
type CLIProbeOptions struct {
	NodePath  string
	TermGrace time.Duration
	EnvLookup func(string) string
}

// ReadCLIPins dynamically reads the pinned CLI versions from
// tools/claude-cli/package.json and tools/codex-cli/package.json under repoRoot.
func ReadCLIPins(repoRoot string) (CLIPins, error) {
	if strings.TrimSpace(repoRoot) == "" {
		repoRoot = "."
	}
	claudeVer, err := readPackageDependencyVersion(
		filepath.Join(repoRoot, "tools", "claude-cli", "package.json"),
		"@anthropic-ai/claude-code",
	)
	if err != nil {
		return CLIPins{}, err
	}
	codexVer, err := readPackageDependencyVersion(
		filepath.Join(repoRoot, "tools", "codex-cli", "package.json"),
		"@openai/codex",
	)
	if err != nil {
		return CLIPins{}, err
	}
	pins := CLIPins{
		ClaudeVersion: claudeVer,
		CodexVersion:  codexVer,
	}
	return pins, nil
}

func readPackageDependencyVersion(pkgPath, depName string) (string, error) {
	raw, err := os.ReadFile(pkgPath)
	if err != nil {
		return "", fmt.Errorf("read %q: %w", pkgPath, err)
	}
	var pkg struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return "", fmt.Errorf("parse %q: %w", pkgPath, err)
	}
	ver := strings.TrimSpace(pkg.Dependencies[depName])
	if ver == "" {
		return "", fmt.Errorf("%q missing dependency %q", pkgPath, depName)
	}
	if !exactSemverRe.MatchString(ver) {
		return "", fmt.Errorf("%q dependency %q has invalid version %q", pkgPath, depName, ver)
	}
	return ver, nil
}

// VerifyBundledCLIs verifies that claude and codex CLIs exist inside
// toolsDir, resolve via EvalSymlinks to regular executable files strictly inside
// canonical toolsDir, respond to --version with rc=0 matching pins, and
// records the discovered node path and version.
func VerifyBundledCLIs(ctx context.Context, toolsDir string, pins CLIPins, opts CLIProbeOptions) (*CLIReport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(toolsDir) == "" {
		return nil, errors.New("tools directory is required")
	}
	absTools, err := filepath.Abs(toolsDir)
	if err != nil {
		return nil, fmt.Errorf("resolve tools dir %q: %w", toolsDir, err)
	}
	canonicalTools, err := filepath.EvalSymlinks(absTools)
	if err != nil {
		return nil, fmt.Errorf("canonicalize tools dir %q: %w", absTools, err)
	}
	st, err := os.Stat(canonicalTools)
	if err != nil || !st.IsDir() {
		return nil, fmt.Errorf("tools dir %q is not a directory", canonicalTools)
	}

	termGrace := opts.TermGrace
	if termGrace <= 0 {
		termGrace = time.Second
	}
	envLookup := opts.EnvLookup
	if envLookup == nil {
		envLookup = os.Getenv
	}

	nodePath, nodeVer, nodeErr := probeNodeRuntime(ctx, opts.NodePath, termGrace)
	if nodeErr != nil {
		rep := &CLIReport{
			ToolsDir:    canonicalTools,
			NodePath:    nodePath,
			NodeVersion: nodeVer,
		}
		return rep, nodeErr
	}
	probeEnv := sanitizedProbeEnv(nodePath, envLookup)

	claudeDetail, err := probeBundledCLI(
		ctx,
		"claude",
		filepath.Join(canonicalTools, "claude-cli", "node_modules", ".bin", "claude"),
		canonicalTools,
		pins.ClaudeVersion,
		probeEnv,
		termGrace,
	)
	if err != nil {
		rep := &CLIReport{
			ToolsDir:    canonicalTools,
			NodePath:    nodePath,
			NodeVersion: nodeVer,
			Claude:      claudeDetail,
		}
		return rep, err
	}

	codexDetail, err := probeBundledCLI(
		ctx,
		"codex",
		filepath.Join(canonicalTools, "codex-cli", "node_modules", ".bin", "codex"),
		canonicalTools,
		pins.CodexVersion,
		probeEnv,
		termGrace,
	)
	if err != nil {
		rep := &CLIReport{
			ToolsDir:    canonicalTools,
			NodePath:    nodePath,
			NodeVersion: nodeVer,
			Claude:      claudeDetail,
			Codex:       codexDetail,
		}
		return rep, err
	}

	rep := &CLIReport{
		ToolsDir:    canonicalTools,
		NodePath:    nodePath,
		NodeVersion: nodeVer,
		Claude:      claudeDetail,
		Codex:       codexDetail,
	}
	return rep, nil
}

var (
	runNodeProbeMu sync.RWMutex
	runNodeProbeFn = runBoundedProbe
)

func runNodeProbe(ctx context.Context, cfg proc.Config, maxStdoutBytes int) ([]byte, proc.Exit, error) {
	runNodeProbeMu.RLock()
	fn := runNodeProbeFn
	runNodeProbeMu.RUnlock()
	return fn(ctx, cfg, maxStdoutBytes)
}

func probeNodeRuntime(ctx context.Context, override string, termGrace time.Duration) (string, string, error) {
	nodePath := strings.TrimSpace(override)
	if nodePath == "" {
		if p, err := exec.LookPath("node"); err == nil {
			nodePath = p
		} else {
			for _, cand := range []string{"/usr/local/bin/node", "/opt/homebrew/bin/node"} {
				if st, serr := os.Stat(cand); serr == nil && !st.IsDir() && st.Mode().Perm()&0o111 != 0 {
					nodePath = cand
					break
				}
			}
		}
	}
	if nodePath == "" {
		return "", "missing", nil
	}
	out, ex, err := runNodeProbe(ctx, proc.Config{
		Binary:    nodePath,
		Args:      []string{"--version"},
		TermGrace: termGrace,
	}, maxProbeOutputBytes)
	if ex.CleanupIncomplete {
		if err != nil {
			return nodePath, "", fmt.Errorf("node --version probe cleanup incomplete (%w): %v", proc.ErrCleanupIncomplete, err)
		}
		return nodePath, "", fmt.Errorf("node --version probe cleanup incomplete: %w", proc.ErrCleanupIncomplete)
	}
	if err != nil {
		return nodePath, "", fmt.Errorf("node --version probe failed: %w", err)
	}
	if ex.Code != 0 {
		return nodePath, fmt.Sprintf("error: exit=%d", ex.Code), nil
	}
	ver := strings.TrimSpace(string(out))
	if ver == "" {
		return nodePath, "error: empty output", nil
	}
	return nodePath, ver, nil
}

func sanitizedProbeEnv(nodePath string, envLookup func(string) string) []string {
	env := []string{
		"WORKBENCH_TOOLS_DIR=",
		"WORKBENCH_WORKSPACE=",
		"WORKBENCH_MCP_COMMAND_OVERRIDE=",
		"WORKBENCH_E2E_START_HIDDEN=",
	}
	if nodePath != "" {
		pathVal := envLookup("PATH")
		nodeDir := filepath.Dir(nodePath)
		if pathVal != "" {
			env = append(env, "PATH="+nodeDir+string(os.PathListSeparator)+pathVal)
		} else {
			env = append(env, "PATH="+nodeDir)
		}
	}
	return env
}

func probeBundledCLI(
	ctx context.Context,
	name string,
	entryPath string,
	canonicalTools string,
	pinnedVersion string,
	probeEnv []string,
	termGrace time.Duration,
) (CLIProbeDetail, error) {
	detail := CLIProbeDetail{
		Name:          name,
		EntryPath:     entryPath,
		PinnedVersion: pinnedVersion,
		ExitCode:      -1,
	}

	if _, err := os.Lstat(entryPath); err != nil {
		return detail, fmt.Errorf("cli %s missing at %q: %w", name, entryPath, err)
	}

	canonicalBin, err := filepath.EvalSymlinks(entryPath)
	if err != nil {
		return detail, fmt.Errorf("cli %s resolve symlink %q: %w", name, entryPath, err)
	}
	detail.CanonicalPath = canonicalBin

	if !isPathWithinOrEqual(canonicalTools, canonicalBin) || canonicalBin == canonicalTools {
		return detail, fmt.Errorf("cli %s canonical path %q escapes %q", name, canonicalBin, canonicalTools)
	}

	info, err := os.Stat(canonicalBin)
	if err != nil {
		return detail, fmt.Errorf("cli %s stat %q: %w", name, canonicalBin, err)
	}
	if !info.Mode().IsRegular() {
		return detail, fmt.Errorf("cli %s target %q is not a regular file", name, canonicalBin)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return detail, fmt.Errorf("cli %s target %q is not executable", name, canonicalBin)
	}

	out, ex, err := runBoundedProbe(ctx, proc.Config{
		Binary:    canonicalBin,
		Args:      []string{"--version"},
		Dir:       canonicalTools,
		Env:       probeEnv,
		TermGrace: termGrace,
	}, maxProbeOutputBytes)
	detail.ExitCode = ex.Code
	detail.CleanupIncomplete = ex.CleanupIncomplete
	detail.RawOutput = strings.TrimSpace(string(out))

	if err != nil {
		return detail, fmt.Errorf("cli %s --version probe failed: %w", name, err)
	}
	if ex.CleanupIncomplete {
		return detail, fmt.Errorf("cli %s --version probe cleanup incomplete", name)
	}
	if ex.Code != 0 {
		return detail, fmt.Errorf("cli %s --version exited with rc=%d (stderr=%q)", name, ex.Code, ex.StderrTail)
	}

	actual, parseErr := parseCLIVersion(name, detail.RawOutput)
	if parseErr != nil {
		return detail, parseErr
	}
	detail.ActualVersion = actual
	if actual != pinnedVersion {
		return detail, fmt.Errorf("cli %s version %q != pinned %q", name, actual, pinnedVersion)
	}
	return detail, nil
}

func runBoundedProbe(ctx context.Context, cfg proc.Config, maxStdoutBytes int) ([]byte, proc.Exit, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, proc.Exit{Code: -1}, err
	}
	grace := cfg.TermGrace
	if grace <= 0 {
		grace = time.Second
		cfg.TermGrace = grace
	}
	if maxStdoutBytes <= 0 {
		maxStdoutBytes = maxProbeOutputBytes
	}

	childCtx := ctx
	var childCancel context.CancelFunc
	if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
		overhead := grace + procGroupCleanupOverhead
		rem := time.Until(deadline)
		if rem <= overhead {
			return nil, proc.Exit{Code: -1}, fmt.Errorf(
				"insufficient remaining deadline (%s) for probe termination and cleanup (%s)",
				rem.Round(time.Millisecond),
				overhead,
			)
		}
		childCtx, childCancel = context.WithDeadline(ctx, deadline.Add(-overhead))
	} else {
		childCtx, childCancel = context.WithCancel(ctx)
	}
	defer childCancel()

	p, err := proc.Start(childCtx, cfg)
	if err != nil {
		return nil, proc.Exit{Code: -1}, err
	}
	_ = p.Stdin.Close()

	type stdoutResult struct {
		data      []byte
		truncated bool
		err       error
	}
	outCh := make(chan stdoutResult, 1)
	go func() {
		data, truncated, rerr := readBoundedAndDrain(p.Stdout, maxStdoutBytes, childCancel)
		outCh <- stdoutResult{data: data, truncated: truncated, err: rerr}
	}()

	var (
		canceledErr error
		termErr     error
	)
	select {
	case <-p.Done():
	case <-ctx.Done():
		canceledErr = ctx.Err()
		childCancel()
		if terr := p.Terminate(); terr != nil && !errors.Is(terr, syscall.ESRCH) {
			termErr = terr
		}
		<-p.Done()
	}

	ex := p.Wait()
	outRes := <-outCh

	if ex.CleanupIncomplete {
		if canceledErr != nil {
			return outRes.data, ex, fmt.Errorf("probe canceled (%w) with %w", canceledErr, proc.ErrCleanupIncomplete)
		}
		return outRes.data, ex, fmt.Errorf("probe %w", proc.ErrCleanupIncomplete)
	}
	if termErr != nil {
		if canceledErr != nil {
			return outRes.data, ex, fmt.Errorf("probe canceled (%w) and terminate failed: %v", canceledErr, termErr)
		}
		return outRes.data, ex, fmt.Errorf("probe terminate failed: %w", termErr)
	}
	if canceledErr != nil {
		return outRes.data, ex, fmt.Errorf("probe exceeded deadline or canceled: %w", canceledErr)
	}

	if outRes.truncated {
		return outRes.data, ex, fmt.Errorf("probe stdout exceeded max %d bytes", maxStdoutBytes)
	}
	if p.CanceledByContext() {
		if cerr := childCtx.Err(); cerr != nil {
			return outRes.data, ex, cerr
		}
		return outRes.data, ex, context.DeadlineExceeded
	}
	if outRes.err != nil {
		return outRes.data, ex, outRes.err
	}
	return outRes.data, ex, nil
}

func readBoundedAndDrain(r io.Reader, maxBytes int, onOverflow context.CancelFunc) ([]byte, bool, error) {
	buf := make([]byte, 0, 1024)
	tmp := make([]byte, 4096)
	truncated := false
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			if !truncated {
				rem := maxBytes - len(buf)
				if n <= rem {
					buf = append(buf, tmp[:n]...)
				} else {
					if rem > 0 {
						buf = append(buf, tmp[:rem]...)
					}
					truncated = true
					if onOverflow != nil {
						onOverflow()
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, truncated, nil
			}
			return buf, truncated, err
		}
	}
}

func parseCLIVersion(name, rawOutput string) (string, error) {
	if rawOutput == "" {
		return "", fmt.Errorf("cli %s --version produced empty output", name)
	}
	if strings.ContainsAny(rawOutput, "\r\n") {
		return "", fmt.Errorf("cli %s --version output %q must be single-line", name, rawOutput)
	}
	fields := strings.Fields(rawOutput)
	var token string
	switch name {
	case "claude":
		switch {
		case len(fields) == 1:
			token = fields[0]
		case len(fields) == 3 && fields[1] == "(Claude" && fields[2] == "Code)":
			token = fields[0]
		default:
			return "", fmt.Errorf("cli %s --version output %q has unexpected format", name, rawOutput)
		}
	case "codex":
		switch {
		case len(fields) == 1:
			token = fields[0]
		case len(fields) == 2 && fields[0] == "codex-cli":
			token = fields[1]
		default:
			return "", fmt.Errorf("cli %s --version output %q has unexpected format", name, rawOutput)
		}
	default:
		if len(fields) != 1 {
			return "", fmt.Errorf("cli %s --version output %q has unexpected format", name, rawOutput)
		}
		token = fields[0]
	}
	if !exactSemverRe.MatchString(token) {
		return "", fmt.Errorf("cli %s --version token %q is not an exact semver", name, token)
	}
	return token, nil
}
