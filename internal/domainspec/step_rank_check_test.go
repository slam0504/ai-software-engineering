package domainspec

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func loadProductionSources(t *testing.T) ProductionSources {
	t.Helper()
	read := func(rel string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "..", rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return b
	}
	return ProductionSources{
		AppGateGo:     read("app_gate.go"),
		GateServiceGo: read(filepath.Join("internal", "gate", "service.go")),
		Gate2PolicyGo: read(filepath.Join("internal", "gatepolicy", "gate2.go")),
	}
}

func loadRawGate2Bundle(t *testing.T) *Bundle {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "gate2-bundle.yaml"))
	if err != nil {
		t.Fatalf("read gate2-bundle.yaml: %v", err)
	}
	var b Bundle
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&b); err != nil {
		t.Fatalf("decode gate2-bundle.yaml: %v", err)
	}
	return &b
}

func TestStepRankCrossCheckLiveBundleAndProductionAST(t *testing.T) {
	compiled := loadGate2Bundle(t)
	sources := loadProductionSources(t)

	report, err := CrossCheckCompiledBundlePrecedence(compiled, sources)
	if err != nil {
		t.Fatalf("CrossCheckCompiledBundlePrecedence failed: %v", err)
	}
	if report.VerifiedRuleCount != len(compiled.Rules) {
		t.Fatalf("VerifiedRuleCount = %d, want %d", report.VerifiedRuleCount, len(compiled.Rules))
	}
	if len(report.SubmitChain) != 5 {
		t.Fatalf("SubmitChain len = %d, want 5: %v", len(report.SubmitChain), report.SubmitChain)
	}
	if len(report.DecideChain) != 20 {
		t.Fatalf("DecideChain len = %d, want 20: %v", len(report.DecideChain), report.DecideChain)
	}
	if !strings.HasPrefix(report.ASTFingerprint, "sha256:") || len(report.ASTFingerprint) != 7+64 {
		t.Fatalf("unexpected ASTFingerprint %q", report.ASTFingerprint)
	}
}

func TestStepRankCrossCheckDetectsBundleDrift(t *testing.T) {
	base := loadRawGate2Bundle(t)
	sources := loadProductionSources(t)

	cloneBundle := func() *Bundle {
		cp := *base
		cp.RequiredKinds = append([]RequiredKind(nil), base.RequiredKinds...)
		cp.Rules = append([]Rule(nil), base.Rules...)
		return &cp
	}
	findRule := func(b *Bundle, id string) *Rule {
		for i := range b.Rules {
			if b.Rules[i].ID == id {
				return &b.Rules[i]
			}
		}
		t.Fatalf("rule %q not found", id)
		return nil
	}

	t.Run("swapped step_rank R11 and R12", func(t *testing.T) {
		b := cloneBundle()
		r11 := findRule(b, "R11")
		r12 := findRule(b, "R12")
		r11.StepRank, r12.StepRank = r12.StepRank, r11.StepRank
		if _, err := CrossCheckBundlePrecedence(b, sources); err == nil {
			t.Fatal("expected error when R11 and R12 step_rank are swapped")
		}
	})

	t.Run("swapped check_rank R30 and R31", func(t *testing.T) {
		b := cloneBundle()
		r30 := findRule(b, "R30")
		r31 := findRule(b, "R31")
		r30.CheckRank, r31.CheckRank = r31.CheckRank, r30.CheckRank
		if _, err := CrossCheckBundlePrecedence(b, sources); err == nil {
			t.Fatal("expected error when R30 and R31 check_rank are swapped")
		}
	})

	t.Run("stage drift R24 moved from pre_loop to none", func(t *testing.T) {
		b := cloneBundle()
		r24 := findRule(b, "R24")
		r24.Stage = "none"
		if _, err := CrossCheckBundlePrecedence(b, sources); err == nil {
			t.Fatal("expected error when R24 stage drifts from pre_loop")
		}
	})

	t.Run("BuildDecision step_rank mismatch R26 != R24", func(t *testing.T) {
		b := cloneBundle()
		r26 := findRule(b, "R26")
		r26.StepRank = 99
		if _, err := CrossCheckBundlePrecedence(b, sources); err == nil {
			t.Fatal("expected error when R26 step_rank diverges from R24")
		}
	})

	t.Run("unanchored rank collision R1 and R2", func(t *testing.T) {
		b := cloneBundle()
		r1 := findRule(b, "R1")
		r2 := findRule(b, "R2")
		r2.StepRank = r1.StepRank
		if _, err := CrossCheckBundlePrecedence(b, sources); err == nil {
			t.Fatal("expected error on rank collision between R1 and R2")
		}
	})

	t.Run("reordered required_kinds", func(t *testing.T) {
		b := cloneBundle()
		b.RequiredKinds[0], b.RequiredKinds[1] = b.RequiredKinds[1], b.RequiredKinds[0]
		if _, err := CrossCheckBundlePrecedence(b, sources); err == nil {
			t.Fatal("expected error when required_kinds order drifts")
		}
	})

	t.Run("unmapped extra rule", func(t *testing.T) {
		b := cloneBundle()
		b.Rules = append(b.Rules, Rule{
			ID: "R99", Phase: "decide", When: "false", Effect: "deny",
			Target: "decision.eligibility", StepRank: 99, Stage: "none",
		})
		if _, err := CrossCheckBundlePrecedence(b, sources); err == nil {
			t.Fatal("expected error when unmapped rule R99 is added")
		}
	})

	t.Run("missing production rule", func(t *testing.T) {
		b := cloneBundle()
		b.Rules = b.Rules[:len(b.Rules)-1]
		if _, err := CrossCheckBundlePrecedence(b, sources); err == nil {
			t.Fatal("expected error when a production rule is removed")
		}
	})
}

