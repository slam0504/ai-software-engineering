package domainspec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type a9FixtureScenario struct {
	SchemaVersion int    `json:"schema_version"`
	ScenarioID    string `json:"scenario_id"`
	Description   string `json:"description"`
	BundleDigest  string `json:"bundle_digest"`
	Approver      struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	} `json:"approver"`
	Subject   string `json:"subject"`
	PlanID    string `json:"plan_id"`
	Artifacts struct {
		SpecFiles      map[string]string `json:"spec_files"`
		RiskPolicyYAML string            `json:"risk_policy_yaml"`
		PermissionYAML string            `json:"permission_yaml"`
		PlanV1YAML     string            `json:"plan_v1_yaml"`
		PlanV2YAML     string            `json:"plan_v2_yaml"`
	} `json:"artifacts"`
	RecordedDigests map[string]string `json:"recorded_digests"`
	JournalTimeline []struct {
		Step             int             `json:"step"`
		Kind             string          `json:"kind"`
		ApprovalID       string          `json:"approval_id"`
		Supersedes       string          `json:"supersedes"`
		BaseCommit       string          `json:"base_commit"`
		PlanDigest       string          `json:"plan_digest"`
		StaleCause       string          `json:"stale_cause"`
		EvidenceRef      string          `json:"evidence_ref"`
		SelectedRiskTier string          `json:"selected_risk_tier"`
		OverrideReason   string          `json:"override_reason"`
		Escalation       *EscalationFact `json:"escalation"`
	} `json:"journal_timeline"`
	CorpusCheckpoints []struct {
		CorpusCaseName        string           `json:"corpus_case_name"`
		FactsDigest           string           `json:"facts_digest"`
		BoundPlanKey          string           `json:"bound_plan_key"`
		CurrentPlanKey        string           `json:"current_plan_key"`
		BaseCommitKey         string           `json:"base_commit_key"`
		PlannerRiskTier       string           `json:"planner_risk_tier"`
		SelectedRiskTier      string           `json:"selected_risk_tier"`
		OverrideReason        string           `json:"override_reason"`
		Escalations           []EscalationFact `json:"escalations"`
		ExpectedTruth         Truth            `json:"expected_truth"`
		ExpectedPrimaryRuleID string           `json:"expected_primary_rule_id"`
		ExpectedOutcome       Outcome          `json:"expected_outcome"`
	} `json:"corpus_checkpoints"`
}

type a9PlanTaskYAML struct {
	ID     string `yaml:"id"`
	Title  string `yaml:"title"`
	Impact struct {
		Contexts []string `yaml:"contexts"`
		Modules  []string `yaml:"modules"`
	} `yaml:"impact"`
	MinimumRiskTier string `yaml:"minimum_risk_tier"`
	PlannerRiskTier string `yaml:"planner_risk_tier"`
}

type a9PlanYAML struct {
	PlanID       string           `yaml:"plan_id"`
	SpecManifest string           `yaml:"spec_manifest"`
	RiskPolicy   string           `yaml:"risk_policy"`
	Tasks        []a9PlanTaskYAML `yaml:"tasks"`
}

type a9RiskRuleYAML struct {
	Match struct {
		Contexts []string `yaml:"contexts"`
		Modules  []string `yaml:"modules"`
	} `yaml:"match"`
	Tier string `yaml:"tier"`
}

type a9RiskPolicyYAML struct {
	Version     int              `yaml:"version"`
	DefaultTier string           `yaml:"default_tier"`
	Rules       []a9RiskRuleYAML `yaml:"rules"`
}

func loadA9FixtureScenario(t *testing.T) a9FixtureScenario {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "a9_fixture", "scenario.json"))
	if err != nil {
		t.Fatalf("read a9 fixture scenario.json: %v", err)
	}
	var s a9FixtureScenario
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		t.Fatalf("decode a9 fixture scenario.json: %v", err)
	}
	if s.SchemaVersion != 1 || s.ScenarioID != "A9" {
		t.Fatalf("unexpected scenario header: version=%d id=%q", s.SchemaVersion, s.ScenarioID)
	}
	if len(s.CorpusCheckpoints) != 3 || len(s.JournalTimeline) != 3 {
		t.Fatalf("unexpected fixture cardinality: checkpoints=%d timeline=%d", len(s.CorpusCheckpoints), len(s.JournalTimeline))
	}
	return s
}

