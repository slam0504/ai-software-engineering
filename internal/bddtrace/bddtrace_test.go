package bddtrace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFixtureFile(t *testing.T, root, rel, content string) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", abs, err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", abs, err)
	}
}

func bddTagLine(ids string) string {
	return "// " + "@bdd-scenario: " + ids
}

func TestParseFeatureFile_RuleExampleAndOutline(t *testing.T) {
	content := strings.Join([]string{
		"Feature: Demo Feature",
		"",
		"  Rule: First Rule",
		"    @DEMO-01",
		"    Example: Happy path",
		"      Given something",
		"",
		"    @DEMO-02",
		"    Scenario Outline: Parameterized case",
		"      Given <x>",
		"",
		"    @skip",
		"    Scenario: Deferred without ID",
		"      Given future work",
	}, "\n")

	ff, err := ParseFeatureFile("docs/architecture/features/demo.feature", content)
	if err != nil {
		t.Fatalf("ParseFeatureFile: %v", err)
	}
	if ff.Title != "Demo Feature" {
		t.Fatalf("Title = %q, want %q", ff.Title, "Demo Feature")
	}
	if len(ff.Scenarios) != 3 {
		t.Fatalf("len(Scenarios) = %d, want 3", len(ff.Scenarios))
	}
	if ff.Scenarios[0].ID != "DEMO-01" || ff.Scenarios[0].Rule != "First Rule" || !ff.Scenarios[0].Active {
		t.Fatalf("unexpected scenario[0]: %+v", ff.Scenarios[0])
	}
	if ff.Scenarios[1].ID != "DEMO-02" || ff.Scenarios[1].Kind != "Scenario Outline" {
		t.Fatalf("unexpected scenario[1]: %+v", ff.Scenarios[1])
	}
	if ff.Scenarios[2].Active {
		t.Fatalf("scenario[2] with @skip must be inactive: %+v", ff.Scenarios[2])
	}
}

func TestParseFeatureFile_RejectsMissingActiveScenarioID(t *testing.T) {
	content := "Feature: Missing ID\n  Scenario: Untagged\n    Given x\n"
	_, err := ParseFeatureFile("docs/architecture/features/missing.feature", content)
	if err == nil || !strings.Contains(err.Error(), "missing a stable scenario ID tag") {
		t.Fatalf("expected missing scenario ID error, got: %v", err)
	}
}

func TestVerify_RejectsDuplicateScenarioIDsAcrossFeatures(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "docs/architecture/features/a.feature", "Feature: A\n  @DUP-01\n  Scenario: S1\n    Given a\n")
	writeFixtureFile(t, root, "docs/architecture/features/b.feature", "Feature: B\n  @DUP-01\n  Scenario: S2\n    Given b\n")
	writeFixtureFile(t, root, "a_test.go", "package main\n"+bddTagLine("DUP-01")+"\nfunc TestOne(t *testing.T) {}\n")

	_, err := Verify(root)
	if err == nil || !strings.Contains(err.Error(), "duplicate scenario ID") {
		t.Fatalf("expected duplicate scenario ID error, got: %v", err)
	}
}

func TestVerify_RejectsUnknownScenarioIDInTestMetadata(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "docs/architecture/features/a.feature", "Feature: A\n  @A-01\n  Scenario: S1\n    Given a\n")
	writeFixtureFile(t, root, "a_test.go", "package main\n"+bddTagLine("A-01, GHOST-99")+"\nfunc TestOne(t *testing.T) {}\n")

	_, err := Verify(root)
	if err == nil || !strings.Contains(err.Error(), "GHOST-99") {
		t.Fatalf("expected unknown scenario ID error referencing GHOST-99, got: %v", err)
	}
}

func TestVerify_RejectsDanglingAnnotation(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "docs/architecture/features/a.feature", "Feature: A\n  @A-01\n  Scenario: S1\n    Given a\n")
	writeFixtureFile(t, root, "a_test.go", "package main\n"+bddTagLine("A-01")+"\nfunc helperNotATest() {}\n")

	_, err := Verify(root)
	if err == nil || !strings.Contains(err.Error(), "must immediately precede a test declaration") {
		t.Fatalf("expected dangling annotation error, got: %v", err)
	}
}

func TestVerify_FailsWhenActiveScenarioUncovered(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "docs/architecture/features/a.feature", "Feature: A\n  @A-01\n  Scenario: Covered\n    Given a\n  @A-02\n  Scenario: Uncovered\n    Given b\n")
	writeFixtureFile(t, root, "a_test.go", "package main\n"+bddTagLine("A-01")+"\nfunc TestCovered(t *testing.T) {}\n")

	rep, err := Verify(root)
	if err == nil || !strings.Contains(err.Error(), "A-02") {
		t.Fatalf("expected uncovered scenario error for A-02, got err=%v rep=%+v", err, rep)
	}
}

