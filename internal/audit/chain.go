// Package audit provides a minimal, backward-compatible SHA-256 hash-chain
// writer, verifier, and checkpoint manifest helper for workspace JSONL audit
// logs (D2a).
//
// Design & compatibility:
//   - Existing top-level JSON fields (such as "ts", "kind", "data") are
//     preserved intact on every line so existing readers remain compatible.
//   - Chained lines add four top-level fields: "chain_v", "chain_seq",
//     "prev_hash", and "entry_hash".
//   - Files may start with N un-chained legacy JSONL object lines before the
//     first chained entry (chain_seq = 1, prev_hash = "sha256:genesis").
//   - Once chaining starts, every subsequent line MUST be validly chained;
//     injecting an un-chained line after chain start fails verification.
//
// Security boundary:
//   - Unkeyed SHA-256 chaining detects post-hoc local edits, deletions (except
//     unanchored tail truncation), reorderings, and post-chain un-chained
//     injections after chain initiation.
//   - Without an externally anchored Checkpoint, tail truncation or full-file
//     recomputation from genesis cannot be detected. Pre-chain legacy prefix
//     lines are outside the hash chain. See
//     docs/architecture/d2a-audit-tamper-evident-boundaries.md.
package audit

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// ChainVersion is the schema version written to "chain_v".
	ChainVersion = 1
	// CheckpointVersion is the schema version written to "checkpoint_v".
	CheckpointVersion = 1
	// GenesisHash is the canonical "prev_hash" value for chain_seq == 1.
	GenesisHash = "sha256:genesis"

	fieldChainVersion = "chain_v"
	fieldChainSeq     = "chain_seq"
	fieldPrevHash     = "prev_hash"
	fieldEntryHash    = "entry_hash"

	maxJSONDepth = 128
)

var (
	// ErrMalformedJSON indicates syntactically invalid JSON, non-object JSONL
	// records, duplicate JSON object keys, or blank lines.
	ErrMalformedJSON = errors.New("audit: malformed JSONL record")
	// ErrInvalidChain indicates broken hash-chain linkage, sequence gaps or
	// reorderings, invalid chain field types/versions, or entry_hash mismatch.
	ErrInvalidChain = errors.New("audit: hash chain verification failed")
	// ErrUnchainedAfterChainStart indicates an un-chained record appeared after
	// the hash chain had already started.
	ErrUnchainedAfterChainStart = errors.New("audit: un-chained record after hash chain started")
	// ErrCheckpointMismatch indicates the log tip or anchored entry does not
	// match the supplied Checkpoint manifest.
	ErrCheckpointMismatch = errors.New("audit: checkpoint mismatch")
	// ErrReservedField indicates caller input already contained reserved
	// hash-chain metadata fields.
	ErrReservedField = errors.New("audit: input contains reserved chain field")
)

// VerifyError describes a verification failure at a specific 1-based JSONL line.
type VerifyError struct {
	Line   int
	Reason string
	Err    error
}

func (e *VerifyError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("audit line %d: %s", e.Line, e.Reason)
	}
	return fmt.Sprintf("audit: %s", e.Reason)
}

func (e *VerifyError) Unwrap() error {
	return e.Err
}

// EntryMeta describes a chained JSONL entry produced by ChainWriter or
// AppendChainedJSONL.
type EntryMeta struct {
	Seq       uint64
	PrevHash  string
	EntryHash string
	RawLine   []byte
}

// VerifyResult summarizes verification of an audit JSONL stream or file.
type VerifyResult struct {
	Valid            bool
	TotalLines       int
	LegacyLines      int
	ChainedLines     int
	FirstChainedLine int
	LastSeq          uint64
	LastHash         string
}

// HasLegacyPrefix reports whether the verified log begins with one or more
// un-chained legacy JSONL lines.
func (r VerifyResult) HasLegacyPrefix() bool {
	return r.LegacyLines > 0
}

// AllLegacy reports whether the verified log is non-empty and consists solely
// of un-chained legacy JSONL lines.
func (r VerifyResult) AllLegacy() bool {
	return r.TotalLines > 0 && r.LegacyLines == r.TotalLines && r.ChainedLines == 0
}

