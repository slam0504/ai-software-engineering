package evidence

import "github.com/slam0504/sdlc-workbench/internal/plan"

// Mutation is a single append-only journal entry recording that a task
// applied a content mutation: the CAS digest identifies the mutated
// content (e.g. a patch) so the journal itself stays small while the
// content it references lives in the CAS store (see cas.go).
type Mutation struct {
	MutationID string `json:"mutation_id"` // ULID
	TaskRef    string `json:"task_ref"`    // "P1/T1"
	Digest     string `json:"digest"`      // patch 內容 CAS digest
	CreatedAt  string `json:"created_at"`
}

// ImplementationEvidence is the frozen B5 §5.1(6) schema v1 record type
// ("implementation_evidence") for TaskRun verification runs. It is additive
// and deliberately separate from EvidenceRun (which carries TCA semantics).
type ImplementationEvidence struct {
	SchemaVersion int          `json:"schema_version"`
	EvidenceID    string       `json:"evidence_id"`
	TaskRunID     string       `json:"task_run_id"`
	Kind          string       `json:"kind"` // "test_run"
	PlanCommit    string       `json:"plan_commit"`
	BaseCommit    string       `json:"base_commit"`
	HeadCommit    string       `json:"head_commit"`
	Command       plan.Command `json:"command"`
	CWD           string       `json:"cwd"`
	ExitCode      int          `json:"exit_code"`
	StdoutDigest  string       `json:"stdout_digest"`
	StderrDigest  string       `json:"stderr_digest"`
	StartedAt     string       `json:"started_at"`
	FinishedAt    string       `json:"finished_at"`
	Result        string       `json:"result"` // "green" | "failed" | "error"
}

// ImplementationEvidenceRef pairs an implementation_evidence record's ID
// with its canonical record digest for Gate 3 provenance set verification.
type ImplementationEvidenceRef struct {
	EvidenceID   string `json:"evidence_id"`
	RecordDigest string `json:"record_digest"`
}
