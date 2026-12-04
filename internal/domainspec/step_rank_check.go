package domainspec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// ProductionSources supplies the Go production source files whose ASTs encode
// the authoritative rule evaluation order for Gate 2 submit/decide.
// Keeping bytes injected (instead of doing filesystem I/O here) preserves
// internal/domainspec's pure, zero-I/O package boundary.
type ProductionSources struct {
	AppGateGo     []byte // app_gate.go
	GateServiceGo []byte // internal/gate/service.go
	Gate2PolicyGo []byte // internal/gatepolicy/gate2.go
}

// ProductionRuleExpectation declares a single production rule's phase, stage,
// and relative evaluation chain extracted/verified against production Go ASTs.
type ProductionRuleExpectation struct {
	RuleID     string
	Phase      string
	Stage      string
	SourceFunc string
}

// PrecedenceReport summarizes a successful automated step_rank cross-check
// between a DomainSpec bundle and production Go ASTs.
type PrecedenceReport struct {
	SubmitChain       []string
	DecideChain       []string
	RequiredKinds     []string
	ASTFingerprint    string
	VerifiedRuleCount int
}

// expectedSubmitOrder is the authoritative production evaluation order for the
// submit phase:
//   - Service.Submit: R5.submit (registry lookup) -> ValidateRequest
//   - Gate2Policy.ValidateRequest: R6.submit (subject prefix) -> validateGate2Bindings
//   - validateGate2Bindings: R7 (duplicate binding) -> gate2BindingReqs loop (R8/R9)
var expectedSubmitOrder = []ProductionRuleExpectation{
	{RuleID: "R5.submit", Phase: "submit", Stage: "none", SourceFunc: "(*Service).Submit"},
	{RuleID: "R6.submit", Phase: "submit", Stage: "none", SourceFunc: "(*Gate2Policy).ValidateRequest"},
	{RuleID: "R7", Phase: "submit", Stage: "none", SourceFunc: "validateGate2Bindings"},
	// R8 & R9 share the per-kind loop step_rank and are ordered by SourceIndex.
	{RuleID: "R8", Phase: "submit", Stage: "none", SourceFunc: "validateGate2Bindings"},
	{RuleID: "R9", Phase: "submit", Stage: "none", SourceFunc: "validateGate2Bindings"},
}