// Checkpoint builds a Checkpoint manifest anchored to this verified result.
func (r VerifyResult) Checkpoint(computedAt time.Time) (Checkpoint, error) {
	return NewCheckpoint(r, computedAt)
}

// Checkpoint captures an externalizable anchor of a verified audit log tip.
type Checkpoint struct {
	SchemaVersion int    `json:"checkpoint_v"`
	LastSeq       uint64 `json:"last_seq"`
	LastHash      string `json:"last_hash"`
	LineCount     int    `json:"line_count"`
	ComputedAt    string `json:"computed_at"`
}

// NewCheckpoint constructs a Checkpoint from a valid VerifyResult.
func NewCheckpoint(res VerifyResult, computedAt time.Time) (Checkpoint, error) {
	if !res.Valid {
		return Checkpoint{}, &VerifyError{
			Reason: "cannot create checkpoint from unverified result",
			Err:    ErrCheckpointMismatch,
		}
	}
	if computedAt.IsZero() {
		computedAt = time.Now().UTC()
	}
	return Checkpoint{
		SchemaVersion: CheckpointVersion,
		LastSeq:       res.LastSeq,
		LastHash:      res.LastHash,
		LineCount:     res.TotalLines,
		ComputedAt:    computedAt.UTC().Format(time.RFC3339Nano),
	}, nil
}

// VerifyAgainstCheckpoint confirms that a verified log tip matches cp exactly.
// It detects tail truncation, post-checkpoint modifications, and unexpected
// trailing appends relative to the snapshot captured by cp.
func VerifyAgainstCheckpoint(res VerifyResult, cp Checkpoint) error {
	if err := validateCheckpoint(cp); err != nil {
		return err
	}
	if !res.Valid {
		return &VerifyError{
			Reason: "verification result is not valid",
			Err:    ErrCheckpointMismatch,
		}
	}
	if res.TotalLines != cp.LineCount {
		return &VerifyError{
			Line:   res.TotalLines,
			Reason: fmt.Sprintf("checkpoint line_count mismatch: expected %d, got %d", cp.LineCount, res.TotalLines),
			Err:    ErrCheckpointMismatch,
		}
	}
	if res.LastSeq != cp.LastSeq {
		return &VerifyError{
			Line:   res.TotalLines,
			Reason: fmt.Sprintf("checkpoint last_seq mismatch: expected %d, got %d", cp.LastSeq, res.LastSeq),
			Err:    ErrCheckpointMismatch,
		}
	}
	if res.LastHash != cp.LastHash {
		return &VerifyError{
			Line:   res.TotalLines,
			Reason: fmt.Sprintf("checkpoint last_hash mismatch: expected %q, got %q", cp.LastHash, res.LastHash),
			Err:    ErrCheckpointMismatch,
		}
	}
	return nil
}

// VerifyFile verifies the audit JSONL file at path.
func VerifyFile(path string) (VerifyResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return VerifyResult{}, err
	}
	defer f.Close()
	return VerifyReader(f)
}

// VerifyReader verifies an audit JSONL stream from r.
func VerifyReader(r io.Reader) (VerifyResult, error) {
	res, _, err := verifyReader(r, nil)
	return res, err
}

// VerifyFileWithCheckpoint verifies the audit file at path and requires its tip
// to match cp exactly.
func VerifyFileWithCheckpoint(path string, cp Checkpoint) (VerifyResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return VerifyResult{}, err
	}
	defer f.Close()
	return VerifyReaderWithCheckpoint(f, cp)
}

// VerifyReaderWithCheckpoint verifies r and requires its tip to match cp
// exactly.
func VerifyReaderWithCheckpoint(r io.Reader, cp Checkpoint) (VerifyResult, error) {
	if err := validateCheckpoint(cp); err != nil {
		return VerifyResult{}, err
	}
	res, err := VerifyReader(r)
	if err != nil {
		return res, err
	}
	if cerr := VerifyAgainstCheckpoint(res, cp); cerr != nil {
		res.Valid = false
		return res, cerr
	}
	return res, nil
}