func parseA9PlanYAML(sc a9FixtureScenario, raw []byte) (*PlanFacts, error) {
	var doc a9PlanYAML
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode plan yaml: %w", err)
	}
	if doc.PlanID != sc.PlanID {
		return nil, fmt.Errorf("plan_id = %q, want %q", doc.PlanID, sc.PlanID)
	}
	if wantSpec := sc.RecordedDigests["spec_manifest"]; doc.SpecManifest != wantSpec {
		return nil, fmt.Errorf("plan spec_manifest = %q, want %q", doc.SpecManifest, wantSpec)
	}
	if wantRisk := sc.RecordedDigests["risk_policy"]; doc.RiskPolicy != wantRisk {
		return nil, fmt.Errorf("plan risk_policy = %q, want %q", doc.RiskPolicy, wantRisk)
	}
	if len(doc.Tasks) == 0 {
		return nil, fmt.Errorf("plan yaml contains no tasks")
	}

	tasks := make([]PlanTask, len(doc.Tasks))
	for i, task := range doc.Tasks {
		if task.ID == "" || task.MinimumRiskTier == "" || task.PlannerRiskTier == "" {
			return nil, fmt.Errorf("plan task[%d] missing required fields: %+v", i, task)
		}
		contexts := append([]string(nil), task.Impact.Contexts...)
		if contexts == nil {
			contexts = []string{}
		}
		modules := append([]string(nil), task.Impact.Modules...)
		if modules == nil {
			modules = []string{}
		}
		tasks[i] = PlanTask{
			ID:              task.ID,
			SourceIndex:     i,
			MinimumRiskTier: task.MinimumRiskTier,
			PlannerRiskTier: task.PlannerRiskTier,
			Impact: Impact{
				Contexts: contexts,
				Modules:  modules,
			},
		}
	}
	return &PlanFacts{Tasks: tasks}, nil
}

func parseA9RiskPolicyYAML(raw []byte) (*RiskPolicyFacts, error) {
	var doc a9RiskPolicyYAML
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode risk_policy yaml: %w", err)
	}
	if doc.Version != 1 {
		return nil, fmt.Errorf("risk_policy version = %d, want 1", doc.Version)
	}
	if doc.DefaultTier == "" {
		return nil, fmt.Errorf("risk_policy default_tier is empty")
	}

	rules := make([]RiskRule, len(doc.Rules))
	for i, r := range doc.Rules {
		contexts := append([]string(nil), r.Match.Contexts...)
		if contexts == nil {
			contexts = []string{}
		}
		modules := append([]string(nil), r.Match.Modules...)
		if modules == nil {
			modules = []string{}
		}
		rules[i] = RiskRule{
			Match: Impact{Contexts: contexts, Modules: modules},
			Tier:  r.Tier,
		}
	}
	return &RiskPolicyFacts{
		DefaultTier: doc.DefaultTier,
		Rules:       rules,
	}, nil
}

