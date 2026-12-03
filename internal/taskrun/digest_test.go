package taskrun

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func samplePayload() TaskRunPayloadV1 {
	d := "sha256:" + strings.Repeat("a", 64)
	oid := strings.Repeat("b", 40)
	return TaskRunPayloadV1{
		SchemaVersion:            1,
		TaskRunID:                "01ARZ3NDEKTSV4RRFFQ69G5FAV",
		PlanID:                   "P1",
		TaskID:                   "T1",
		Gate1Approval:            ApprovalRef{ApprovalID: "G1_1", RecordDigest: d},
		Gate2Approval:            ApprovalRef{ApprovalID: "G2_1", RecordDigest: d},
		SelectedRiskTier:         "medium",
		PermissionManifestDigest: d,
		TCAApproval:              ApprovalRef{ApprovalID: "TCA_1", RecordDigest: d},
		ExpectedRedEvidence:      EvidenceRef{EvidenceID: "EV_RED", EvidenceRunDigest: d},
		NegativeControlEvidence:  EvidenceRef{EvidenceID: "EV_NEG", EvidenceRunDigest: d},
		OracleSurfaceDigest:      d,
		TestCommit:               oid,
		ImplementationBaseCommit: oid,
		CreatedAt:                "2026-08-28T00:00:00Z",
	}
}

func TestCanonicalJSONKeyOrderAndSnapshotDigest(t *testing.T) {
	p := samplePayload()
	raw, err := CanonicalJSON(p)
	if err != nil {
		t.Fatalf("CanonicalJSON: %v", err)
	}
	s := string(raw)
	if strings.Contains(s, "snapshot_digest") {
		t.Fatalf("canonical preimage must omit snapshot_digest: %s", s)
	}

	// Verify exact top-level key order per B5 §2.3.
	topKeys := []string{
		`"schema_version":`,
		`"task_run_id":`,
		`"plan_id":`,
		`"task_id":`,
		`"gate1_approval":{`,
		`"gate2_approval":{`,
		`"selected_risk_tier":`,
		`"permission_manifest_digest":`,
		`"tca_approval":{`,
		`"expected_red_evidence":{`,
		`"negative_control_evidence":{`,
		`"oracle_surface_digest":`,
		`"test_commit":`,
		`"implementation_base_commit":`,
		`"created_at":`,
	}
	prev := -1
	for _, k := range topKeys {
		idx := strings.Index(s, k)
		if idx <= prev {
			t.Fatalf("key %s out of order (idx=%d <= prev=%d) in %s", k, idx, prev, s)
		}
		prev = idx
	}

	// Verify nested key order for approval_ref and evidence_ref.
	g1Idx := strings.Index(s, `"gate1_approval":{`)
	g1Sub := s[g1Idx : g1Idx+120]
	if strings.Index(g1Sub, `"approval_id":`) > strings.Index(g1Sub, `"record_digest":`) {
		t.Fatalf("approval_ref nested key order wrong: %s", g1Sub)
	}
	redIdx := strings.Index(s, `"expected_red_evidence":{`)
	redSub := s[redIdx : redIdx+140]
	if strings.Index(redSub, `"evidence_id":`) > strings.Index(redSub, `"evidence_run_digest":`) {
		t.Fatalf("evidence_ref nested key order wrong: %s", redSub)
	}

	snap, err := BuildSnapshot(p)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	want := "sha256:" + hex.EncodeToString(sum[:])
	if snap.SnapshotDigest != want {
		t.Fatalf("snapshot_digest got %s, want %s", snap.SnapshotDigest, want)
	}
}

func TestStrictDecodeRejectsUnknownFieldsAndBadVersions(t *testing.T) {
	p := samplePayload()
	raw, err := CanonicalJSON(p)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := DecodeTaskRunPayloadStrict(raw); err != nil {
		t.Fatalf("valid payload rejected: %v", err)
	}

	// Unknown top-level field
	withTopUnknown := strings.Replace(string(raw), `"plan_id":"P1"`, `"plan_id":"P1","extra":1`, 1)
	if _, err := DecodeTaskRunPayloadStrict([]byte(withTopUnknown)); err == nil {
		t.Fatal("expected rejection for unknown top-level field")
	}

	// Unknown nested field inside gate1_approval
	withNestedUnknown := strings.Replace(string(raw), `"approval_id":"G1_1"`, `"approval_id":"G1_1","bogus":"x"`, 1)
	if _, err := DecodeTaskRunPayloadStrict([]byte(withNestedUnknown)); err == nil {
		t.Fatal("expected rejection for unknown nested field")
	}

	// schema_version != 1
	badVer := strings.Replace(string(raw), `"schema_version":1`, `"schema_version":2`, 1)
	if _, err := DecodeTaskRunPayloadStrict([]byte(badVer)); err == nil {
		t.Fatal("expected rejection for schema_version != 1")
	}

	// Trailing JSON token
	if _, err := DecodeTaskRunPayloadStrict(append(raw, []byte(` {}`)...)); err == nil {
		t.Fatal("expected rejection for trailing JSON object")
	}

	// Snapshot digest mismatch
	badSnap := `{"schema_version":1,"task_run_id":"01ARZ3NDEKTSV4RRFFQ69G5FAV","plan_id":"P1","task_id":"T1",` +
		`"gate1_approval":{"approval_id":"G1_1","record_digest":"sha256:` + strings.Repeat("a", 64) + `"},` +
		`"gate2_approval":{"approval_id":"G2_1","record_digest":"sha256:` + strings.Repeat("a", 64) + `"},` +
		`"selected_risk_tier":"medium","permission_manifest_digest":"sha256:` + strings.Repeat("a", 64) + `",` +
		`"tca_approval":{"approval_id":"TCA_1","record_digest":"sha256:` + strings.Repeat("a", 64) + `"},` +
		`"expected_red_evidence":{"evidence_id":"EV_RED","evidence_run_digest":"sha256:` + strings.Repeat("a", 64) + `"},` +
		`"negative_control_evidence":{"evidence_id":"EV_NEG","evidence_run_digest":"sha256:` + strings.Repeat("a", 64) + `"},` +
		`"oracle_surface_digest":"sha256:` + strings.Repeat("a", 64) + `",` +
		`"test_commit":"` + strings.Repeat("b", 40) + `","implementation_base_commit":"` + strings.Repeat("b", 40) + `",` +
		`"created_at":"2026-08-28T00:00:00Z","snapshot_digest":"sha256:` + strings.Repeat("f", 64) + `"}`
	if _, err := DecodeSnapshotStrict([]byte(badSnap)); !errors.Is(err, ErrSnapshotDigestMismatch) {
		t.Fatalf("expected ErrSnapshotDigestMismatch, got %v", err)
	}
}