// VerifyFileWithAnchor verifies the audit file at path and confirms that the
// historical entry at cp.LineCount still matches cp.LastSeq / cp.LastHash.
// Tail truncation before cp or rewriting history at/before cp fails; later
// valid appends beyond cp succeed.
func VerifyFileWithAnchor(path string, cp Checkpoint) (VerifyResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return VerifyResult{}, err
	}
	defer f.Close()
	return VerifyReaderWithAnchor(f, cp)
}

// VerifyReaderWithAnchor verifies r and confirms that the historical entry at
// cp.LineCount matches cp.LastSeq / cp.LastHash while permitting subsequent
// valid chained appends.
func VerifyReaderWithAnchor(r io.Reader, cp Checkpoint) (VerifyResult, error) {
	if err := validateCheckpoint(cp); err != nil {
		return VerifyResult{}, err
	}
	res, _, err := verifyReader(r, &cp)
	return res, err
}

// WriteCheckpointFile writes cp atomically to path using a temp file and rename.
func WriteCheckpointFile(path string, cp Checkpoint) error {
	if err := validateCheckpoint(cp); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".audit-checkpoint-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// ReadCheckpointFile reads and strictly validates a Checkpoint manifest from path.
func ReadCheckpointFile(path string) (Checkpoint, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Checkpoint{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var cp Checkpoint
	if err := dec.Decode(&cp); err != nil {
		return Checkpoint{}, &VerifyError{
			Reason: fmt.Sprintf("malformed checkpoint file: %v", err),
			Err:    ErrCheckpointMismatch,
		}
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return Checkpoint{}, &VerifyError{
			Reason: "trailing data in checkpoint file",
			Err:    ErrCheckpointMismatch,
		}
	}
	if err := validateCheckpoint(cp); err != nil {
		return Checkpoint{}, err
	}
	return cp, nil
}

func validateCheckpoint(cp Checkpoint) error {
	if cp.SchemaVersion != CheckpointVersion {
		return &VerifyError{
			Reason: fmt.Sprintf("unsupported checkpoint_v %d", cp.SchemaVersion),
			Err:    ErrCheckpointMismatch,
		}
	}
	if cp.LineCount < 0 {
		return &VerifyError{
			Reason: fmt.Sprintf("negative checkpoint line_count %d", cp.LineCount),
			Err:    ErrCheckpointMismatch,
		}
	}
	if cp.LastSeq == 0 {
		if cp.LastHash != "" {
			return &VerifyError{
				Reason: "checkpoint with last_seq=0 must have empty last_hash",
				Err:    ErrCheckpointMismatch,
			}
		}
	} else {
		if !isValidSHA256Digest(cp.LastHash) {
			return &VerifyError{
				Reason: fmt.Sprintf("invalid checkpoint last_hash %q", cp.LastHash),
				Err:    ErrCheckpointMismatch,
			}
		}
		if cp.LineCount == 0 {
			return &VerifyError{
				Reason: "checkpoint with last_seq > 0 must have line_count > 0",
				Err:    ErrCheckpointMismatch,
			}
		}
	}
	return nil
}

func verifyReader(r io.Reader, anchor *Checkpoint) (VerifyResult, bool, error) {
	br := bufio.NewReaderSize(r, 64*1024)
	var res VerifyResult
	anchorMatched := anchor == nil || anchor.LineCount == 0
	trailingNewlineOK := true

	for {
		raw, rerr := br.ReadBytes('\n')
		if rerr == io.EOF && len(raw) == 0 {
			break
		}
		if rerr != nil && rerr != io.EOF {
			return res, false, rerr
		}
		trailingNewlineOK = bytes.HasSuffix(raw, []byte("\n"))

		res.TotalLines++
		lineNum := res.TotalLines

		line := bytes.TrimSuffix(raw, []byte("\n"))
		if len(bytes.TrimSpace(line)) == 0 {
			return res, false, &VerifyError{
				Line:   lineNum,
				Reason: "empty JSONL line",
				Err:    ErrMalformedJSON,
			}
		}

		obj, derr := decodeStrictJSONObject(line)
		if derr != nil {
			return res, false, &VerifyError{
				Line:   lineNum,
				Reason: derr.Error(),
				Err:    ErrMalformedJSON,
			}
		}

		_, hasV := obj[fieldChainVersion]
		_, hasSeq := obj[fieldChainSeq]
		_, hasPrev := obj[fieldPrevHash]
		_, hasEntry := obj[fieldEntryHash]
		presentCount := boolInt(hasV) + boolInt(hasSeq) + boolInt(hasPrev) + boolInt(hasEntry)

		switch presentCount {
		case 0:
			if res.ChainedLines > 0 {
				return res, false, &VerifyError{
					Line:   lineNum,
					Reason: "un-chained record encountered after hash chain started",
					Err:    ErrUnchainedAfterChainStart,
				}
			}
			res.LegacyLines++
		case 4:
			seq, entryHash, verr := verifyChainedObject(lineNum, obj, res.ChainedLines, res.LastSeq, res.LastHash)
			if verr != nil {
				return res, false, verr
			}
			if res.ChainedLines == 0 {
				res.FirstChainedLine = lineNum
			}
			res.ChainedLines++
			res.LastSeq = seq
			res.LastHash = entryHash
		default:
			return res, false, &VerifyError{
				Line:   lineNum,
				Reason: fmt.Sprintf("incomplete chain fields (%d of 4 present)", presentCount),
				Err:    ErrInvalidChain,
			}
		}

		if anchor != nil && lineNum == anchor.LineCount {
			if res.LastSeq != anchor.LastSeq || res.LastHash != anchor.LastHash {
				return res, false, &VerifyError{
					Line:   lineNum,
					Reason: fmt.Sprintf("anchor mismatch at line %d: expected seq=%d hash=%q, got seq=%d hash=%q", lineNum, anchor.LastSeq, anchor.LastHash, res.LastSeq, res.LastHash),
					Err:    ErrCheckpointMismatch,
				}
			}
			anchorMatched = true
		}

		if rerr == io.EOF {
			break
		}
	}

	if anchor != nil && !anchorMatched {
		return res, false, &VerifyError{
			Line:   res.TotalLines,
			Reason: fmt.Sprintf("log truncated before checkpoint anchor: expected at least %d lines (seq %d), got %d lines (seq %d)", anchor.LineCount, anchor.LastSeq, res.TotalLines, res.LastSeq),
			Err:    ErrCheckpointMismatch,
		}
	}

	res.Valid = true
	return res, trailingNewlineOK, nil
}

func verifyChainedObject(lineNum int, obj map[string]any, chainedCount int, lastSeq uint64, lastHash string) (uint64, string, error) {
	v, ok := parseStrictUint64(obj[fieldChainVersion])
	if !ok {
		return 0, "", &VerifyError{
			Line:   lineNum,
			Reason: fmt.Sprintf("invalid %s: expected integer %d", fieldChainVersion, ChainVersion),
			Err:    ErrInvalidChain,
		}
	}
	if v != ChainVersion {
		return 0, "", &VerifyError{
			Line:   lineNum,
			Reason: fmt.Sprintf("unsupported %s %d (expected %d)", fieldChainVersion, v, ChainVersion),
			Err:    ErrInvalidChain,
		}
	}

	seq, ok := parseStrictUint64(obj[fieldChainSeq])
	if !ok || seq == 0 {
		return 0, "", &VerifyError{
			Line:   lineNum,
			Reason: fmt.Sprintf("invalid %s: expected positive integer", fieldChainSeq),
			Err:    ErrInvalidChain,
		}
	}

	prevHash, ok := obj[fieldPrevHash].(string)
	if !ok {
		return 0, "", &VerifyError{
			Line:   lineNum,
			Reason: fmt.Sprintf("invalid %s: expected string", fieldPrevHash),
			Err:    ErrInvalidChain,
		}
	}

	entryHash, ok := obj[fieldEntryHash].(string)
	if !ok || !isValidSHA256Digest(entryHash) {
		return 0, "", &VerifyError{
			Line:   lineNum,
			Reason: fmt.Sprintf("invalid %s format", fieldEntryHash),
			Err:    ErrInvalidChain,
		}
	}

	expectedSeq := uint64(1)
	expectedPrev := GenesisHash
	if chainedCount > 0 {
		expectedSeq = lastSeq + 1
		expectedPrev = lastHash
	}

	if seq != expectedSeq {
		return 0, "", &VerifyError{
			Line:   lineNum,
			Reason: fmt.Sprintf("%s mismatch: expected %d, got %d", fieldChainSeq, expectedSeq, seq),
			Err:    ErrInvalidChain,
		}
	}

	if prevHash != expectedPrev {
		return 0, "", &VerifyError{
			Line:   lineNum,
			Reason: fmt.Sprintf("%s mismatch: expected %q, got %q", fieldPrevHash, expectedPrev, prevHash),
			Err:    ErrInvalidChain,
		}
	}

	computedHash, err := computeObjectEntryHash(obj)
	if err != nil {
		return 0, "", &VerifyError{
			Line:   lineNum,
			Reason: fmt.Sprintf("canonicalize entry: %v", err),
			Err:    ErrInvalidChain,
		}
	}
	if computedHash != entryHash {
		return 0, "", &VerifyError{
			Line:   lineNum,
			Reason: fmt.Sprintf("%s mismatch: expected %s, computed %s", fieldEntryHash, entryHash, computedHash),
			Err:    ErrInvalidChain,
		}
	}
	return seq, entryHash, nil
}

// ChainWriter appends tamper-evident SHA-256 hash-chained JSONL audit records
// while keeping top-level audit fields ("ts", "kind", "data", etc.) intact.
//
// ChainWriter is safe for concurrent use by multiple goroutines. Sequence and
// tip hash state only advance after the underlying io.Writer write succeeds.
type ChainWriter struct {
	mu       sync.Mutex
	seq      uint64
	lastHash string
}

// NewChainWriter creates a fresh ChainWriter starting at chain_seq 1 with
// prev_hash = GenesisHash.
func NewChainWriter() *ChainWriter {
	return &ChainWriter{
		seq:      0,
		lastHash: GenesisHash,
	}
}

// ResumeChainFromFile verifies the existing audit log at path (if present) and
// returns a ChainWriter positioned to append the next chained record without
// rewriting history.
//
// Behavior by file state:
//   - File does not exist: returns a fresh ChainWriter (seq 0) and nil error.
//   - Empty or pure legacy un-chained file: verifies all legacy lines are
//     valid JSON objects and returns a ChainWriter ready to start chaining at
//     chain_seq = 1, prev_hash = GenesisHash.
//   - Valid chained or mixed legacy+chained file: returns a ChainWriter
//     positioned at LastSeq / LastHash.
//   - Tampered, malformed, or missing-trailing-newline file: fails closed with
//     verification error.
func ResumeChainFromFile(path string) (*ChainWriter, VerifyResult, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return NewChainWriter(), VerifyResult{Valid: true}, nil
		}
		return nil, VerifyResult{}, err
	}
	defer f.Close()
	return ResumeChainFromReader(f)
}