func buildA9SnapshotFromYAML(
	sc a9FixtureScenario,
	boundPlanYAML, riskPolicyYAML []byte,
	boundPlanDigest, currentPlanDigest, baseCommit, selectedTier, overrideReason string,
	escs []EscalationFact,
) (*FactsSnapshot, error) {
	planFacts, err := parseA9PlanYAML(sc, boundPlanYAML)
	if err != nil {
		return nil, err
	}
	riskPolicyFacts, err := parseA9RiskPolicyYAML(riskPolicyYAML)
	if err != nil {
		return nil, err
	}
	if escs == nil {
		escs = []EscalationFact{}
	}
	specDigest := sc.RecordedDigests["spec_manifest"]
	riskDigest := sc.RecordedDigests["risk_policy"]
	permDigest := sc.RecordedDigests["permission_manifest"]

	return &FactsSnapshot{
		SchemaVersion:   1,
		EvaluationPhase: "decide",
		Decision:        Fact[string]{Presence: Known, Value: strPtr("approved")},
		Reason:          Fact[string]{Presence: Known, Value: strPtr("")},
		Approver: Fact[Approver]{Presence: Known, Value: &Approver{
			Name: sc.Approver.Name, Email: sc.Approver.Email,
		}},
		Entry: Fact[Entry]{Presence: Known, Value: &Entry{
			Exists: true, HasRequest: true, HasRecord: false,
		}},
		Request: Fact[Request]{Presence: Known, Value: &Request{
			Gate:    "gate2",
			Subject: sc.Subject,
			Bindings: []Binding{
				{Kind: "spec_manifest", Role: "", Ref: "spec/", Digest: specDigest},
				{Kind: "plan", Role: "", Ref: "plan/", Digest: boundPlanDigest},
				{Kind: "base_commit", Role: "", Ref: "HEAD", Digest: baseCommit},
				{Kind: "risk_policy", Role: "", Ref: "plan/risk-policy.yaml", Digest: riskDigest},
				{Kind: "permission_manifest", Role: "", Ref: "plan/permissions/", Digest: permDigest},
			},
		}},
		Current: Fact[Current]{Presence: Known, Value: &Current{
			SpecManifest:       specDigest,
			PlanManifest:       currentPlanDigest,
			RiskPolicy:         riskDigest,
			PermissionManifest: permDigest,
		}},
		BaseCommitState: Fact[string]{Presence: Known, Value: strPtr("ok")},
		Plan:            Fact[PlanFacts]{Presence: Known, Value: planFacts},
		RiskPolicy:      Fact[RiskPolicyFacts]{Presence: Known, Value: riskPolicyFacts},
		RiskSelections: Fact[[]RiskSelection]{Presence: Known, Value: &[]RiskSelection{{
			TaskID:           planFacts.Tasks[0].ID,
			SelectedRiskTier: selectedTier,
			OverrideReason:   overrideReason,
		}}},
		Escalations: Fact[[]EscalationFact]{Presence: Known, Value: &escs},
	}, nil
}

