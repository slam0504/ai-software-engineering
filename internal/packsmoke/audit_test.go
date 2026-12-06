package packsmoke

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/audit"
)

func writeChainedAuditEvents(t *testing.T, path string, events []struct {
	kind string
	data map[string]any
}) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cw := audit.NewChainWriter()
	for _, ev := range events {
		if _, err := cw.AppendEvent(f, ev.kind, ev.data); err != nil {
			t.Fatal(err)
		}
	}
}

// @bdd-scenario: B3B-L1-04
func TestVerifyAuditStartupCheckpoint(t *testing.T) {
	dir := canonicalTempDir(t)
	ws := filepath.Join(dir, "ws")
	toolsDir := filepath.Join(dir, "sdlc-workbench.app", "Contents", "Resources", "tools")
	auditPath := filepath.Join(dir, "audit.jsonl")

	validStartup := map[string]any{
		"workspace":        ws,
		"workspace_source": "env",
		"startup_error":    "",
		"tools_dir":        toolsDir,
		"tools_source":     "bundle",
		"node_path":        "/usr/local/bin/node",
		"node":             "v26.0.0",
	}
	validReady := map[string]any{
		"workspace":        ws,
		"workspace_source": "env",
		"startup_error":    "",
		"tools_dir":        toolsDir,
		"tools_source":     "bundle",
	}

	writeChainedAuditEvents(t, auditPath, []struct {
		kind string
		data map[string]any
	}{
		{kind: "startup", data: validStartup},
		{kind: "frontend_ready", data: validReady},
	})

	opts := AuditVerifyOptions{
		ExpectedWorkspace:    ws,
		ExpectedToolsDir:     toolsDir,
		RequireFrontendReady: true,
	}
	rep, err := VerifyAuditFile(auditPath, opts)
	if err != nil {
		t.Fatalf("expected valid audit to pass, got: %v", err)
	}
	if rep.StartupCount != 1 || rep.FrontendReadyCount != 1 || rep.ChainedLines != 2 {
		t.Fatalf("unexpected audit report: %+v", rep)
	}

	// Missing trailing newline must fail closed.
	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	noNL := filepath.Join(dir, "no-nl.jsonl")
	if err := os.WriteFile(noNL, raw[:len(raw)-1], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyAuditFile(noNL, opts); err == nil {
		t.Fatal("expected missing trailing newline to fail")
	}

	// Empty file & malformed JSON must fail closed.
	emptyPath := filepath.Join(dir, "empty.jsonl")
	_ = os.WriteFile(emptyPath, nil, 0o644)
	if _, err := VerifyAuditFile(emptyPath, opts); err == nil {
		t.Fatal("expected empty file to fail")
	}

	badJSON := filepath.Join(dir, "bad.jsonl")
	_ = os.WriteFile(badJSON, []byte("{bad json\n"), 0o644)
	if _, err := VerifyAuditFile(badJSON, opts); err == nil {
		t.Fatal("expected malformed json to fail")
	}

	// Zero startup records.
	zeroStartup := filepath.Join(dir, "zero-startup.jsonl")
	writeChainedAuditEvents(t, zeroStartup, []struct {
		kind string
		data map[string]any
	}{
		{kind: "frontend_ready", data: validReady},
	})
	if _, err := VerifyAuditFile(zeroStartup, opts); err == nil {
		t.Fatal("expected 0 startup records to fail")
	}

	// Multiple startup records.
	dupStartup := filepath.Join(dir, "dup-startup.jsonl")
	writeChainedAuditEvents(t, dupStartup, []struct {
		kind string
		data map[string]any
	}{
		{kind: "startup", data: validStartup},
		{kind: "startup", data: validStartup},
		{kind: "frontend_ready", data: validReady},
	})
	if _, err := VerifyAuditFile(dupStartup, opts); err == nil {
		t.Fatal("expected multiple startup records to fail")
	}

	// Field mismatch cases.
	badFields := []struct {
		name  string
		field string
		val   string
	}{
		{"wrong_workspace_source", "workspace_source", "cwd"},
		{"wrong_workspace", "workspace", "/tmp/other"},
		{"nonempty_startup_error", "startup_error", "boom"},
		{"whitespace_startup_error", "startup_error", "   "},
		{"wrong_tools_source", "tools_source", "dev-repo"},
		{"wrong_tools_dir", "tools_dir", "/tmp/dev/tools"},
	}
	for _, tc := range badFields {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".jsonl")
			badData := make(map[string]any, len(validStartup))
			for k, v := range validStartup {
				badData[k] = v
			}
			badData[tc.field] = tc.val
			writeChainedAuditEvents(t, p, []struct {
				kind string
				data map[string]any
			}{
				{kind: "startup", data: badData},
				{kind: "frontend_ready", data: validReady},
			})
			if _, err := VerifyAuditFile(p, opts); err == nil {
				t.Fatalf("expected %s to fail", tc.name)
			}
		})
	}

	// Pure-legacy (unchained) records must be rejected.
	t.Run("rejects_pure_legacy_records", func(t *testing.T) {
		p := filepath.Join(dir, "pure-legacy.jsonl")
		sLine, _ := json.Marshal(map[string]any{
			"ts": "2026-01-01T00:00:00Z", "kind": "startup", "data": validStartup,
		})
		rLine, _ := json.Marshal(map[string]any{
			"ts": "2026-01-01T00:00:01Z", "kind": "frontend_ready", "data": validReady,
		})
		rawLegacy := append(append(sLine, '\n'), append(rLine, '\n')...)
		if err := os.WriteFile(p, rawLegacy, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyAuditFile(p, opts); err == nil {
			t.Fatal("expected pure-legacy audit log to fail")
		}
	})

	// Legacy-prefix startup followed by chained frontend_ready must be rejected.
	t.Run("rejects_legacy_prefix_checkpoint", func(t *testing.T) {
		p := filepath.Join(dir, "legacy-prefix.jsonl")
		legacyStartup, _ := json.Marshal(map[string]any{
			"ts": "2026-01-01T00:00:00Z", "kind": "startup", "data": validStartup,
		})
		var buf bytes.Buffer
		buf.Write(legacyStartup)
		buf.WriteByte('\n')
		cw := audit.NewChainWriter()
		if _, err := cw.AppendEvent(&buf, "frontend_ready", validReady); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyAuditFile(p, opts); err == nil {
			t.Fatal("expected legacy-prefix audit log to fail")
		}
	})

	// Tampered hash chain must be rejected.
	t.Run("rejects_tampered_hash_chain", func(t *testing.T) {
		p := filepath.Join(dir, "tampered.jsonl")
		writeChainedAuditEvents(t, p, []struct {
			kind string
			data map[string]any
		}{
			{kind: "startup", data: validStartup},
			{kind: "frontend_ready", data: validReady},
		})
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		tampered := bytes.Replace(b, []byte(`"v26.0.0"`), []byte(`"v99.0.0"`), 1)
		if err := os.WriteFile(p, tampered, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyAuditFile(p, opts); err == nil {
			t.Fatal("expected tampered hash chain to fail")
		}
	})

	// Non-regular files (FIFO, symlink) and oversized audit files must fail without blocking.
	t.Run("rejects_fifo_symlink_oversized_and_cancelled_ctx", func(t *testing.T) {
		fifoPath := filepath.Join(dir, "audit-fifo.jsonl")
		if err := syscall.Mkfifo(fifoPath, 0o644); err != nil {
			t.Fatal(err)
		}
		t0 := time.Now()
		if _, _, err := VerifyAuditFileContext(context.Background(), fifoPath, opts); err == nil {
			t.Fatal("expected FIFO audit path to fail")
		}
		if elapsed := time.Since(t0); elapsed > 200*time.Millisecond {
			t.Fatalf("FIFO audit check blocked for %s", elapsed)
		}

		linkPath := filepath.Join(dir, "audit-link.jsonl")
		if err := os.Symlink(auditPath, linkPath); err != nil {
			t.Fatal(err)
		}
		if _, _, err := VerifyAuditFileContext(context.Background(), linkPath, opts); err == nil {
			t.Fatal("expected symlink audit path to fail")
		}

		bigOpts := opts
		bigOpts.MaxBytes = 64
		if _, _, err := VerifyAuditFileContext(context.Background(), auditPath, bigOpts); err == nil {
			t.Fatal("expected oversized audit file to fail")
		}

		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, _, err := VerifyAuditFileContext(cctx, auditPath, opts); err == nil {
			t.Fatal("expected cancelled context to fail")
		}
	})
}

// @bdd-scenario: B3B-L1-05
func TestVerifyAuditFrontendReadyCheckpoint(t *testing.T) {
	dir := canonicalTempDir(t)
	ws := filepath.Join(dir, "ws")
	toolsDir := filepath.Join(dir, "sdlc-workbench.app", "Contents", "Resources", "tools")

	validStartup := map[string]any{
		"workspace":        ws,
		"workspace_source": "env",
		"startup_error":    "",
		"tools_dir":        toolsDir,
		"tools_source":     "bundle",
	}
	validReady := map[string]any{
		"workspace":        ws,
		"workspace_source": "env",
		"startup_error":    "",
		"tools_dir":        toolsDir,
		"tools_source":     "bundle",
	}

	// 0 frontend_ready fails when RequireFrontendReady=true, passes when false.
	noReadyPath := filepath.Join(dir, "no-ready.jsonl")
	writeChainedAuditEvents(t, noReadyPath, []struct {
		kind string
		data map[string]any
	}{
		{kind: "startup", data: validStartup},
	})
	if _, err := VerifyAuditFile(noReadyPath, AuditVerifyOptions{
		ExpectedWorkspace:    ws,
		ExpectedToolsDir:     toolsDir,
		RequireFrontendReady: true,
	}); err == nil {
		t.Fatal("expected missing frontend_ready to fail when required")
	}
	if _, err := VerifyAuditFile(noReadyPath, AuditVerifyOptions{
		ExpectedWorkspace:    ws,
		ExpectedToolsDir:     toolsDir,
		RequireFrontendReady: false,
	}); err != nil {
		t.Fatalf("expected missing frontend_ready to pass when optional, got: %v", err)
	}

	// Multiple frontend_ready fails even when RequireFrontendReady=false.
	dupReadyPath := filepath.Join(dir, "dup-ready.jsonl")
	writeChainedAuditEvents(t, dupReadyPath, []struct {
		kind string
		data map[string]any
	}{
		{kind: "startup", data: validStartup},
		{kind: "frontend_ready", data: validReady},
		{kind: "frontend_ready", data: validReady},
	})
	if _, err := VerifyAuditFile(dupReadyPath, AuditVerifyOptions{
		ExpectedWorkspace:    ws,
		ExpectedToolsDir:     toolsDir,
		RequireFrontendReady: false,
	}); err == nil {
		t.Fatal("expected duplicate frontend_ready to fail")
	}

	// Mismatched frontend_ready fields vs startup fail closed.
	for _, tc := range []struct {
		name  string
		field string
		val   string
	}{
		{"ready_startup_error", "startup_error", "err"},
		{"ready_whitespace_startup_error", "startup_error", strings.Repeat(" ", 3)},
		{"ready_workspace_mismatch", "workspace", "/tmp/mismatch"},
		{"ready_workspace_source_mismatch", "workspace_source", "home"},
		{"ready_tools_dir_mismatch", "tools_dir", "/tmp/other-tools"},
		{"ready_tools_source_mismatch", "tools_source", "env"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".jsonl")
			badReady := make(map[string]any, len(validReady))
			for k, v := range validReady {
				badReady[k] = v
			}
			badReady[tc.field] = tc.val
			writeChainedAuditEvents(t, p, []struct {
				kind string
				data map[string]any
			}{
				{kind: "startup", data: validStartup},
				{kind: "frontend_ready", data: badReady},
			})
			if _, err := VerifyAuditFile(p, AuditVerifyOptions{
				ExpectedWorkspace:    ws,
				ExpectedToolsDir:     toolsDir,
				RequireFrontendReady: true,
			}); err == nil {
				t.Fatalf("expected %s to fail", tc.name)
			}
		})
	}
}