// ResumeChainFromReader verifies r and returns a ChainWriter positioned to
// continue appending from the verified tip. Non-empty streams without a trailing
// '\n' are rejected fail-closed so subsequent line appends cannot merge two
// JSON objects onto the same line.
func ResumeChainFromReader(r io.Reader) (*ChainWriter, VerifyResult, error) {
	res, trailingNewlineOK, err := verifyReader(r, nil)
	if err != nil {
		return nil, res, err
	}
	if !trailingNewlineOK {
		res.Valid = false
		return nil, res, &VerifyError{
			Line:   res.TotalLines,
			Reason: "final JSONL record is missing trailing newline",
			Err:    ErrMalformedJSON,
		}
	}
	cw := NewChainWriter()
	if res.ChainedLines > 0 {
		cw.seq = res.LastSeq
		cw.lastHash = res.LastHash
	}
	return cw, res, nil
}

// State returns the current last committed sequence number and tip hash.
// When no chained entry has been written yet, it returns (0, GenesisHash).
func (cw *ChainWriter) State() (lastSeq uint64, lastHash string) {
	cw.mu.Lock()
	defer cw.mu.Unlock()
	return cw.seq, cw.lastHash
}

// AppendEvent formats {"ts": <UTC RFC3339Nano>, "kind": kind, "data": data},
// chains it onto the writer's sequence, and writes a single JSONL line to w.
func (cw *ChainWriter) AppendEvent(w io.Writer, kind string, data any) (EntryMeta, error) {
	return cw.AppendEventAt(w, time.Now().UTC(), kind, data)
}