func verifyA9CheckpointsFromArtifacts(
	t *testing.T,
	bundle *CompiledBundle,
	sc a9FixtureScenario,
	planYAMLByKey map[string][]byte,
	riskPolicyYAML []byte,
) {
	t.Helper()
	if sc.BundleDigest != bundle.Digest {
		t.Fatalf("fixture bundle_digest %s != live gate2-bundle.yaml digest %s", sc.BundleDigest, bundle.Digest)
	}

	for _, cp := range sc.CorpusCheckpoints {
		t.Run(cp.CorpusCaseName, func(t *testing.T) {
			boundPlan, ok := sc.RecordedDigests[cp.BoundPlanKey]
			if !ok {
				t.Fatalf("unknown bound_plan_key %q", cp.BoundPlanKey)
			}
			curPlan, ok := sc.RecordedDigests[cp.CurrentPlanKey]
			if !ok {
				t.Fatalf("unknown current_plan_key %q", cp.CurrentPlanKey)
			}
			baseCommit, ok := sc.RecordedDigests[cp.BaseCommitKey]
			if !ok {
				t.Fatalf("unknown base_commit_key %q", cp.BaseCommitKey)
			}
			boundPlanYAML, ok := planYAMLByKey[cp.BoundPlanKey]
			if !ok {
				t.Fatalf("missing YAML artifact for %q", cp.BoundPlanKey)
			}

			snap, err := buildA9SnapshotFromYAML(
				sc, boundPlanYAML, riskPolicyYAML,
				boundPlan, curPlan, baseCommit, cp.SelectedRiskTier, cp.OverrideReason, cp.Escalations,
			)
			if err != nil {
				t.Fatalf("buildA9SnapshotFromYAML: %v", err)
			}
			if gotTier := snap.Plan.Value.Tasks[0].PlannerRiskTier; gotTier != cp.PlannerRiskTier {
				t.Fatalf("parsed planner_risk_tier = %q, checkpoint wants %q", gotTier, cp.PlannerRiskTier)
			}
			if err := ValidateFactsSnapshot(snap); err != nil {
				t.Fatalf("ValidateFactsSnapshot: %v", err)
			}
			digest, err := SnapshotDigest(snap)
			if err != nil {
				t.Fatalf("SnapshotDigest: %v", err)
			}
			if digest != cp.FactsDigest {
				t.Fatalf("reconstructed facts_digest = %s, want %s", digest, cp.FactsDigest)
			}

			// Cross-verify against frozen corpus JSON file in testdata/corpus/.
			corpusBytes, err := os.ReadFile(filepath.Join("testdata", "corpus", cp.CorpusCaseName+".json"))
			if err != nil {
				t.Fatalf("read corpus file %s: %v", cp.CorpusCaseName, err)
			}
			corpusCase, err := DecodeCorpusCase(corpusBytes)
			if err != nil {
				t.Fatalf("decode corpus file %s: %v", cp.CorpusCaseName, err)
			}
			if corpusCase.FactsDigest != digest {
				t.Fatalf("corpus %s facts_digest %s != fixture %s", cp.CorpusCaseName, corpusCase.FactsDigest, digest)
			}

			gotCanon, err := CanonicalJSON(snap)
			if err != nil {
				t.Fatalf("canonical fixture snapshot: %v", err)
			}
			wantCanon, err := CanonicalJSON(corpusCase.Snapshot)
			if err != nil {
				t.Fatalf("canonical corpus snapshot: %v", err)
			}
			if !bytes.Equal(gotCanon, wantCanon) {
				t.Fatalf("canonical JSON mismatch for %s:\ngot:  %s\nwant: %s", cp.CorpusCaseName, gotCanon, wantCanon)
			}

			res1, err := Evaluate(bundle, snap, gate2BundleRuntimeCostLimit)
			if err != nil {
				t.Fatalf("Evaluate(1): %v", err)
			}
			res2, err := Evaluate(bundle, snap, gate2BundleRuntimeCostLimit)
			if err != nil {
				t.Fatalf("Evaluate(2): %v", err)
			}
			b1, _ := json.Marshal(res1)
			b2, _ := json.Marshal(res2)
			if !bytes.Equal(b1, b2) {
				t.Fatalf("non-deterministic Evaluate output for %s", cp.CorpusCaseName)
			}

			if res1.Truth != cp.ExpectedTruth || res1.Status != StatusOK {
				t.Fatalf("truth/status = %s/%s, want %s/ok (violations=%+v)",
					res1.Truth, res1.Status, cp.ExpectedTruth, res1.Violations)
			}

			if corpusCase.GoVerdict == nil {
				t.Fatalf("corpus %s missing go_verdict", cp.CorpusCaseName)
			}
			if corpusCase.GoVerdict.Outcome != cp.ExpectedOutcome || corpusCase.GoVerdict.PrimaryRuleID != cp.ExpectedPrimaryRuleID {
				t.Fatalf("corpus go_verdict (%s/%q) != checkpoint (%s/%q)",
					corpusCase.GoVerdict.Outcome, corpusCase.GoVerdict.PrimaryRuleID,
					cp.ExpectedOutcome, cp.ExpectedPrimaryRuleID)
			}
			if corpusCase.GoVerdict.Outcome == OutcomePass {
				shadowRDs := BuildShadowRiskDecisions(snap)
				if !riskDecisionsEqual(shadowRDs, corpusCase.GoVerdict.RiskDecisions) {
					t.Fatalf("BuildShadowRiskDecisions = %+v, corpus go_verdict.risk_decisions = %+v",
						shadowRDs, corpusCase.GoVerdict.RiskDecisions)
				}
			}
			if ok, detail := CompareCase(bundle, snap, res1, *corpusCase.GoVerdict); !ok {
				t.Fatalf("CompareCase against frozen corpus GoVerdict failed for %s: %s", cp.CorpusCaseName, detail)
			}
		})
	}
}

func TestA9FixtureReproducesCorpusWithoutExternalWorkspace(t *testing.T) {
	sc := loadA9FixtureScenario(t)
	bundle := loadGate2Bundle(t)

	planYAMLByKey := map[string][]byte{
		"plan_v1": []byte(sc.Artifacts.PlanV1YAML),
		"plan_v2": []byte(sc.Artifacts.PlanV2YAML),
	}
	verifyA9CheckpointsFromArtifacts(t, bundle, sc, planYAMLByKey, []byte(sc.Artifacts.RiskPolicyYAML))
}

