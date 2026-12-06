package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFreshChainedWritesAndBackwardCompat(t *testing.T) {
	var buf bytes.Buffer
	cw := NewChainWriter()
	t0 := time.Date(2026, 12, 1, 13, 0, 0, 123456789, time.UTC)

	m1, err := cw.AppendEventAt(&buf, t0, "startup", map[string]any{
		"workspace": "/tmp/ws",
		"ready":     true,
		"count":     1,
	})
	if err != nil {
		t.Fatalf("AppendEventAt 1: %v", err)
	}
	if m1.Seq != 1 || m1.PrevHash != GenesisHash {
		t.Fatalf("unexpected meta 1: %+v", m1)
	}

	m2, err := cw.AppendEventAt(&buf, t0.Add(time.Second), "frontend_ready", map[string]any{
		"workspace": "/tmp/ws",
		"tags":      []string{},
		"nested":    map[string]any{"b": 2, "a": 1, "big": int64(9007199254740993)},
	})
	if err != nil {
		t.Fatalf("AppendEventAt 2: %v", err)
	}
	if m2.Seq != 2 || m2.PrevHash != m1.EntryHash {
		t.Fatalf("unexpected meta 2: %+v", m2)
	}

	m3, err := cw.AppendJSON(&buf, []byte(`{"ts":"2026-12-01T13:00:02Z","event":"approval_decision","id":"r1"}`))
	if err != nil {
		t.Fatalf("AppendJSON 3: %v", err)
	}
	if m3.Seq != 3 || m3.PrevHash != m2.EntryHash {
		t.Fatalf("unexpected meta 3: %+v", m3)
	}

	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines, got %d", len(lines))
	}
	// Existing readers expect compact `"kind":"..."` and top-level ts/kind/data fields.
	if !strings.Contains(lines[0], `"kind":"startup"`) {
		t.Fatalf("line 1 missing compact kind field: %s", lines[0])
	}
	var legacyView struct {
		TS   string         `json:"ts"`
		Kind string         `json:"kind"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &legacyView); err != nil {
		t.Fatalf("legacy unmarshal failed: %v", err)
	}
	if legacyView.Kind != "startup" || legacyView.Data["workspace"] != "/tmp/ws" {
		t.Fatalf("unexpected legacy view: %+v", legacyView)
	}

	res, err := VerifyReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("VerifyReader failed: %v", err)
	}
	if !res.Valid || res.TotalLines != 3 || res.LegacyLines != 0 || res.ChainedLines != 3 {
		t.Fatalf("unexpected VerifyResult: %+v", res)
	}
	if res.FirstChainedLine != 1 || res.LastSeq != 3 || res.LastHash != m3.EntryHash {
		t.Fatalf("unexpected chain tip in VerifyResult: %+v", res)
	}
	if res.HasLegacyPrefix() || res.AllLegacy() {
		t.Fatalf("expected no legacy prefix: %+v", res)
	}
}

func TestResumeChainAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")

	// First process: file does not exist yet.
	cw1, res1, err := ResumeChainFromFile(path)
	if err != nil {
		t.Fatalf("ResumeChainFromFile non-existent: %v", err)
	}
	if !res1.Valid || res1.TotalLines != 0 {
		t.Fatalf("unexpected initial VerifyResult: %+v", res1)
	}

	f1, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cw1.AppendEvent(f1, "startup", map[string]any{"boot": 1}); err != nil {
		t.Fatal(err)
	}
	m2, err := cw1.AppendEvent(f1, "session_started", map[string]any{"wsid": "w1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f1.Close(); err != nil {
		t.Fatal(err)
	}

	// Second process: reopen and resume from persisted file.
	cw2, res2, err := ResumeChainFromFile(path)
	if err != nil {
		t.Fatalf("ResumeChainFromFile existing: %v", err)
	}
	seq, lastHash := cw2.State()
	if seq != 2 || lastHash != m2.EntryHash || res2.ChainedLines != 2 {
		t.Fatalf("unexpected resumed state seq=%d hash=%s res=%+v", seq, lastHash, res2)
	}

	f2, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	m3, err := cw2.AppendEvent(f2, "shutdown", map[string]any{"boot": 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := f2.Close(); err != nil {
		t.Fatal(err)
	}

	res3, err := VerifyFile(path)
	if err != nil {
		t.Fatalf("VerifyFile after resume: %v", err)
	}
	if !res3.Valid || res3.TotalLines != 3 || res3.ChainedLines != 3 || res3.LastSeq != 3 || res3.LastHash != m3.EntryHash {
		t.Fatalf("unexpected final VerifyResult: %+v", res3)
	}
}

func TestLegacyPrefixAndMixedChainCompatibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	legacyContent := strings.Join([]string{
		`{"ts":"2026-08-01T00:00:00Z","kind":"startup","data":{"workspace":"/old"}}`,
		`{"ts":"2026-08-01T00:01:00Z","kind":"session_started","data":{"wsid":"w0"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(legacyContent), 0o644); err != nil {
		t.Fatal(err)
	}

	// Pure legacy file verifies cleanly.
	pureRes, err := VerifyFile(path)
	if err != nil {
		t.Fatalf("VerifyFile pure legacy: %v", err)
	}
	if !pureRes.Valid || pureRes.LegacyLines != 2 || pureRes.ChainedLines != 0 || !pureRes.AllLegacy() || !pureRes.HasLegacyPrefix() {
		t.Fatalf("unexpected pure legacy result: %+v", pureRes)
	}

	// Resume on pure legacy file initiates chain at seq=1 without altering legacy lines.
	cw, _, err := ResumeChainFromFile(path)
	if err != nil {
		t.Fatalf("ResumeChainFromFile legacy: %v", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	m1, err := cw.AppendEvent(f, "startup", map[string]any{"workspace": "/new"})
	if err != nil {
		t.Fatal(err)
	}
	if m1.Seq != 1 || m1.PrevHash != GenesisHash {
		t.Fatalf("expected first chained entry after legacy prefix to start at seq=1/genesis, got %+v", m1)
	}
	m2, err := cw.AppendEvent(f, "frontend_ready", map[string]any{"ok": true})
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(afterBytes), legacyContent) {
		t.Fatalf("legacy prefix was modified:\n%s", afterBytes)
	}

	mixedRes, err := VerifyFile(path)
	if err != nil {
		t.Fatalf("VerifyFile mixed: %v", err)
	}
	if !mixedRes.Valid || mixedRes.TotalLines != 4 || mixedRes.LegacyLines != 2 || mixedRes.ChainedLines != 2 {
		t.Fatalf("unexpected mixed result: %+v", mixedRes)
	}
	if mixedRes.FirstChainedLine != 3 || mixedRes.LastSeq != 2 || mixedRes.LastHash != m2.EntryHash {
		t.Fatalf("unexpected mixed boundaries: %+v", mixedRes)
	}
	if !mixedRes.HasLegacyPrefix() || mixedRes.AllLegacy() {
		t.Fatalf("expected HasLegacyPrefix=true, AllLegacy=false: %+v", mixedRes)
	}
}

func TestTamperDetectionExactLineAndReason(t *testing.T) {
	buildMixedLog := func(t *testing.T) []string {
		t.Helper()
		var buf bytes.Buffer
		buf.WriteString(`{"ts":"2026-08-01T00:00:00Z","kind":"legacy_boot","data":{"n":0}}` + "\n")
		cw := NewChainWriter()
		for i := 1; i <= 3; i++ {
			if _, err := cw.AppendEvent(&buf, "evt", map[string]any{"step": i, "msg": "clean-payload"}); err != nil {
				t.Fatal(err)
			}
		}
		return strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	}

	assertFailsAt := func(t *testing.T, name string, raw string, wantLine int, wantErr error) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			res, err := VerifyReader(strings.NewReader(raw))
			if err == nil {
				t.Fatalf("expected verification error, got valid result: %+v", res)
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("expected errors.Is(%v), got: %v", wantErr, err)
			}
			var ve *VerifyError
			if !errors.As(err, &ve) {
				t.Fatalf("expected *VerifyError, got %T: %v", err, err)
			}
			if ve.Line != wantLine {
				t.Fatalf("expected failure at line %d, got line %d (%v)", wantLine, ve.Line, err)
			}
		})
	}

	// 1. Single-byte payload modification on line 3 (chained seq=2).
	{
		lines := buildMixedLog(t)
		lines[2] = strings.Replace(lines[2], "clean-payload", "clean-paylOad", 1)
		assertFailsAt(t, "single_byte_payload_mod", strings.Join(lines, "\n")+"\n", 3, ErrInvalidChain)
	}

	// 2. Deleted middle chained line (delete line 3 -> old line 4 shifts to line 3 with seq=3, expected seq=2).
	{
		lines := buildMixedLog(t)
		deleted := append([]string{lines[0], lines[1]}, lines[3])
		assertFailsAt(t, "deleted_middle_chained_line", strings.Join(deleted, "\n")+"\n", 3, ErrInvalidChain)
	}

	// 3. Deleted first chained line (delete line 2 -> seq=2 sits at chain start line 2).
	{
		lines := buildMixedLog(t)
		deleted := append([]string{lines[0]}, lines[2:]...)
		assertFailsAt(t, "deleted_first_chained_line", strings.Join(deleted, "\n")+"\n", 2, ErrInvalidChain)
	}

	// 4. Reordered chained lines (swap line 3 and line 4 -> line 3 has seq=3).
	{
		lines := buildMixedLog(t)
		lines[2], lines[3] = lines[3], lines[2]
		assertFailsAt(t, "reordered_chained_lines", strings.Join(lines, "\n")+"\n", 3, ErrInvalidChain)
	}

	// 5. Truncated entry_hash on line 4.
	{
		lines := buildMixedLog(t)
		var m map[string]any
		if err := json.Unmarshal([]byte(lines[3]), &m); err != nil {
			t.Fatal(err)
		}
		h := m["entry_hash"].(string)
		m["entry_hash"] = h[:20]
		b, _ := json.Marshal(m)
		lines[3] = string(b)
		assertFailsAt(t, "truncated_entry_hash", strings.Join(lines, "\n")+"\n", 4, ErrInvalidChain)
	}

	// 6. Forged entry_hash (valid 64-hex format, wrong digest) on line 2.
	{
		lines := buildMixedLog(t)
		var m map[string]any
		if err := json.Unmarshal([]byte(lines[1]), &m); err != nil {
			t.Fatal(err)
		}
		m["entry_hash"] = "sha256:" + strings.Repeat("0", 64)
		b, _ := json.Marshal(m)
		lines[1] = string(b)
		assertFailsAt(t, "forged_entry_hash", strings.Join(lines, "\n")+"\n", 2, ErrInvalidChain)
	}

	// 7. Broken prev_hash link even if entry_hash is recomputed to match modified prev_hash.
	{
		lines := buildMixedLog(t)
		obj, err := decodeStrictJSONObject([]byte(lines[2]))
		if err != nil {
			t.Fatal(err)
		}
		obj["prev_hash"] = "sha256:" + strings.Repeat("f", 64)
		newHash, err := computeObjectEntryHash(obj)
		if err != nil {
			t.Fatal(err)
		}
		obj["entry_hash"] = newHash
		b, _ := json.Marshal(obj)
		lines[2] = string(b)
		assertFailsAt(t, "broken_prev_hash_link", strings.Join(lines, "\n")+"\n", 3, ErrInvalidChain)
	}

	// 8. Un-chained line injected AFTER chain started (at tail).
	{
		lines := buildMixedLog(t)
		lines = append(lines, `{"ts":"2026-12-01T14:00:00Z","kind":"injected","data":{}}`)
		assertFailsAt(t, "unchained_injected_tail", strings.Join(lines, "\n")+"\n", 5, ErrUnchainedAfterChainStart)
	}

	// 9. Un-chained line injected in middle of chain.
	{
		lines := buildMixedLog(t)
		injected := []string{lines[0], lines[1], `{"ts":"2026-12-01T14:00:00Z","kind":"injected"}`, lines[2], lines[3]}
		assertFailsAt(t, "unchained_injected_middle", strings.Join(injected, "\n")+"\n", 3, ErrUnchainedAfterChainStart)
	}

	// 10. Partial chain fields removed (trying to disguise chained line as legacy).
	{
		lines := buildMixedLog(t)
		obj, _ := decodeStrictJSONObject([]byte(lines[1]))
		delete(obj, "entry_hash")
		b, _ := json.Marshal(obj)
		lines[1] = string(b)
		assertFailsAt(t, "incomplete_chain_fields", strings.Join(lines, "\n")+"\n", 2, ErrInvalidChain)
	}

	// 11. Malformed JSON / blank line / duplicate key / non-object / trailing data.
	{
		lines := buildMixedLog(t)
		lines[2] = `{"ts":"2026-12-01"`
		assertFailsAt(t, "malformed_json_syntax", strings.Join(lines, "\n")+"\n", 3, ErrMalformedJSON)
	}
	assertFailsAt(t, "blank_line_in_middle", "{\"a\":1}\n\n{\"b\":2}\n", 2, ErrMalformedJSON)
	assertFailsAt(t, "non_object_json", "[1,2,3]\n", 1, ErrMalformedJSON)
	assertFailsAt(t, "duplicate_json_key", `{"kind":"a","kind":"b"}`+"\n", 1, ErrMalformedJSON)
	assertFailsAt(t, "trailing_json_data", `{"a":1}{"b":2}`+"\n", 1, ErrMalformedJSON)

	// 12. Unsupported chain_v and non-integer chain_seq.
	{
		lines := buildMixedLog(t)
		obj, _ := decodeStrictJSONObject([]byte(lines[1]))
		obj["chain_v"] = 2
		b, _ := json.Marshal(obj)
		lines[1] = string(b)
		assertFailsAt(t, "unsupported_chain_v", strings.Join(lines, "\n")+"\n", 2, ErrInvalidChain)
	}
	{
		lines := buildMixedLog(t)
		obj, _ := decodeStrictJSONObject([]byte(lines[1]))
		obj["chain_seq"] = "1"
		b, _ := json.Marshal(obj)
		lines[1] = string(b)
		assertFailsAt(t, "non_integer_chain_seq", strings.Join(lines, "\n")+"\n", 2, ErrInvalidChain)
	}
}

func TestResumeFailsClosedOnTamperedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	var buf bytes.Buffer
	cw := NewChainWriter()
	if _, err := cw.AppendEvent(&buf, "startup", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := cw.AppendEvent(&buf, "second", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(buf.String(), `"second"`, `"tamper"`, 1)
	if err := os.WriteFile(path, []byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}

	resumed, _, err := ResumeChainFromFile(path)
	if !errors.Is(err, ErrInvalidChain) {
		t.Fatalf("expected ErrInvalidChain on tampered file, got %v", err)
	}
	if resumed != nil {
		t.Fatal("expected nil ChainWriter when ResumeChainFromFile fails")
	}
}

func TestResumeFailsClosedOnMissingTrailingNewline(t *testing.T) {
	var chainedBuf bytes.Buffer
	cw := NewChainWriter()
	if _, err := cw.AppendEvent(&chainedBuf, "startup", map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := cw.AppendEvent(&chainedBuf, "second", map[string]any{"n": 2}); err != nil {
		t.Fatal(err)
	}
	chainedNoNL := bytes.TrimSuffix(chainedBuf.Bytes(), []byte("\n"))

	cases := []struct {
		name     string
		content  []byte
		wantLine int
	}{
		{
			name:     "legacy_missing_trailing_newline",
			content:  []byte(`{"ts":"2026-08-01T00:00:00Z","kind":"legacy","data":{"ok":true}}`),
			wantLine: 1,
		},
		{
			name:     "chained_missing_trailing_newline",
			content:  chainedNoNL,
			wantLine: 2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audit.jsonl")
			if err := os.WriteFile(path, tc.content, 0o644); err != nil {
				t.Fatal(err)
			}

			// VerifyFile/VerifyReader still validate the existing record content.
			vres, verr := VerifyFile(path)
			if verr != nil || !vres.Valid || vres.TotalLines != tc.wantLine {
				t.Fatalf("VerifyFile should preserve verification of complete final record, got res=%+v err=%v", vres, verr)
			}

			// ResumeChainFromFile MUST fail closed so an append cannot glue onto the final line.
			resumed, rres, err := ResumeChainFromFile(path)
			if !errors.Is(err, ErrMalformedJSON) {
				t.Fatalf("expected ErrMalformedJSON from ResumeChainFromFile, got %v", err)
			}
			if resumed != nil || rres.Valid {
				t.Fatalf("expected nil ChainWriter and Valid=false, got cw=%v res=%+v", resumed != nil, rres)
			}
			var ve *VerifyError
			if !errors.As(err, &ve) || ve.Line != tc.wantLine {
				t.Fatalf("expected *VerifyError at line %d, got %T (%v)", tc.wantLine, err, err)
			}

			// ResumeChainFromReader MUST also fail closed with the same error.
			resumedR, rresR, errR := ResumeChainFromReader(bytes.NewReader(tc.content))
			if !errors.Is(errR, ErrMalformedJSON) || resumedR != nil || rresR.Valid {
				t.Fatalf("expected ResumeChainFromReader to fail closed, got cw=%v res=%+v err=%v", resumedR != nil, rresR, errR)
			}
		})
	}

	// Empty file still resumes cleanly at seq=0.
	emptyPath := filepath.Join(t.TempDir(), "empty.jsonl")
	if err := os.WriteFile(emptyPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	emptyCW, emptyRes, err := ResumeChainFromFile(emptyPath)
	if err != nil || emptyCW == nil || !emptyRes.Valid || emptyRes.TotalLines != 0 {
		t.Fatalf("expected empty file to resume cleanly, got cw=%v res=%+v err=%v", emptyCW != nil, emptyRes, err)
	}
}

func TestCheckpointVerificationAndTailTruncation(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "audit.jsonl")
	cpPath := filepath.Join(dir, "audit.checkpoint.json")

	cw := NewChainWriter()
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		if _, err := cw.AppendEvent(f, "step", map[string]any{"i": i}); err != nil {
			t.Fatal(err)
		}
	}
	_ = f.Close()

	res, err := VerifyFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cpTime := time.Date(2026, 12, 1, 13, 30, 0, 0, time.UTC)
	cp, err := res.Checkpoint(cpTime)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteCheckpointFile(cpPath, cp); err != nil {
		t.Fatal(err)
	}
	readCP, err := ReadCheckpointFile(cpPath)
	if err != nil {
		t.Fatal(err)
	}
	if readCP != cp {
		t.Fatalf("checkpoint roundtrip mismatch: got %+v, want %+v", readCP, cp)
	}

	if _, err := VerifyFileWithCheckpoint(logPath, readCP); err != nil {
		t.Fatalf("VerifyFileWithCheckpoint failed on matching tip: %v", err)
	}
	if _, err := VerifyFileWithAnchor(logPath, readCP); err != nil {
		t.Fatalf("VerifyFileWithAnchor failed on matching tip: %v", err)
	}

	// Legitimate append after checkpoint: exact tip check fails, anchor check succeeds.
	f2, err := os.OpenFile(logPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cw.AppendEvent(f2, "step", map[string]any{"i": 4}); err != nil {
		t.Fatal(err)
	}
	_ = f2.Close()

	if _, err := VerifyFileWithCheckpoint(logPath, readCP); !errors.Is(err, ErrCheckpointMismatch) {
		t.Fatalf("expected ErrCheckpointMismatch when file grew past exact checkpoint, got %v", err)
	}
	anchorRes, err := VerifyFileWithAnchor(logPath, readCP)
	if err != nil {
		t.Fatalf("VerifyFileWithAnchor should allow valid appends after checkpoint: %v", err)
	}
	if anchorRes.TotalLines != 4 || anchorRes.LastSeq != 4 {
		t.Fatalf("unexpected anchor result: %+v", anchorRes)
	}

	// Tail truncation (delete last 2 lines -> 2 lines remain): BOTH exact and anchor checks fail!
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	allLines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if err := os.WriteFile(logPath, []byte(strings.Join(allLines[:2], "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Note: without checkpoint, VerifyFile still reports valid shorter prefix.
	if _, err := VerifyFile(logPath); err != nil {
		t.Fatalf("unanchored VerifyFile expected shorter valid prefix, got %v", err)
	}
	if _, err := VerifyFileWithCheckpoint(logPath, readCP); !errors.Is(err, ErrCheckpointMismatch) {
		t.Fatalf("expected ErrCheckpointMismatch on tail truncation, got %v", err)
	}
	if _, err := VerifyFileWithAnchor(logPath, readCP); !errors.Is(err, ErrCheckpointMismatch) {
		t.Fatalf("expected ErrCheckpointMismatch on tail truncation via anchor, got %v", err)
	}

	// Full rewrite from genesis (attacker recomputes entire chain for 3 lines):
	// unanchored VerifyFile passes, but checkpoint anchor catches the split!
	var forged bytes.Buffer
	forgedCW := NewChainWriter()
	for i := 1; i <= 3; i++ {
		if _, err := forgedCW.AppendEvent(&forged, "rewritten", map[string]any{"i": i}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(logPath, forged.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyFileWithAnchor(logPath, readCP); !errors.Is(err, ErrCheckpointMismatch) {
		t.Fatalf("expected ErrCheckpointMismatch on rewritten genesis chain, got %v", err)
	}

	// Unknown field in checkpoint file is rejected.
	if err := os.WriteFile(cpPath, []byte(`{"checkpoint_v":1,"last_seq":0,"last_hash":"","line_count":0,"computed_at":"2026-12-01T00:00:00Z","extra":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCheckpointFile(cpPath); !errors.Is(err, ErrCheckpointMismatch) {
		t.Fatalf("expected ErrCheckpointMismatch on unknown field in checkpoint file, got %v", err)
	}
}

type failingWriter struct {
	err error
}

func (w failingWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	return len(p) - 1, nil // short write
}

func TestWriterErrorsDoNotAdvanceChainState(t *testing.T) {
	cw := NewChainWriter()
	var buf bytes.Buffer
	m1, err := cw.AppendEvent(&buf, "first", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Reserved fields rejected before touching state.
	if _, err := cw.AppendJSON(&buf, []byte(`{"kind":"bad","entry_hash":"sha256:`+strings.Repeat("a", 64)+`"}`)); !errors.Is(err, ErrReservedField) {
		t.Fatalf("expected ErrReservedField, got %v", err)
	}

	// Write error leaves seq=1, lastHash=m1.EntryHash intact.
	boom := errors.New("disk full")
	if _, err := cw.AppendEvent(failingWriter{err: boom}, "lost", nil); !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got %v", err)
	}
	// Short write leaves seq=1, lastHash=m1.EntryHash intact.
	if _, err := cw.AppendEvent(failingWriter{}, "short", nil); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("expected io.ErrShortWrite, got %v", err)
	}

	seq, hash := cw.State()
	if seq != 1 || hash != m1.EntryHash {
		t.Fatalf("state advanced despite write errors: seq=%d hash=%s", seq, hash)
	}

	// Next valid write continues cleanly at seq=2.
	m2, err := cw.AppendEvent(&buf, "second", map[string]any{"ok": true})
	if err != nil {
		t.Fatal(err)
	}
	if m2.Seq != 2 || m2.PrevHash != m1.EntryHash {
		t.Fatalf("unexpected seq/prevHash after recovered error: %+v", m2)
	}
	if _, err := VerifyReader(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("VerifyReader failed: %v", err)
	}
}

func TestStatelessAppendChainedJSONL(t *testing.T) {
	var buf bytes.Buffer
	m1, err := AppendChainedJSONL(&buf, 0, "", []byte(`{"ts":"2026-12-01T00:00:00Z","kind":"a"}`))
	if err != nil {
		t.Fatal(err)
	}
	if m1.Seq != 1 || m1.PrevHash != GenesisHash {
		t.Fatalf("unexpected m1: %+v", m1)
	}
	m2, err := AppendChainedJSONL(&buf, m1.Seq, m1.EntryHash, []byte(`{"ts":"2026-12-01T00:00:01Z","kind":"b"}`))
	if err != nil {
		t.Fatal(err)
	}
	if m2.Seq != 2 || m2.PrevHash != m1.EntryHash {
		t.Fatalf("unexpected m2: %+v", m2)
	}
	res, err := VerifyReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("VerifyReader failed: %v", err)
	}
	if !res.Valid || res.ChainedLines != 2 {
		t.Fatalf("unexpected VerifyResult: %+v", res)
	}
}

func TestConcurrentChainWriter(t *testing.T) {
	// Guard w like App.auditMu would if shared, while also exercising ChainWriter's internal lock.
	var mu sync.Mutex
	var buf bytes.Buffer
	type lockedWriter struct{}
	lw := lockedWriter{}
	writeFn := func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}
	_ = lw

	cw := NewChainWriter()
	const workers = 8
	const perWorker = 25
	var wg sync.WaitGroup
	wg.Add(workers)
	for g := 0; g < workers; g++ {
		go func(id int) {
			defer wg.Done()
			w := writerFunc(writeFn)
			for i := 0; i < perWorker; i++ {
				if _, err := cw.AppendEvent(w, "concurrent", map[string]int{"g": id, "i": i}); err != nil {
					t.Errorf("AppendEvent(%d,%d): %v", id, i, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	res, err := VerifyReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("VerifyReader concurrent: %v", err)
	}
	if !res.Valid || res.ChainedLines != workers*perWorker || res.LastSeq != workers*perWorker {
		t.Fatalf("unexpected concurrent VerifyResult: %+v", res)
	}
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