// AppendEventAt is like AppendEvent using an explicit timestamp ts.
func (cw *ChainWriter) AppendEventAt(w io.Writer, ts time.Time, kind string, data any) (EntryMeta, error) {
	payload, err := json.Marshal(map[string]any{
		"ts":   ts.UTC().Format(time.RFC3339Nano),
		"kind": kind,
		"data": data,
	})
	if err != nil {
		return EntryMeta{}, err
	}
	return cw.AppendJSON(w, payload)
}

// AppendLine marshals obj (a JSON object map) and appends it as a chained JSONL
// line to w. Reserved chain metadata keys are rejected.
func (cw *ChainWriter) AppendLine(w io.Writer, obj map[string]any) (EntryMeta, error) {
	if obj == nil {
		return EntryMeta{}, errors.New("audit: nil event object")
	}
	payload, err := json.Marshal(obj)
	if err != nil {
		return EntryMeta{}, err
	}
	return cw.AppendJSON(w, payload)
}

// AppendJSON validates rawJSON as a JSON object without duplicate or reserved
// chain keys, attaches chain metadata, and writes the chained JSONL line to w.
func (cw *ChainWriter) AppendJSON(w io.Writer, rawJSON []byte) (EntryMeta, error) {
	if w == nil {
		return EntryMeta{}, errors.New("audit: nil writer")
	}
	cw.mu.Lock()
	defer cw.mu.Unlock()

	meta, err := AppendChainedJSONL(w, cw.seq, cw.lastHash, rawJSON)
	if err != nil {
		return EntryMeta{}, err
	}
	cw.seq = meta.Seq
	cw.lastHash = meta.EntryHash
	return meta, nil
}