func TestA9FixtureEscalationAndShadowLifecycle(t *testing.T) {
	sc := loadA9FixtureScenario(t)
	bundle := loadGate2Bundle(t)

	plan1 := sc.RecordedDigests["plan_v1"]
	plan2 := sc.RecordedDigests["plan_v2"]
	planV1YAML := []byte(sc.Artifacts.PlanV1YAML)
	planV2YAML := []byte(sc.Artifacts.PlanV2YAML)
	riskPolicyYAML := []byte(sc.Artifacts.RiskPolicyYAML)
	bc1 := sc.RecordedDigests["base_commit_v1"]
	bc2 := sc.RecordedDigests["base_commit_v2"]
	openEsc := *sc.JournalTimeline[1].Escalation
	resolvedEsc := *sc.JournalTimeline[2].Escalation
	overrideReason := sc.JournalTimeline[2].OverrideReason

	build := func(planYAML []byte, bound, cur, bc, selected, reason string, escs []EscalationFact) *FactsSnapshot {
		t.Helper()
		snap, err := buildA9SnapshotFromYAML(sc, planYAML, riskPolicyYAML, bound, cur, bc, selected, reason, escs)
		if err != nil {
			t.Fatalf("buildA9SnapshotFromYAML: %v", err)
		}
		return snap
	}

	t.Run("stale + open escalation: both R11 and R16 hit, R11 wins precedence", func(t *testing.T) {
		snap := build(planV1YAML, plan1, plan2, bc1, "medium", "", []EscalationFact{openEsc})
		res := evalGate2(t, bundle, snap)
		if res.Truth != TruthFalse {
			t.Fatalf("want TruthFalse, got %s", res.Truth)
		}
		distinct := distinctRuleIDs(res.Violations)
		if !distinct["R11"] || !distinct["R16"] || len(distinct) != 2 {
			t.Fatalf("want violations {R11, R16}, got %v", sortedKeys(distinct))
		}
		pv, found := PrimaryViolation(bundle, res)
		if !found || pv.RuleID != "R11" {
			t.Fatalf("want primary R11 (step_rank 6 < R16 step_rank 11), got %+v (found=%v)", pv, found)
		}
	})

	t.Run("fresh bindings + open escalation: R16 blocks", func(t *testing.T) {
		snap := build(planV2YAML, plan2, plan2, bc2, "medium", overrideReason, []EscalationFact{openEsc})
		res := evalGate2(t, bundle, snap)
		if res.Truth != TruthFalse {
			t.Fatalf("want TruthFalse, got %s", res.Truth)
		}
		pv, found := PrimaryViolation(bundle, res)
		if !found || pv.RuleID != "R16" {
			t.Fatalf("want primary R16, got %+v (found=%v)", pv, found)
		}
	})

	t.Run("corrected plan without override_reason: R31 blocks", func(t *testing.T) {
		snap := build(planV2YAML, plan2, plan2, bc2, "medium", "", []EscalationFact{resolvedEsc})
		res := evalGate2(t, bundle, snap)
		if res.Truth != TruthFalse {
			t.Fatalf("want TruthFalse, got %s", res.Truth)
		}
		pv, found := PrimaryViolation(bundle, res)
		if !found || pv.RuleID != "R31" {
			t.Fatalf("want primary R31, got %+v (found=%v)", pv, found)
		}
	})

	t.Run("corrected plan with resolved escalation and override_reason: pass", func(t *testing.T) {
		snap := build(planV2YAML, plan2, plan2, bc2, "medium", overrideReason, []EscalationFact{resolvedEsc})
		res := evalGate2(t, bundle, snap)
		if res.Truth != TruthTrue || res.Status != StatusOK || len(res.Violations) != 0 {
			t.Fatalf("want clean pass after supersede/resolve, got truth=%s status=%s violations=%+v",
				res.Truth, res.Status, res.Violations)
		}
		rds := BuildShadowRiskDecisions(snap)
		if len(rds) != 1 || rds[0].PlannerRiskTier != "high" || rds[0].SelectedRiskTier != "medium" || rds[0].OverrideReason != overrideReason {
			t.Fatalf("unexpected shadow RiskDecisions: %+v", rds)
		}
	})
}

