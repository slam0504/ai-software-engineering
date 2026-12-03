package taskrun

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"
)

var (
	reULID   = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
	reSHA256 = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	reGitOID = regexp.MustCompile(`^[0-9a-f]{40}$|^[0-9a-f]{64}$`)
)

// CanonicalJSON serializes TaskRunPayloadV1 in the exact field and nested key
// order frozen by B5 §2.3, omitting snapshot_digest.
func CanonicalJSON(p TaskRunPayloadV1) ([]byte, error) {
	if err := validatePayloadV1(p); err != nil {
		return nil, err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("taskrun: marshal payload: %w", err)
	}
	return b, nil
}

// ComputeSnapshotDigest computes "sha256:" + hex(sha256(CanonicalJSON(p))).
func ComputeSnapshotDigest(p TaskRunPayloadV1) (string, error) {
	b, err := CanonicalJSON(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// BuildSnapshot validates p, computes snapshot_digest, and returns a Snapshot.
func BuildSnapshot(p TaskRunPayloadV1) (Snapshot, error) {
	d, err := ComputeSnapshotDigest(p)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{
		TaskRunPayloadV1: p,
		SnapshotDigest:   d,
	}, nil
}

// DecodeTaskRunPayloadStrict strictly decodes a JSON TaskRunPayloadV1, rejecting
// unknown fields (including inside nested approval/evidence objects), trailing
// tokens, schema_version != 1, or missing/malformed required fields (B5 §2.3).
func DecodeTaskRunPayloadStrict(raw []byte) (TaskRunPayloadV1, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var p TaskRunPayloadV1
	if err := dec.Decode(&p); err != nil {
		return TaskRunPayloadV1{}, fmt.Errorf("taskrun: strict decode payload: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return TaskRunPayloadV1{}, errors.New("taskrun: strict decode payload: trailing data")
	}
	if err := validatePayloadV1(p); err != nil {
		return TaskRunPayloadV1{}, err
	}
	return p, nil
}

// DecodeSnapshotStrict strictly decodes a Snapshot and verifies that its
// snapshot_digest matches ComputeSnapshotDigest(TaskRunPayloadV1).
func DecodeSnapshotStrict(raw []byte) (Snapshot, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var s Snapshot
	if err := dec.Decode(&s); err != nil {
		return Snapshot{}, fmt.Errorf("taskrun: strict decode snapshot: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return Snapshot{}, errors.New("taskrun: strict decode snapshot: trailing data")
	}
	if err := validateSnapshot(s); err != nil {
		return Snapshot{}, err
	}
	return s, nil
}

func validateSnapshot(s Snapshot) error {
	want, err := ComputeSnapshotDigest(s.TaskRunPayloadV1)
	if err != nil {
		return err
	}
	if !reSHA256.MatchString(s.SnapshotDigest) {
		return fmt.Errorf("%w: malformed snapshot_digest %q", ErrSnapshotDigestMismatch, s.SnapshotDigest)
	}
	if s.SnapshotDigest != want {
		return fmt.Errorf("%w: got %s, computed %s", ErrSnapshotDigestMismatch, s.SnapshotDigest, want)
	}
	return nil
}

func validatePayloadV1(p TaskRunPayloadV1) error {
	if p.SchemaVersion != 1 {
		return fmt.Errorf("taskrun: schema_version must be 1, got %d", p.SchemaVersion)
	}
	if !reULID.MatchString(p.TaskRunID) {
		return fmt.Errorf("taskrun: task_run_id %q must be a valid ULID", p.TaskRunID)
	}
	if p.PlanID == "" || p.TaskID == "" {
		return errors.New("taskrun: plan_id and task_id are required")
	}
	if err := validateApprovalRef("gate1_approval", p.Gate1Approval); err != nil {
		return err
	}
	if err := validateApprovalRef("gate2_approval", p.Gate2Approval); err != nil {
		return err
	}
	switch p.SelectedRiskTier {
	case "low", "medium", "high":
	default:
		return fmt.Errorf("taskrun: invalid selected_risk_tier %q", p.SelectedRiskTier)
	}
	if !reSHA256.MatchString(p.PermissionManifestDigest) {
		return fmt.Errorf("taskrun: malformed permission_manifest_digest %q", p.PermissionManifestDigest)
	}
	if err := validateApprovalRef("tca_approval", p.TCAApproval); err != nil {
		return err
	}
	if err := validateEvidenceRef("expected_red_evidence", p.ExpectedRedEvidence); err != nil {
		return err
	}
	if err := validateEvidenceRef("negative_control_evidence", p.NegativeControlEvidence); err != nil {
		return err
	}
	if !reSHA256.MatchString(p.OracleSurfaceDigest) {
		return fmt.Errorf("taskrun: malformed oracle_surface_digest %q", p.OracleSurfaceDigest)
	}
	if !reGitOID.MatchString(p.TestCommit) {
		return fmt.Errorf("taskrun: malformed test_commit OID %q", p.TestCommit)
	}
	if !reGitOID.MatchString(p.ImplementationBaseCommit) {
		return fmt.Errorf("taskrun: malformed implementation_base_commit OID %q", p.ImplementationBaseCommit)
	}
	if p.CreatedAt == "" {
		return errors.New("taskrun: created_at is required")
	}
	if _, err := time.Parse(time.RFC3339Nano, p.CreatedAt); err != nil {
		return fmt.Errorf("taskrun: created_at must be RFC3339Nano: %w", err)
	}
	return nil
}

func validateApprovalRef(field string, r ApprovalRef) error {
	if r.ApprovalID == "" {
		return fmt.Errorf("taskrun: %s.approval_id is required", field)
	}
	if !reSHA256.MatchString(r.RecordDigest) {
		return fmt.Errorf("taskrun: %s.record_digest malformed: %q", field, r.RecordDigest)
	}
	return nil
}

func validateEvidenceRef(field string, r EvidenceRef) error {
	if r.EvidenceID == "" {
		return fmt.Errorf("taskrun: %s.evidence_id is required", field)
	}
	if !reSHA256.MatchString(r.EvidenceRunDigest) {
		return fmt.Errorf("taskrun: %s.evidence_run_digest malformed: %q", field, r.EvidenceRunDigest)
	}
	return nil
}