// ValidateJSONPayload reports whether payload is a strict JSON object without
// reserved hash-chain metadata fields, matching the input validation performed
// by AppendJSON / FormatChainedLine.
func ValidateJSONPayload(payload []byte) error {
	_, err := validateAndDecodeChainedPayload(payload)
	return err
}

func validateAndDecodeChainedPayload(payload []byte) (map[string]any, error) {
	obj, err := decodeStrictJSONObject(payload)
	if err != nil {
		return nil, &VerifyError{
			Reason: err.Error(),
			Err:    ErrMalformedJSON,
		}
	}
	for _, k := range []string{fieldChainVersion, fieldChainSeq, fieldPrevHash, fieldEntryHash} {
		if _, exists := obj[k]; exists {
			return nil, fmt.Errorf("%w: %s", ErrReservedField, k)
		}
	}
	return obj, nil
}

// FormatChainedLine constructs the next chained JSONL line from prevSeq,
// prevHash, and payload (a JSON object without reserved chain fields) without
// performing any I/O.
func FormatChainedLine(prevSeq uint64, prevHash string, payload []byte) (EntryMeta, error) {
	var effectivePrev string
	if prevSeq == 0 {
		if prevHash != "" && prevHash != GenesisHash {
			return EntryMeta{}, fmt.Errorf("audit: prevHash must be empty or %q when prevSeq == 0, got %q", GenesisHash, prevHash)
		}
		effectivePrev = GenesisHash
	} else {
		if !isValidSHA256Digest(prevHash) {
			return EntryMeta{}, fmt.Errorf("audit: invalid prevHash %q for prevSeq %d", prevHash, prevSeq)
		}
		effectivePrev = prevHash
	}

	obj, err := validateAndDecodeChainedPayload(payload)
	if err != nil {
		return EntryMeta{}, err
	}

	nextSeq := prevSeq + 1
	obj[fieldChainVersion] = ChainVersion
	obj[fieldChainSeq] = nextSeq
	obj[fieldPrevHash] = effectivePrev

	entryHash, err := computeObjectEntryHash(obj)
	if err != nil {
		return EntryMeta{}, err
	}
	obj[fieldEntryHash] = entryHash

	rawLine, err := json.Marshal(obj)
	if err != nil {
		return EntryMeta{}, err
	}
	return EntryMeta{
		Seq:       nextSeq,
		PrevHash:  effectivePrev,
		EntryHash: entryHash,
		RawLine:   rawLine,
	}, nil
}

