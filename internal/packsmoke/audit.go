package packsmoke

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/slam0504/sdlc-workbench/internal/audit"
)

const defaultMaxAuditBytes int64 = 16 * 1024 * 1024

var (
	errAuditNonRegularFile = errors.New("audit path is not a regular file")
	errAuditTooLarge       = errors.New("audit file exceeds maximum size")
)

// AuditVerifyOptions configures fail-closed audit.jsonl verification.
type AuditVerifyOptions struct {
	ExpectedWorkspace    string
	ExpectedToolsDir     string
	RequireFrontendReady bool
	MaxBytes             int64
}

// VerifyAuditFile verifies audit.jsonl completeness, trailing newline, strict
// JSONL syntax, internal/audit SHA-256 hash-chain integrity, and exact
// startup / frontend_ready checkpoint invariants.
func VerifyAuditFile(auditPath string, opts AuditVerifyOptions) (*AuditReport, error) {
	rep, _, err := VerifyAuditFileContext(context.Background(), auditPath, opts)
	return rep, err
}

// VerifyAuditFileContext verifies audit.jsonl under ctx with regular-file,
// non-blocking open, bounded read size, full D2a hash-chain protection (no
// legacy lines), and exact checkpoint invariants, returning both the parsed
// report and the exact verified raw bytes.
func VerifyAuditFileContext(ctx context.Context, auditPath string, opts AuditVerifyOptions) (*AuditReport, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxAuditBytes
	}

	raw, err := readRegularFileBounded(ctx, auditPath, maxBytes)
	if err != nil {
		return nil, nil, err
	}
	if len(raw) == 0 {
		return nil, nil, fmt.Errorf("audit file %q is empty", auditPath)
	}
	if raw[len(raw)-1] != '\n' {
		return nil, nil, fmt.Errorf("audit file %q is missing trailing newline", auditPath)
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	vres, err := audit.VerifyReader(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("verify audit hash chain: %w", err)
	}
	if !vres.Valid || vres.TotalLines == 0 || vres.LegacyLines != 0 || vres.ChainedLines == 0 || vres.ChainedLines != vres.TotalLines {
		return nil, nil, fmt.Errorf(
			"audit hash chain must protect all records (valid=%v total=%d legacy=%d chained=%d)",
			vres.Valid, vres.TotalLines, vres.LegacyLines, vres.ChainedLines,
		)
	}

	var startups []AuditCheckpointData
	var readies []AuditCheckpointData

	lines := bytes.Split(bytes.TrimSuffix(raw, []byte("\n")), []byte("\n"))
	for i, line := range lines {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		lineNum := i + 1
		var env struct {
			Kind string          `json:"kind"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(line, &env); err != nil {
			return nil, nil, fmt.Errorf("audit line %d: decode envelope: %w", lineNum, err)
		}
		switch env.Kind {
		case "startup":
			cp, err := parseCheckpointData(lineNum, "startup", env.Data)
			if err != nil {
				return nil, nil, err
			}
			startups = append(startups, cp)
		case "frontend_ready":
			cp, err := parseCheckpointData(lineNum, "frontend_ready", env.Data)
			if err != nil {
				return nil, nil, err
			}
			readies = append(readies, cp)
		}
	}

	if len(startups) != 1 {
		return nil, nil, fmt.Errorf("expected exactly 1 startup audit record, got %d", len(startups))
	}
	startup := startups[0]
	if err := verifyStartupCheckpoint(startup, opts.ExpectedWorkspace, opts.ExpectedToolsDir); err != nil {
		return nil, nil, err
	}

	if opts.RequireFrontendReady {
		if len(readies) != 1 {
			return nil, nil, fmt.Errorf("expected exactly 1 frontend_ready audit record, got %d", len(readies))
		}
	} else if len(readies) > 1 {
		return nil, nil, fmt.Errorf("expected at most 1 frontend_ready audit record, got %d", len(readies))
	}

	var readyPtr *AuditCheckpointData
	if len(readies) == 1 {
		ready := readies[0]
		if err := verifyFrontendReadyCheckpoint(ready, startup); err != nil {
			return nil, nil, err
		}
		readyPtr = &ready
	}

	rep := &AuditReport{
		Path:               auditPath,
		TotalLines:         vres.TotalLines,
		ChainedLines:       vres.ChainedLines,
		LegacyLines:        vres.LegacyLines,
		StartupCount:       len(startups),
		FrontendReadyCount: len(readies),
		Startup:            &startup,
		FrontendReady:      readyPtr,
	}
	return rep, raw, nil
}

func readRegularFileBounded(ctx context.Context, filePath string, maxBytes int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	linfo, err := os.Lstat(filePath)
	if err != nil {
		return nil, fmt.Errorf("lstat audit file %q: %w", filePath, err)
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %q (mode=%s)", errAuditNonRegularFile, filePath, linfo.Mode())
	}
	if linfo.Size() > maxBytes {
		return nil, fmt.Errorf("%w: %q (%d > %d bytes)", errAuditTooLarge, filePath, linfo.Size(), maxBytes)
	}

	f, err := os.OpenFile(filePath, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, fmt.Errorf("%w: open %q: %v", errAuditNonRegularFile, filePath, err)
		}
		return nil, fmt.Errorf("open audit file %q: %w", filePath, err)
	}
	defer f.Close()

	finfo, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat audit file %q: %w", filePath, err)
	}
	if !finfo.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %q (mode=%s)", errAuditNonRegularFile, filePath, finfo.Mode())
	}
	if !os.SameFile(linfo, finfo) {
		return nil, fmt.Errorf("audit file %q changed concurrently during open", filePath)
	}

	lr := io.LimitReader(f, maxBytes+1)
	var buf bytes.Buffer
	chunk := make([]byte, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, rerr := lr.Read(chunk)
		if n > 0 {
			buf.Write(chunk[:n])
			if int64(buf.Len()) > maxBytes {
				return nil, fmt.Errorf("%w: %q (> %d bytes)", errAuditTooLarge, filePath, maxBytes)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, fmt.Errorf("read audit file %q: %w", filePath, rerr)
		}
	}
	return buf.Bytes(), nil
}

func parseCheckpointData(lineNum int, kind string, raw json.RawMessage) (AuditCheckpointData, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return AuditCheckpointData{}, fmt.Errorf("audit line %d (%s): missing data object", lineNum, kind)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return AuditCheckpointData{}, fmt.Errorf("audit line %d (%s): data must be a JSON object", lineNum, kind)
	}

	ws, err := requireStringField(m, "workspace", lineNum, kind)
	if err != nil {
		return AuditCheckpointData{}, err
	}
	wsSrc, err := requireStringField(m, "workspace_source", lineNum, kind)
	if err != nil {
		return AuditCheckpointData{}, err
	}
	startupErr, err := requireStringField(m, "startup_error", lineNum, kind)
	if err != nil {
		return AuditCheckpointData{}, err
	}
	toolsDir, err := requireStringField(m, "tools_dir", lineNum, kind)
	if err != nil {
		return AuditCheckpointData{}, err
	}
	toolsSrc, err := requireStringField(m, "tools_source", lineNum, kind)
	if err != nil {
		return AuditCheckpointData{}, err
	}

	nodePath, _ := m["node_path"].(string)
	nodeVer, _ := m["node"].(string)

	out := AuditCheckpointData{
		Workspace:       ws,
		WorkspaceSource: wsSrc,
		StartupError:    startupErr,
		ToolsDir:        toolsDir,
		ToolsSource:     toolsSrc,
		NodePath:        nodePath,
		Node:            nodeVer,
	}
	return out, nil
}

func requireStringField(m map[string]any, key string, lineNum int, kind string) (string, error) {
	v, ok := m[key]
	if !ok {
		return "", fmt.Errorf("audit line %d (%s): missing field %q", lineNum, kind, key)
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("audit line %d (%s): field %q must be string", lineNum, kind, key)
	}
	return s, nil
}

func verifyStartupCheckpoint(st AuditCheckpointData, expectedWorkspace, expectedToolsDir string) error {
	if st.WorkspaceSource != "env" {
		return fmt.Errorf("startup workspace_source=%q, want \"env\"", st.WorkspaceSource)
	}
	if st.Workspace != expectedWorkspace {
		return fmt.Errorf("startup workspace=%q, want %q", st.Workspace, expectedWorkspace)
	}
	if st.StartupError != "" {
		return fmt.Errorf("startup_error is non-empty: %q", st.StartupError)
	}
	if st.ToolsSource != "bundle" {
		return fmt.Errorf("startup tools_source=%q, want \"bundle\"", st.ToolsSource)
	}
	if st.ToolsDir != expectedToolsDir {
		return fmt.Errorf("startup tools_dir=%q, want %q", st.ToolsDir, expectedToolsDir)
	}
	return nil
}

func verifyFrontendReadyCheckpoint(fr, st AuditCheckpointData) error {
	if fr.StartupError != "" {
		return fmt.Errorf("frontend_ready startup_error is non-empty: %q", fr.StartupError)
	}
	if fr.Workspace != st.Workspace {
		return fmt.Errorf("frontend_ready workspace=%q != startup workspace=%q", fr.Workspace, st.Workspace)
	}
	if fr.WorkspaceSource != st.WorkspaceSource {
		return fmt.Errorf("frontend_ready workspace_source=%q != startup workspace_source=%q", fr.WorkspaceSource, st.WorkspaceSource)
	}
	if fr.ToolsDir != st.ToolsDir {
		return fmt.Errorf("frontend_ready tools_dir=%q != startup tools_dir=%q", fr.ToolsDir, st.ToolsDir)
	}
	if fr.ToolsSource != st.ToolsSource {
		return fmt.Errorf("frontend_ready tools_source=%q != startup tools_source=%q", fr.ToolsSource, st.ToolsSource)
	}
	return nil
}