// expectedDecideOrder is the authoritative production evaluation order for the
// decide phase across App.gateDecide -> Service.PrepareDecision ->
// Gate2Policy.ReconcileBindings -> Gate2Policy.BuildDecision -> escalation check.
var expectedDecideOrder = []ProductionRuleExpectation{
	{RuleID: "R3", Phase: "decide", Stage: "none", SourceFunc: "(*App).gateDecide"},
	{RuleID: "R1", Phase: "decide", Stage: "none", SourceFunc: "(*Service).PrepareDecision"},
	{RuleID: "R2", Phase: "decide", Stage: "none", SourceFunc: "(*Service).PrepareDecision"},
	{RuleID: "R4", Phase: "decide", Stage: "none", SourceFunc: "(*Service).PrepareDecision"},
	{RuleID: "R5.decide", Phase: "decide", Stage: "none", SourceFunc: "(*Service).PrepareDecision"},
	{RuleID: "R11", Phase: "decide", Stage: "none", SourceFunc: "(*Gate2Policy).ReconcileBindings"},
	{RuleID: "R12", Phase: "decide", Stage: "none", SourceFunc: "(*Gate2Policy).ReconcileBindings"},
	{RuleID: "R21", Phase: "decide", Stage: "none", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R6.decide", Phase: "decide", Stage: "none", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R24", Phase: "decide", Stage: "pre_loop", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R25", Phase: "decide", Stage: "task_loop", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R27", Phase: "decide", Stage: "task_loop", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R28.minimum", Phase: "decide", Stage: "task_loop", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R28.planner", Phase: "decide", Stage: "task_loop", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R29", Phase: "decide", Stage: "task_loop", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R28.selected", Phase: "decide", Stage: "task_loop", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R30", Phase: "decide", Stage: "task_loop", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R31", Phase: "decide", Stage: "task_loop", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R26", Phase: "decide", Stage: "post_loop", SourceFunc: "(*Gate2Policy).BuildDecision"},
	{RuleID: "R16", Phase: "decide", Stage: "none", SourceFunc: "(*App).gateDecide"},
}

// expectedBindingKindOrder mirrors gate2BindingReqs in internal/gatepolicy/gate2.go.
var expectedBindingKindOrder = []string{
	"spec_manifest",
	"plan",
	"base_commit",
	"risk_policy",
	"permission_manifest",
}

// CrossCheckCompiledBundlePrecedence verifies both bundle-internal step_rank
// invariants and live Go production AST ordering for a compiled bundle.
func CrossCheckCompiledBundlePrecedence(b *CompiledBundle, sources ProductionSources) (*PrecedenceReport, error) {
	if b == nil {
		return nil, fmt.Errorf("domainspec: step_rank check: nil compiled bundle")
	}
	rules := make([]Rule, len(b.Rules))
	for i, cr := range b.Rules {
		rules[i] = cr.Rule
	}
	return CrossCheckBundlePrecedence(&Bundle{
		RequiredKinds: b.RequiredKinds,
		Rules:         rules,
	}, sources)
}

// CrossCheckBundlePrecedence verifies:
//  1. Bundle rules match the production phase/stage/step_rank/check_rank order
//     used by PrimaryViolation (compare.go), with no unintended rank ties.
//  2. The parsed Go production ASTs in app_gate.go, service.go, and gate2.go still
//     execute those checks in the exact expected order, and gate2BindingReqs
//     matches bundle.RequiredKinds.
func CrossCheckBundlePrecedence(b *Bundle, sources ProductionSources) (*PrecedenceReport, error) {
	if b == nil {
		return nil, fmt.Errorf("domainspec: step_rank check: nil bundle")
	}
	if err := VerifyBundlePrecedence(b.Rules, b.RequiredKinds); err != nil {
		return nil, err
	}
	astExtract, err := VerifyProductionASTOrder(sources)
	if err != nil {
		return nil, err
	}
	if len(b.RequiredKinds) != len(astExtract.BindingKinds) {
		return nil, fmt.Errorf("domainspec: step_rank check: required_kinds count %d != production gate2BindingReqs count %d",
			len(b.RequiredKinds), len(astExtract.BindingKinds))
	}
	for i, rk := range b.RequiredKinds {
		if rk.Kind != astExtract.BindingKinds[i] {
			return nil, fmt.Errorf("domainspec: step_rank check: required_kinds[%d] = %q, production gate2BindingReqs[%d] = %q",
				i, rk.Kind, i, astExtract.BindingKinds[i])
		}
	}

	submitIDs := make([]string, len(expectedSubmitOrder))
	for i, e := range expectedSubmitOrder {
		submitIDs[i] = e.RuleID
	}
	decideIDs := make([]string, len(expectedDecideOrder))
	for i, e := range expectedDecideOrder {
		decideIDs[i] = e.RuleID
	}

	return &PrecedenceReport{
		SubmitChain:       submitIDs,
		DecideChain:       decideIDs,
		RequiredKinds:     append([]string(nil), astExtract.BindingKinds...),
		ASTFingerprint:    astExtract.Fingerprint,
		VerifiedRuleCount: len(b.Rules),
	}, nil
}

// VerifyBundlePrecedence checks a bundle's rules and required_kinds against the
// Go production precedence contract without requiring production source bytes.
func VerifyBundlePrecedence(rules []Rule, requiredKinds []RequiredKind) error {
	if len(rules) == 0 {
		return fmt.Errorf("domainspec: step_rank check: bundle has no rules")
	}

	byID := make(map[string]Rule, len(rules))
	for i, r := range rules {
		if !validRulePhases[r.Phase] {
			return fmt.Errorf("domainspec: step_rank check: rule %q has invalid phase %q", r.ID, r.Phase)
		}
		if !validRuleStages[r.Stage] {
			return fmt.Errorf("domainspec: step_rank check: rule %q has invalid stage %q", r.ID, r.Stage)
		}
		if r.StepRank < 0 {
			return fmt.Errorf("domainspec: step_rank check: rule %q has negative step_rank %d", r.ID, r.StepRank)
		}
		if r.CheckRank < 0 {
			return fmt.Errorf("domainspec: step_rank check: rule %q has negative check_rank %d", r.ID, r.CheckRank)
		}
		if r.Stage != "task_loop" && r.CheckRank != 0 {
			return fmt.Errorf("domainspec: step_rank check: rule %q has stage %q with non-zero check_rank %d", r.ID, r.Stage, r.CheckRank)
		}
		if _, dup := byID[r.ID]; dup {
			return fmt.Errorf("domainspec: step_rank check: duplicate rule id %q", r.ID)
		}
		byID[r.ID] = r
		_ = i
	}

	// RequiredKinds must match expectedBindingKindOrder in exact order.
	if len(requiredKinds) != len(expectedBindingKindOrder) {
		return fmt.Errorf("domainspec: step_rank check: required_kinds len = %d, want %d", len(requiredKinds), len(expectedBindingKindOrder))
	}
	for i, wantKind := range expectedBindingKindOrder {
		if requiredKinds[i].Kind != wantKind {
			return fmt.Errorf("domainspec: step_rank check: required_kinds[%d] = %q, want %q", i, requiredKinds[i].Kind, wantKind)
		}
	}

	// Verify all expected production rules exist and match phase/stage.
	allExpected := make([]ProductionRuleExpectation, 0, len(expectedSubmitOrder)+len(expectedDecideOrder))
	allExpected = append(allExpected, expectedSubmitOrder...)
	allExpected = append(allExpected, expectedDecideOrder...)

	expectedSet := make(map[string]bool, len(allExpected))
	for _, exp := range allExpected {
		expectedSet[exp.RuleID] = true
		r, ok := byID[exp.RuleID]
		if !ok {
			return fmt.Errorf("domainspec: step_rank check: missing production rule %q in bundle", exp.RuleID)
		}
		if r.Phase != exp.Phase {
			return fmt.Errorf("domainspec: step_rank check: rule %q phase = %q, want %q", exp.RuleID, r.Phase, exp.Phase)
		}
		if r.Stage != exp.Stage {
			return fmt.Errorf("domainspec: step_rank check: rule %q stage = %q, want %q", exp.RuleID, r.Stage, exp.Stage)
		}
	}

	// Fail loudly if the bundle introduces unmapped rules without updating the
	// cross-check expectations (prevents silent rule-surface drift).
	for _, r := range rules {
		if !expectedSet[r.ID] {
			return fmt.Errorf("domainspec: step_rank check: unmapped rule %q in bundle (update production precedence expectations before expanding rule surface)", r.ID)
		}
	}

	keyOf := func(r Rule) precedenceKey {
		return precedenceKey{
			phaseRank: phaseRank(r.Phase),
			stepRank:  r.StepRank,
			stageRank: stageRank[r.Stage],
			srcIndex:  0,
			checkRank: r.CheckRank,
		}
	}

	// Submit precedence: R5.submit < R6.submit < R7 < (R8 == R9 on rank; ordered by SourceIndex).
	r5s := byID["R5.submit"]
	r6s := byID["R6.submit"]
	r7 := byID["R7"]
	r8 := byID["R8"]
	r9 := byID["R9"]
	if !keyOf(r5s).less(keyOf(r6s)) {
		return fmt.Errorf("domainspec: step_rank check: submit precedence drift: R5.submit (%+v) must precede R6.submit (%+v)", keyOf(r5s), keyOf(r6s))
	}
	if !keyOf(r6s).less(keyOf(r7)) {
		return fmt.Errorf("domainspec: step_rank check: submit precedence drift: R6.submit (%+v) must precede R7 (%+v)", keyOf(r6s), keyOf(r7))
	}
	if !keyOf(r7).less(keyOf(r8)) {
		return fmt.Errorf("domainspec: step_rank check: submit precedence drift: R7 (%+v) must precede R8 (%+v)", keyOf(r7), keyOf(r8))
	}
	if keyOf(r8) != keyOf(r9) {
		return fmt.Errorf("domainspec: step_rank check: R8 (%+v) and R9 (%+v) must share precedence rank so required_kinds SourceIndex orders them", keyOf(r8), keyOf(r9))
	}
	if !r8.PerKind || !r9.PerKind {
		return fmt.Errorf("domainspec: step_rank check: R8 and R9 must both set per_kind=true")
	}

	// Decide precedence: strictly total order across expectedDecideOrder.
	for i := 0; i < len(expectedDecideOrder)-1; i++ {
		cur := byID[expectedDecideOrder[i].RuleID]
		nxt := byID[expectedDecideOrder[i+1].RuleID]
		if !keyOf(cur).less(keyOf(nxt)) {
			return fmt.Errorf("domainspec: step_rank check: decide precedence drift: %s (%+v) must strictly precede %s (%+v)",
				cur.ID, keyOf(cur), nxt.ID, keyOf(nxt))
		}
	}

	// Cross-phase invariant: every submit rule must precede every decide rule.
	for _, sExp := range expectedSubmitOrder {
		sr := byID[sExp.RuleID]
		for _, dExp := range expectedDecideOrder {
			dr := byID[dExp.RuleID]
			if !keyOf(sr).less(keyOf(dr)) {
				return fmt.Errorf("domainspec: step_rank check: cross-phase drift: submit %s (%+v) must precede decide %s (%+v)",
					sr.ID, keyOf(sr), dr.ID, keyOf(dr))
			}
		}
	}

	// BuildDecision stage invariants: R24 (pre_loop), R25..R31 (task_loop), and R26 (post_loop)
	// must share the same step_rank so stageRank + SourceIndex + check_rank decide among them.
	buildStageRank := byID["R24"].StepRank
	for _, id := range []string{"R25", "R27", "R28.minimum", "R28.planner", "R29", "R28.selected", "R30", "R31", "R26"} {
		if byID[id].StepRank != buildStageRank {
			return fmt.Errorf("domainspec: step_rank check: BuildDecision rule %q step_rank = %d, want %d (must match R24 for stageRank tiebreak)",
				id, byID[id].StepRank, buildStageRank)
		}
	}

	// Guard against unanchored rank ties anywhere in the bundle.
	type rankSlot struct {
		phaseRank int
		stepRank  int
		stageRank int
		checkRank int
	}
	seenSlots := make(map[rankSlot]string, len(rules))
	for _, r := range rules {
		slot := rankSlot{
			phaseRank: phaseRank(r.Phase),
			stepRank:  r.StepRank,
			stageRank: stageRank[r.Stage],
			checkRank: r.CheckRank,
		}
		if prevID, exists := seenSlots[slot]; exists {
			isAllowedPeerTie := (prevID == "R8" && r.ID == "R9") || (prevID == "R9" && r.ID == "R8")
			if !isAllowedPeerTie {
				return fmt.Errorf("domainspec: step_rank check: unanchored rank collision between %q and %q at %+v",
					prevID, r.ID, slot)
			}
		}
		seenSlots[slot] = r.ID
	}

	return nil
}

// ProductionASTExtract captures the extracted binding order and AST fingerprint
// from the production Go files.
type ProductionASTExtract struct {
	BindingKinds []string
	Fingerprint  string
}

// VerifyProductionASTOrder parses app_gate.go, internal/gate/service.go, and
// internal/gatepolicy/gate2.go using go/parser + go/ast and asserts that the
// relative statement/call order of all Gate 2 submit/decide checks has not drifted.
func VerifyProductionASTOrder(sources ProductionSources) (*ProductionASTExtract, error) {
	if len(sources.AppGateGo) == 0 || len(sources.GateServiceGo) == 0 || len(sources.Gate2PolicyGo) == 0 {
		return nil, fmt.Errorf("domainspec: step_rank check: missing production source bytes (app_gate.go=%d, service.go=%d, gate2.go=%d)",
			len(sources.AppGateGo), len(sources.GateServiceGo), len(sources.Gate2PolicyGo))
	}

	fset := token.NewFileSet()
	appFile, err := parser.ParseFile(fset, "app_gate.go", sources.AppGateGo, 0)
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: parse app_gate.go: %w", err)
	}
	svcFile, err := parser.ParseFile(fset, "internal/gate/service.go", sources.GateServiceGo, 0)
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: parse service.go: %w", err)
	}
	g2File, err := parser.ParseFile(fset, "internal/gatepolicy/gate2.go", sources.Gate2PolicyGo, 0)
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: parse gate2.go: %w", err)
	}

	// 1. app_gate.go: (*App).gateDecide: R3 (gitIdentity) -> svc.PrepareDecision -> R16 (escBlockingForLocked)
	gateDecideDecl, err := findFuncDecl(appFile, "App", "gateDecide")
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: app_gate.go: %w", err)
	}
	if err := assertAnchorOrder(fset, "(*App).gateDecide", gateDecideDecl.Body, []astAnchor{
		{label: "R3:gitIdentity", pred: matchCallSel("gitIdentity")},
		{label: "PrepareDecision", pred: matchCallSel("PrepareDecision")},
		{label: "R16:escBlockingForLocked", pred: matchCallSel("escBlockingForLocked")},
	}); err != nil {
		return nil, err
	}

	// 2. service.go: (*Service).Submit: R5.submit (ErrUnknownGate) -> ValidateRequest
	submitDecl, err := findFuncDecl(svcFile, "Service", "Submit")
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: service.go: %w", err)
	}
	if err := assertAnchorOrder(fset, "(*Service).Submit", submitDecl.Body, []astAnchor{
		{label: "R5.submit:ErrUnknownGate", pred: matchIdent("ErrUnknownGate")},
		{label: "ValidateRequest", pred: matchCallSel("ValidateRequest")},
	}); err != nil {
		return nil, err
	}

	// 3. service.go: (*Service).PrepareDecision:
	//    R1 -> R2 -> R4 -> R5.decide -> ReconcileBindings -> BuildDecision
	prepareDecl, err := findFuncDecl(svcFile, "Service", "PrepareDecision")
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: service.go: %w", err)
	}
	if err := assertAnchorOrder(fset, "(*Service).PrepareDecision", prepareDecl.Body, []astAnchor{
		{label: "R1:unknown_decision", pred: matchStringContains("unknown decision")},
		{label: "R2:ErrRejectNeedsReason", pred: matchIdent("ErrRejectNeedsReason")},
		{label: "R4:ErrNotPending", pred: matchIdent("ErrNotPending")},
		{label: "R5.decide:ErrUnknownGate", pred: matchIdent("ErrUnknownGate")},
		{label: "R10:ReconcileBindings", pred: matchCallSel("ReconcileBindings")},
		{label: "BuildDecision", pred: matchCallSel("BuildDecision")},
	}); err != nil {
		return nil, err
	}

	// 4. gate2.go: var gate2BindingReqs order
	bindingReqsSpec, bindingKinds, err := extractGate2BindingReqs(g2File)
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: gate2.go: %w", err)
	}

	// 5. gate2.go: (*Gate2Policy).ValidateRequest: R6.submit (planIDFromSubject) -> validateGate2Bindings
	validateReqDecl, err := findFuncDecl(g2File, "Gate2Policy", "ValidateRequest")
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: gate2.go: %w", err)
	}
	if err := assertAnchorOrder(fset, "(*Gate2Policy).ValidateRequest", validateReqDecl.Body, []astAnchor{
		{label: "R6.submit:planIDFromSubject", pred: matchCallIdent("planIDFromSubject")},
		{label: "validateGate2Bindings", pred: matchCallIdent("validateGate2Bindings")},
	}); err != nil {
		return nil, err
	}

	// 6. gate2.go: validateGate2Bindings: R7 (duplicate binding) -> range gate2BindingReqs (R9, R8)
	validateBindingsDecl, err := findFuncDecl(g2File, "", "validateGate2Bindings")
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: gate2.go: %w", err)
	}
	reqsLoop, err := findRangeStmtOverIdent(validateBindingsDecl.Body, "gate2BindingReqs")
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: validateGate2Bindings: %w", err)
	}
	if err := assertAnchorOrder(fset, "validateGate2Bindings", validateBindingsDecl.Body, []astAnchor{
		{label: "R7:duplicate_binding", pred: matchStringContains("duplicate binding")},
		{label: "gate2BindingReqs_loop", pred: func(n ast.Node) bool { return n == reqsLoop }},
	}); err != nil {
		return nil, err
	}
	if _, err := findAnchorPos(fset, reqsLoop.Body, matchStringContains("does not match expected pattern")); err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: validateGate2Bindings loop missing R9 pattern check: %w", err)
	}
	if _, err := findAnchorPos(fset, reqsLoop.Body, matchStringContains("missing required binding")); err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: validateGate2Bindings loop missing R8 missing-binding check: %w", err)
	}

	// 7. gate2.go: (*Gate2Policy).ReconcileBindings: R11 (manifest changed) -> R12 (base_commit missing)
	reconcileDecl, err := findFuncDecl(g2File, "Gate2Policy", "ReconcileBindings")
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: gate2.go: %w", err)
	}
	if err := assertAnchorOrder(fset, "(*Gate2Policy).ReconcileBindings", reconcileDecl.Body, []astAnchor{
		{label: "R11:manifest_changed", pred: matchStringContains(" changed")},
		{label: "R12:base_commit_missing", pred: matchStringContains("base_commit missing")},
	}); err != nil {
		return nil, err
	}

	// 8. gate2.go: (*Gate2Policy).BuildDecision:
	//    R21 -> R6.decide -> R24 (pre_loop) -> task_loop (R25..R31) -> R26 (post_loop)
	buildDecl, err := findFuncDecl(g2File, "Gate2Policy", "BuildDecision")
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: gate2.go: %w", err)
	}
	taskLoop, err := findRangeStmtOverSelector(buildDecl.Body, "pl", "Tasks")
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: (*Gate2Policy).BuildDecision: %w", err)
	}
	if err := assertAnchorOrder(fset, "(*Gate2Policy).BuildDecision", buildDecl.Body, []astAnchor{
		{label: "R21:rejected_risk_selections", pred: matchStringContains("must not include risk selections")},
		{label: "R6.decide:planIDFromSubject", pred: matchCallIdent("planIDFromSubject")},
		{label: "R24:duplicate_risk_selection", pred: matchStringContains("duplicate risk selection")},
		{label: "task_loop", pred: func(n ast.Node) bool { return n == taskLoop }},
		{label: "R26:unknown_task_ids", pred: matchStringContains("unknown task ids")},
	}); err != nil {
		return nil, err
	}
	if err := assertAnchorOrder(fset, "(*Gate2Policy).BuildDecision[task_loop]", taskLoop.Body, []astAnchor{
		{label: "R25:missing_risk_selection", pred: matchStringContains("missing risk selection")},
		{label: "R27:recomputed_minimum", pred: matchStringContains("recomputed minimum_risk_tier")},
		{label: "R28.minimum:unknown_minimum", pred: matchStringContains("unknown minimum_risk_tier")},
		{label: "R28.planner:unknown_planner", pred: matchStringContains("unknown planner_risk_tier")},
		{label: "R29:planner_below_minimum", pred: matchStringContains("planner_risk_tier %q below minimum_risk_tier")},
		{label: "R28.selected:unknown_selected", pred: matchStringContains("unknown selected_risk_tier")},
		{label: "R30:selected_below_minimum", pred: matchStringContains("selected_risk_tier %q below minimum_risk_tier")},
		{label: "R31:requires_override_reason", pred: matchStringContains("requires override_reason")},
	}); err != nil {
		return nil, err
	}

	fp, err := fingerprintASTNodes(fset,
		gateDecideDecl,
		submitDecl,
		prepareDecl,
		bindingReqsSpec,
		validateReqDecl,
		validateBindingsDecl,
		reconcileDecl,
		buildDecl,
	)
	if err != nil {
		return nil, fmt.Errorf("domainspec: step_rank check: fingerprint AST: %w", err)
	}

	return &ProductionASTExtract{
		BindingKinds: bindingKinds,
		Fingerprint:  fp,
	}, nil
}