func TestStepRankCrossCheckDetectsProductionASTDrift(t *testing.T) {
	rawBundle := loadRawGate2Bundle(t)
	baseSources := loadProductionSources(t)

	mustReplace := func(t *testing.T, src []byte, oldStr, newStr string) []byte {
		t.Helper()
		s := string(src)
		if !strings.Contains(s, oldStr) {
			t.Fatalf("snippet %q not found in source", oldStr)
		}
		return []byte(strings.Replace(s, oldStr, newStr, 1))
	}

	t.Run("gateDecide moves escalation check before PrepareDecision", func(t *testing.T) {
		mut := baseSources
		mut.AppGateGo = []byte(`package main
func (a *App) gateDecide() {
	a.gitIdentity()
	a.escBlockingForLocked("workspace")
	svc.PrepareDecision("id", "approved", "", nil, nil)
}
`)
		if _, err := CrossCheckBundlePrecedence(rawBundle, mut); err == nil {
			t.Fatal("expected AST drift error when escBlockingForLocked precedes PrepareDecision")
		}
	})

	t.Run("PrepareDecision swaps ErrNotPending before ErrRejectNeedsReason", func(t *testing.T) {
		mut := baseSources
		mut.GateServiceGo = mustReplace(t, baseSources.GateServiceGo,
			`if decision == "rejected" && reason == "" {
		return PreparedDecision{}, ErrRejectNeedsReason
	}`,
			`if decision == "rejected" && reason == "" {
		_ = ErrNotPending
		return PreparedDecision{}, ErrRejectNeedsReason
	}`)
		if _, err := CrossCheckBundlePrecedence(rawBundle, mut); err == nil {
			t.Fatal("expected AST drift error when ErrNotPending precedes ErrRejectNeedsReason")
		}
	})

	t.Run("ReconcileBindings puts base_commit missing before manifest changed", func(t *testing.T) {
		mut := baseSources
		mut.Gate2PolicyGo = mustReplace(t, baseSources.Gate2PolicyGo,
			`causes = append(causes, gate.StaleCause{Cause: c.kind + " changed", EvidenceRef: cur})`,
			`causes = append(causes, gate.StaleCause{Cause: "base_commit missing", EvidenceRef: cur})`)
		if _, err := CrossCheckBundlePrecedence(rawBundle, mut); err == nil {
			t.Fatal("expected AST drift error when base_commit missing precedes manifest changed")
		}
	})

	t.Run("BuildDecision swaps R31 before R30 inside task loop", func(t *testing.T) {
		mut := baseSources
		r30Block := `if selRank < minRank {
			return nil, fmt.Errorf("gatepolicy: task %q: selected_risk_tier %q below minimum_risk_tier %q", t.ID, sel.SelectedRiskTier, minimum)
		}`
		r31Block := `if selRank < plannerRank && sel.OverrideReason == "" {
			return nil, fmt.Errorf("gatepolicy: task %q: selected_risk_tier %q below planner_risk_tier %q requires override_reason", t.ID, sel.SelectedRiskTier, t.PlannerRiskTier)
		}`
		combined := r30Block + "\n\t\t" + r31Block
		swapped := r31Block + "\n\t\t" + r30Block
		mut.Gate2PolicyGo = mustReplace(t, baseSources.Gate2PolicyGo, combined, swapped)
		if _, err := CrossCheckBundlePrecedence(rawBundle, mut); err == nil {
			t.Fatal("expected AST drift error when R31 precedes R30 in task loop")
		}
	})

	t.Run("gate2BindingReqs reordered", func(t *testing.T) {
		mut := baseSources
		mut.Gate2PolicyGo = mustReplace(t, baseSources.Gate2PolicyGo,
			`{kind: "spec_manifest", digestRe: reSHA256},
	{kind: "plan", digestRe: reSHA256},`,
			`{kind: "plan", digestRe: reSHA256},
	{kind: "spec_manifest", digestRe: reSHA256},`)
		if _, err := CrossCheckBundlePrecedence(rawBundle, mut); err == nil {
			t.Fatal("expected AST drift error when gate2BindingReqs order drifts")
		}
	})
}

func TestProductionASTFingerprintDeterministicAndCommentInsensitive(t *testing.T) {
	sources := loadProductionSources(t)
	e1, err := VerifyProductionASTOrder(sources)
	if err != nil {
		t.Fatalf("first extract: %v", err)
	}
	e2, err := VerifyProductionASTOrder(sources)
	if err != nil {
		t.Fatalf("second extract: %v", err)
	}
	if e1.Fingerprint != e2.Fingerprint {
		t.Fatalf("AST fingerprint not deterministic: %s != %s", e1.Fingerprint, e2.Fingerprint)
	}

	commentEdited := sources
	commentEdited.Gate2PolicyGo = append([]byte("// harmless comment\n"), sources.Gate2PolicyGo...)
	e3, err := VerifyProductionASTOrder(commentEdited)
	if err != nil {
		t.Fatalf("comment-edited extract: %v", err)
	}
	if e3.Fingerprint != e1.Fingerprint {
		t.Fatalf("AST fingerprint should ignore top-level comments: %s != %s", e3.Fingerprint, e1.Fingerprint)
	}
}