func TestA9FixtureDeterministicSyntheticRepo(t *testing.T) {
	sc := loadA9FixtureScenario(t)
	bundle := loadGate2Bundle(t)

	materialize := func(root string) map[string]string {
		t.Helper()
		write := func(rel, content string) {
			p := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", p, err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatalf("write %s: %v", p, err)
			}
		}
		for rel, content := range sc.Artifacts.SpecFiles {
			write(rel, content)
		}
		write(filepath.Join("plan", "risk-policy.yaml"), sc.Artifacts.RiskPolicyYAML)
		write(filepath.Join("plan", "permissions", "T1.yaml"), sc.Artifacts.PermissionYAML)
		write(filepath.Join("plan", "a9.yaml"), sc.Artifacts.PlanV1YAML)

		hashContent := func(s string) string {
			sum := sha256.Sum256([]byte(s))
			return "sha256:" + hex.EncodeToString(sum[:])
		}
		return map[string]string{
			"spec":        hashContent(sc.Artifacts.SpecFiles["spec/glossary.md"]),
			"risk_policy": hashContent(sc.Artifacts.RiskPolicyYAML),
			"permission":  hashContent(sc.Artifacts.PermissionYAML),
			"plan_v1":     hashContent(sc.Artifacts.PlanV1YAML),
			"plan_v2":     hashContent(sc.Artifacts.PlanV2YAML),
		}
	}

	d1 := materialize(t.TempDir())
	d2 := materialize(t.TempDir())
	for k, v := range d1 {
		if d2[k] != v {
			t.Fatalf("non-deterministic artifact digest for %s: %s != %s", k, v, d2[k])
		}
	}
	if d1["plan_v1"] == d1["plan_v2"] {
		t.Fatal("plan_v1 and plan_v2 fixture payloads must differ")
	}

	// If git is available, also verify self-contained 2-commit repo replay in TempDir
	// by reading committed YAML artifacts back from git and reconstructing FactsSnapshots.
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not found; skipping optional temp-repo commit check")
	}

	repo := t.TempDir()
	materialize(repo)
	runGitRaw := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(gitBin, append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=a9-fixture",
			"GIT_AUTHOR_EMAIL=a9@fixture.local",
			"GIT_AUTHOR_DATE=2026-08-27T00:00:00Z",
			"GIT_COMMITTER_NAME=a9-fixture",
			"GIT_COMMITTER_EMAIL=a9@fixture.local",
			"GIT_COMMITTER_DATE=2026-08-27T00:00:00Z",
		)
		out, gerr := cmd.CombinedOutput()
		if gerr != nil {
			t.Fatalf("git %v failed: %v\n%s", args, gerr, out)
		}
		return out
	}
	runGit := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(string(runGitRaw(args...)))
	}

	runGit("init")
	runGit("add", ".")
	runGit("commit", "-m", "a9 stage 1 initial approved")
	c1 := runGit("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(repo, "plan", "a9.yaml"), []byte(sc.Artifacts.PlanV2YAML), 0o644); err != nil {
		t.Fatalf("write plan v2: %v", err)
	}
	runGit("add", "plan/a9.yaml")
	runGit("commit", "-m", "a9 stage 3 corrected planner tier high")
	c2 := runGit("rev-parse", "HEAD")

	if c1 == c2 {
		t.Fatalf("expected two distinct deterministic fixture commits, got %s", c1)
	}
	c1PlanBytes := runGitRaw("show", c1+":plan/a9.yaml")
	c2PlanBytes := runGitRaw("show", c2+":plan/a9.yaml")
	riskPolicyBytes := runGitRaw("show", c2+":plan/risk-policy.yaml")
	if string(c1PlanBytes) != sc.Artifacts.PlanV1YAML {
		t.Fatalf("git show c1:plan/a9.yaml mismatch:\ngot:\n%s\nwant:\n%s", c1PlanBytes, sc.Artifacts.PlanV1YAML)
	}
	if string(c2PlanBytes) != sc.Artifacts.PlanV2YAML {
		t.Fatalf("git show c2:plan/a9.yaml mismatch:\ngot:\n%s\nwant:\n%s", c2PlanBytes, sc.Artifacts.PlanV2YAML)
	}
	if string(riskPolicyBytes) != sc.Artifacts.RiskPolicyYAML {
		t.Fatalf("git show c2:plan/risk-policy.yaml mismatch:\ngot:\n%s\nwant:\n%s", riskPolicyBytes, sc.Artifacts.RiskPolicyYAML)
	}

	t.Run("replay_from_repo_commits", func(t *testing.T) {
		verifyA9CheckpointsFromArtifacts(t, bundle, sc, map[string][]byte{
			"plan_v1": c1PlanBytes,
			"plan_v2": c2PlanBytes,
		}, riskPolicyBytes)
	})
}