type astAnchor struct {
	label string
	pred  func(ast.Node) bool
}

func assertAnchorOrder(fset *token.FileSet, scope string, root ast.Node, anchors []astAnchor) error {
	prevPos := token.NoPos
	prevLabel := ""
	for _, a := range anchors {
		pos, err := findAnchorPos(fset, root, a.pred)
		if err != nil {
			return fmt.Errorf("domainspec: step_rank check: %s: anchor %q: %w", scope, a.label, err)
		}
		if prevPos.IsValid() && pos <= prevPos {
			return fmt.Errorf("domainspec: step_rank check: %s: precedence order drift: %q (line %d) must precede %q (line %d)",
				scope, prevLabel, fset.Position(prevPos).Line, a.label, fset.Position(pos).Line)
		}
		prevPos = pos
		prevLabel = a.label
	}
	return nil
}

func findAnchorPos(_ *token.FileSet, root ast.Node, pred func(ast.Node) bool) (token.Pos, error) {
	found := token.NoPos
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if pred(n) {
			pos := n.Pos()
			if !found.IsValid() || pos < found {
				found = pos
			}
		}
		return true
	})
	if !found.IsValid() {
		return token.NoPos, fmt.Errorf("anchor not found in AST")
	}
	return found, nil
}

func findFuncDecl(file *ast.File, recvType, name string) (*ast.FuncDecl, error) {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name == nil || fn.Name.Name != name || fn.Body == nil {
			continue
		}
		if recvType == "" {
			if fn.Recv == nil || len(fn.Recv.List) == 0 {
				return fn, nil
			}
			continue
		}
		if fn.Recv == nil || len(fn.Recv.List) == 0 {
			continue
		}
		if exprBaseIdent(fn.Recv.List[0].Type) == recvType {
			return fn, nil
		}
	}
	if recvType == "" {
		return nil, fmt.Errorf("function %q not found", name)
	}
	return nil, fmt.Errorf("method (*%s).%s not found", recvType, name)
}