func TestVerify_ManyToManyAndDeterministicReports(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "docs/architecture/features/a.feature", strings.Join([]string{
		"Feature: Alpha",
		"  @ALP-01",
		"  Scenario: First",
		"    Given x",
		"  @ALP-02",
		"  Scenario: Second",
		"    Given y",
		"  @skip",
		"  Scenario: Skipped",
		"    Given z",
	}, "\n"))
	writeFixtureFile(t, root, "alpha_test.go", strings.Join([]string{
		"package main",
		bddTagLine("ALP-01, ALP-02"),
		"func TestAlphaBoth(t *testing.T) {}",
	}, "\n"))
	writeFixtureFile(t, root, "frontend/src/alpha.test.ts", strings.Join([]string{
		bddTagLine("ALP-01"),
		"it('covers ALP-01 in UI', () => {})",
	}, "\n"))
	writeFixtureFile(t, root, "frontend/e2e/alpha.spec.ts", strings.Join([]string{
		bddTagLine("ALP-02"),
		"test('covers ALP-02 in E2E', async () => {})",
	}, "\n"))

	rep1, err := Verify(root)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if rep1.ActiveScenarios != 2 || rep1.CoveredScenarios != 2 || rep1.TotalScenarios != 3 {
		t.Fatalf("unexpected counts: %+v", rep1)
	}
	if rep1.TotalTestMappings != 4 {
		t.Fatalf("TotalTestMappings = %d, want 4", rep1.TotalTestMappings)
	}

	md1 := FormatMarkdown(rep1)
	md2 := FormatMarkdown(rep1)
	if md1 != md2 {
		t.Fatal("FormatMarkdown must be deterministic")
	}
	if !strings.Contains(md1, "ALP-01") || !strings.Contains(md1, "TestAlphaBoth") || !strings.Contains(md1, "covers ALP-02 in E2E") {
		t.Fatalf("markdown report missing expected mappings:\n%s", md1)
	}

	rawJSON, err := FormatJSON(rep1)
	if err != nil {
		t.Fatalf("FormatJSON: %v", err)
	}
	var decoded Report
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatalf("unmarshal report json: %v", err)
	}
	if decoded.CoveredScenarios != 2 {
		t.Fatalf("decoded CoveredScenarios = %d, want 2", decoded.CoveredScenarios)
	}
}

func TestVerify_BindingRegistryRejectsMissingTest(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "docs/architecture/features/a.feature", "Feature: A\n  @A-01\n  Scenario: S1\n    Given a\n")
	writeFixtureFile(t, root, "frontend/src/App.test.ts", "it('existing test', () => {})\n")
	writeFixtureFile(t, root, "docs/architecture/features/bdd-bindings.json", `{
  "schema_version": 1,
  "bindings": [
    { "scenario_id": "A-01", "file": "frontend/src/App.test.ts", "test_name": "renamed or missing test" }
  ]
}`)

	_, err := Verify(root)
	if err == nil || !strings.Contains(err.Error(), "not found in frontend/src/App.test.ts") {
		t.Fatalf("expected missing bound test error, got: %v", err)
	}
}

func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not locate repository root containing go.mod")
		}
		dir = parent
	}
}

func TestVerify_TSQuoteMatchingAndEscapes(t *testing.T) {
	root := t.TempDir()
	writeFixtureFile(t, root, "docs/architecture/features/q.feature", strings.Join([]string{
		"Feature: Quotes",
		"  @Q-01",
		"  Scenario: Mixed quotes",
		"    Given x",
		"  @Q-02",
		"  Scenario: Escaped quotes",
		"    Given y",
	}, "\n"))
	writeFixtureFile(t, root, "frontend/src/quotes.test.ts", strings.Join([]string{
		bddTagLine("Q-01"),
		`it('required && !confirmed：role="alert"、` + "`code`" + `', () => {})`,
		bddTagLine("Q-01"),
		`test("it's ok", () => {})`,
		bddTagLine("Q-01"),
		"describe(`mixed 'single' and \"double\"`, () => {})",
		bddTagLine("Q-02"),
		`it('can\'t fail', () => {})`,
		bddTagLine("Q-02"),
		`test("say \"hi\"", () => {})`,
		bddTagLine("Q-02"),
		"it(`tick \\`inside\\``, () => {})",
		bddTagLine("Q-02"),
		`it('trailing\\', () => {})`,
	}, "\n"))

	rep, err := Verify(root)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	gotByLine := map[int]string{}
	for _, sc := range rep.Features[0].Scenarios {
		for _, tm := range sc.Tests {
			gotByLine[tm.Line] = tm.TestName
		}
	}
	wantByLine := map[int]string{
		2:  `required && !confirmed：role="alert"、` + "`code`",
		4:  `it's ok`,
		6:  `mixed 'single' and "double"`,
		8:  `can\'t fail`,
		10: `say \"hi\"`,
		12: "tick \\`inside\\`",
		14: `trailing\\`,
	}
	for line, want := range wantByLine {
		if got := gotByLine[line]; got != want {
			t.Fatalf("line %d: got %q, want %q", line, got, want)
		}
	}
}

func TestRepoBDDTraceability(t *testing.T) {
	root := findRepoRoot(t)
	rep, err := Verify(root)
	if err != nil {
		t.Fatalf("repo BDD traceability check failed: %v", err)
	}
	if rep.TotalFeatures < 8 {
		t.Fatalf("expected at least 8 feature files, got %d", rep.TotalFeatures)
	}
	if rep.ActiveScenarios == 0 || rep.CoveredScenarios != rep.ActiveScenarios {
		t.Fatalf("incomplete coverage: active=%d covered=%d uncovered=%v", rep.ActiveScenarios, rep.CoveredScenarios, rep.UncoveredScenarios)
	}
	md := FormatMarkdown(rep)
	if !strings.Contains(md, "# BDD Acceptance Traceability Report") {
		t.Fatal("expected traceability report header")
	}
}