func TestA9FixtureDetectsArtifactCheckpointDrift(t *testing.T) {
	sc := loadA9FixtureScenario(t)
	bundle := loadGate2Bundle(t)

	t.Run("mutating planner_risk_tier in both plan versions while preserving other diffs fails verification", func(t *testing.T) {
		mutV1 := strings.Replace(sc.Artifacts.PlanV1YAML, "planner_risk_tier: medium", "planner_risk_tier: low", 1)
		mutV2 := strings.Replace(sc.Artifacts.PlanV2YAML, "planner_risk_tier: high", "planner_risk_tier: low", 1)
		mutV2 = strings.Replace(mutV2, "title: Walking skeleton gate journal append", "title: Walking skeleton gate journal append v2", 1)
		if mutV1 == sc.Artifacts.PlanV1YAML || mutV2 == sc.Artifacts.PlanV2YAML || mutV1 == mutV2 {
			t.Fatalf("test setup failed to create distinct mutated plans")
		}
		planByKey := map[string][]byte{
			"plan_v1": []byte(mutV1),
			"plan_v2": []byte(mutV2),
		}

		for _, cp := range sc.CorpusCheckpoints {
			snap, err := buildA9SnapshotFromYAML(
				sc,
				planByKey[cp.BoundPlanKey],
				[]byte(sc.Artifacts.RiskPolicyYAML),
				sc.RecordedDigests[cp.BoundPlanKey],
				sc.RecordedDigests[cp.CurrentPlanKey],
				sc.RecordedDigests[cp.BaseCommitKey],
				cp.SelectedRiskTier,
				cp.OverrideReason,
				cp.Escalations,
			)
			if err != nil {
				t.Fatalf("unexpected parse error for %s: %v", cp.CorpusCaseName, err)
			}
			if snap.Plan.Value.Tasks[0].PlannerRiskTier == cp.PlannerRiskTier {
				t.Fatalf("%s: expected parsed planner_risk_tier to diverge from checkpoint %q", cp.CorpusCaseName, cp.PlannerRiskTier)
			}
			digest, err := SnapshotDigest(snap)
			if err != nil {
				t.Fatalf("SnapshotDigest(%s): %v", cp.CorpusCaseName, err)
			}
			if digest == cp.FactsDigest {
				t.Fatalf("%s: mutated YAML unexpectedly produced identical facts_digest %s", cp.CorpusCaseName, digest)
			}

			corpusBytes, err := os.ReadFile(filepath.Join("testdata", "corpus", cp.CorpusCaseName+".json"))
			if err != nil {
				t.Fatalf("read corpus %s: %v", cp.CorpusCaseName, err)
			}
			corpusCase, err := DecodeCorpusCase(corpusBytes)
			if err != nil {
				t.Fatalf("decode corpus %s: %v", cp.CorpusCaseName, err)
			}
			if corpusCase.FactsDigest == digest {
				t.Fatalf("%s: mutated YAML unexpectedly matched corpus facts_digest %s", cp.CorpusCaseName, digest)
			}

			if corpusCase.GoVerdict == nil {
				t.Fatalf("%s: corpus missing go_verdict", cp.CorpusCaseName)
			}
			if cp.ExpectedOutcome == OutcomePass {
				res, err := Evaluate(bundle, snap, gate2BundleRuntimeCostLimit)
				if err != nil {
					t.Fatalf("Evaluate(%s): %v", cp.CorpusCaseName, err)
				}
				if ok, _ := CompareCase(bundle, snap, res, *corpusCase.GoVerdict); ok {
					t.Fatalf("%s: expected CompareCase against frozen GoVerdict to fail on mutated YAML", cp.CorpusCaseName)
				}
			}
		}
	})

	t.Run("swapping planner_risk_tier across versions fails GoVerdict RiskDecisions even when tiers remain valid", func(t *testing.T) {
		mutV1 := strings.Replace(sc.Artifacts.PlanV1YAML, "planner_risk_tier: medium", "planner_risk_tier: high", 1)
		mutV2 := strings.Replace(sc.Artifacts.PlanV2YAML, "planner_risk_tier: high", "planner_risk_tier: medium", 1)
		planByKey := map[string][]byte{
			"plan_v1": []byte(mutV1),
			"plan_v2": []byte(mutV2),
		}

		for _, cp := range sc.CorpusCheckpoints {
			if cp.ExpectedOutcome != OutcomePass {
				continue
			}
			snap, err := buildA9SnapshotFromYAML(
				sc,
				planByKey[cp.BoundPlanKey],
				[]byte(sc.Artifacts.RiskPolicyYAML),
				sc.RecordedDigests[cp.BoundPlanKey],
				sc.RecordedDigests[cp.CurrentPlanKey],
				sc.RecordedDigests[cp.BaseCommitKey],
				cp.SelectedRiskTier,
				cp.OverrideReason,
				cp.Escalations,
			)
			if err != nil {
				t.Fatalf("buildA9SnapshotFromYAML(%s): %v", cp.CorpusCaseName, err)
			}
			corpusBytes, err := os.ReadFile(filepath.Join("testdata", "corpus", cp.CorpusCaseName+".json"))
			if err != nil {
				t.Fatalf("read corpus %s: %v", cp.CorpusCaseName, err)
			}
			corpusCase, err := DecodeCorpusCase(corpusBytes)
			if err != nil {
				t.Fatalf("decode corpus %s: %v", cp.CorpusCaseName, err)
			}
			if corpusCase.GoVerdict == nil {
				t.Fatalf("%s: corpus missing go_verdict", cp.CorpusCaseName)
			}
			res, err := Evaluate(bundle, snap, gate2BundleRuntimeCostLimit)
			if err != nil {
				t.Fatalf("Evaluate(%s): %v", cp.CorpusCaseName, err)
			}
			if ok, _ := CompareCase(bundle, snap, res, *corpusCase.GoVerdict); ok {
				t.Fatalf("%s: expected CompareCase to detect swapped planner_risk_tier against frozen GoVerdict", cp.CorpusCaseName)
			}
		}
	})

	t.Run("mismatched plan_id, spec_manifest, or risk_policy metadata fails parse loudly", func(t *testing.T) {
		cases := []struct {
			name string
			old  string
			new  string
		}{
			{"plan_id mismatch", "plan_id: a9", "plan_id: wrong-plan"},
			{"spec_manifest mismatch", "spec_manifest: " + sc.RecordedDigests["spec_manifest"], "spec_manifest: sha256:0000"},
			{"risk_policy mismatch", "risk_policy: " + sc.RecordedDigests["risk_policy"], "risk_policy: sha256:0000"},
		}
		for _, tc := range cases {
			mut := strings.Replace(sc.Artifacts.PlanV1YAML, tc.old, tc.new, 1)
			if mut == sc.Artifacts.PlanV1YAML {
				t.Fatalf("%s: replacement had no effect", tc.name)
			}
			_, err := buildA9SnapshotFromYAML(
				sc, []byte(mut), []byte(sc.Artifacts.RiskPolicyYAML),
				sc.RecordedDigests["plan_v1"], sc.RecordedDigests["plan_v1"], sc.RecordedDigests["base_commit_v1"],
				"medium", "", nil,
			)
			if err == nil {
				t.Fatalf("%s: expected error from buildA9SnapshotFromYAML, got nil", tc.name)
			}
		}
	})

	t.Run("mutated risk_policy_yaml default_tier drifts from checkpoint digest", func(t *testing.T) {
		mutPolicy := strings.Replace(sc.Artifacts.RiskPolicyYAML, "default_tier: medium", "default_tier: high", 1)
		cp := sc.CorpusCheckpoints[0]
		snap, err := buildA9SnapshotFromYAML(
			sc, []byte(sc.Artifacts.PlanV1YAML), []byte(mutPolicy),
			sc.RecordedDigests[cp.BoundPlanKey], sc.RecordedDigests[cp.CurrentPlanKey], sc.RecordedDigests[cp.BaseCommitKey],
			cp.SelectedRiskTier, cp.OverrideReason, cp.Escalations,
		)
		if err != nil {
			t.Fatalf("buildA9SnapshotFromYAML: %v", err)
		}
		digest, err := SnapshotDigest(snap)
		if err != nil {
			t.Fatalf("SnapshotDigest: %v", err)
		}
		if digest == cp.FactsDigest {
			t.Fatalf("mutated risk_policy_yaml unexpectedly produced identical facts_digest %s", digest)
		}
	})
}