func exprBaseIdent(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return exprBaseIdent(x.X)
	case *ast.Ident:
		return x.Name
	default:
		return ""
	}
}

func matchCallSel(selName string) func(ast.Node) bool {
	return func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		return ok && sel.Sel != nil && sel.Sel.Name == selName
	}
}

func matchCallIdent(identName string) func(ast.Node) bool {
	return func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return false
		}
		id, ok := call.Fun.(*ast.Ident)
		return ok && id.Name == identName
	}
}

func matchIdent(name string) func(ast.Node) bool {
	return func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		return ok && id.Name == name
	}
}

func matchStringContains(sub string) func(ast.Node) bool {
	return func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return false
		}
		val, err := strconv.Unquote(lit.Value)
		if err != nil {
			return false
		}
		return strings.Contains(val, sub)
	}
}

func findRangeStmtOverIdent(root ast.Node, ident string) (*ast.RangeStmt, error) {
	var found *ast.RangeStmt
	ast.Inspect(root, func(n ast.Node) bool {
		if found != nil || n == nil {
			return false
		}
		rs, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		if id, ok := rs.X.(*ast.Ident); ok && id.Name == ident {
			found = rs
			return false
		}
		return true
	})
	if found == nil {
		return nil, fmt.Errorf("range loop over %q not found", ident)
	}
	return found, nil
}