// AppendChainedJSONL builds a chained JSONL line from prevSeq/prevHash/payload
// and writes it as a single newline-terminated line to w.
func AppendChainedJSONL(w io.Writer, prevSeq uint64, prevHash string, payload []byte) (EntryMeta, error) {
	if w == nil {
		return EntryMeta{}, errors.New("audit: nil writer")
	}
	meta, err := FormatChainedLine(prevSeq, prevHash, payload)
	if err != nil {
		return EntryMeta{}, err
	}
	out := make([]byte, len(meta.RawLine)+1)
	copy(out, meta.RawLine)
	out[len(meta.RawLine)] = '\n'
	n, err := w.Write(out)
	if err != nil {
		return EntryMeta{}, err
	}
	if n != len(out) {
		return EntryMeta{}, io.ErrShortWrite
	}
	return meta, nil
}

func computeObjectEntryHash(obj map[string]any) (string, error) {
	canonMap := make(map[string]any, len(obj))
	for k, v := range obj {
		if k == fieldEntryHash {
			continue
		}
		canonMap[k] = v
	}
	canonical, err := json.Marshal(canonMap)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func decodeStrictJSONObject(line []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	val, err := parseJSONValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after JSON object")
	}
	obj, ok := val.(map[string]any)
	if !ok {
		return nil, errors.New("JSONL line must be a JSON object")
	}
	return obj, nil
}

func parseJSONValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxJSONDepth {
		return nil, errors.New("JSON nesting depth exceeds limit")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			m := make(map[string]any)
			for dec.More() {
				ktok, kerr := dec.Token()
				if kerr != nil {
					return nil, kerr
				}
				key, ok := ktok.(string)
				if !ok {
					return nil, errors.New("JSON object key must be string")
				}
				if _, dup := m[key]; dup {
					return nil, fmt.Errorf("duplicate JSON key %q", key)
				}
				v, verr := parseJSONValue(dec, depth+1)
				if verr != nil {
					return nil, verr
				}
				m[key] = v
			}
			end, eerr := dec.Token()
			if eerr != nil {
				return nil, eerr
			}
			if end != json.Delim('}') {
				return nil, errors.New("expected closing '}'")
			}
			return m, nil
		case '[':
			arr := make([]any, 0)
			for dec.More() {
				v, verr := parseJSONValue(dec, depth+1)
				if verr != nil {
					return nil, verr
				}
				arr = append(arr, v)
			}
			end, eerr := dec.Token()
			if eerr != nil {
				return nil, eerr
			}
			if end != json.Delim(']') {
				return nil, errors.New("expected closing ']'")
			}
			return arr, nil
		default:
			return nil, fmt.Errorf("unexpected JSON delimiter %q", t)
		}
	default:
		return t, nil
	}
}

func parseStrictUint64(v any) (uint64, bool) {
	switch n := v.(type) {
	case json.Number:
		s := n.String()
		if s == "" {
			return 0, false
		}
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return 0, false
			}
		}
		if len(s) > 1 && s[0] == '0' {
			return 0, false
		}
		u, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return 0, false
		}
		return u, true
	case int:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case uint64:
		return n, true
	default:
		return 0, false
	}
}

func isValidSHA256Digest(s string) bool {
	if len(s) != len("sha256:")+64 || !strings.HasPrefix(s, "sha256:") {
		return false
	}
	hexPart := s[len("sha256:"):]
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