func findRangeStmtOverSelector(root ast.Node, xIdent, selName string) (*ast.RangeStmt, error) {
	var found *ast.RangeStmt
	ast.Inspect(root, func(n ast.Node) bool {
		if found != nil || n == nil {
			return false
		}
		rs, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		sel, ok := rs.X.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == xIdent && sel.Sel != nil && sel.Sel.Name == selName {
			found = rs
			return false
		}
		return true
	})
	if found == nil {
		return nil, fmt.Errorf("range loop over %s.%s not found", xIdent, selName)
	}
	return found, nil
}

func extractGate2BindingReqs(file *ast.File) (*ast.ValueSpec, []string, error) {
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "gate2BindingReqs" || len(vs.Values) != 1 {
				continue
			}
			cl, ok := vs.Values[0].(*ast.CompositeLit)
			if !ok {
				return nil, nil, fmt.Errorf("gate2BindingReqs is not a composite literal")
			}
			kinds := make([]string, 0, len(cl.Elts))
			for i, elt := range cl.Elts {
				item, ok := elt.(*ast.CompositeLit)
				if !ok {
					return nil, nil, fmt.Errorf("gate2BindingReqs[%d] is not a struct literal", i)
				}
				kindVal := ""
				for _, f := range item.Elts {
					kv, ok := f.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					keyIdent, ok := kv.Key.(*ast.Ident)
					if !ok || keyIdent.Name != "kind" {
						continue
					}
					lit, ok := kv.Value.(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					unq, err := strconv.Unquote(lit.Value)
					if err != nil {
						return nil, nil, fmt.Errorf("gate2BindingReqs[%d].kind unquote: %w", i, err)
					}
					kindVal = unq
				}
				if kindVal == "" {
					return nil, nil, fmt.Errorf("gate2BindingReqs[%d] missing string literal kind", i)
				}
				kinds = append(kinds, kindVal)
			}
			if !slices.Equal(kinds, expectedBindingKindOrder) {
				return nil, nil, fmt.Errorf("gate2BindingReqs kind order %v != expected %v", kinds, expectedBindingKindOrder)
			}
			return vs, kinds, nil
		}
	}
	return nil, nil, fmt.Errorf("var gate2BindingReqs not found")
}

// fingerprintASTNodes hashes formatted AST nodes (comments stripped because
// parser.ParseFile is called with mode 0) so M4.5 drift checks only fire on
// structural AST changes in the guarded decision functions.
func fingerprintASTNodes(fset *token.FileSet, nodes ...ast.Node) (string, error) {
	h := sha256.New()
	var buf bytes.Buffer
	for i, n := range nodes {
		buf.Reset()
		if err := format.Node(&buf, fset, n); err != nil {
			return "", fmt.Errorf("node %d: %w", i, err)
		}
		_, _ = fmt.Fprintf(h, "---NODE:%d---\n", i)
		_, _ = h.Write(buf.Bytes())
		_, _ = h.Write([]byte{'\n'})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}
