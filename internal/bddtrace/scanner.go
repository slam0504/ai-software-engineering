package bddtrace

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// TestMapping links a stable scenario ID to an automated test case.
type TestMapping struct {
	ScenarioID string `json:"scenario_id"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	TestName   string `json:"test_name"`
	Layer      string `json:"layer"`
	Source     string `json:"source"`
}

type bindingRegistry struct {
	SchemaVersion int            `json:"schema_version"`
	Bindings      []bindingEntry `json:"bindings"`
}

type bindingEntry struct {
	ScenarioID string `json:"scenario_id"`
	File       string `json:"file"`
	TestName   string `json:"test_name"`
}

var (
	annotationLineRe = regexp.MustCompile(`^\s*//\s*@bdd-scenario:\s*(.+?)\s*$`)
	goTestDeclRe     = regexp.MustCompile(`^func\s+(Test[A-Za-z0-9_]*|Benchmark[A-Za-z0-9_]*|Fuzz[A-Za-z0-9_]*)\s*\(`)
	tsTestDeclRe     = regexp.MustCompile(`^(?:it|test|describe)(?:\.(?:each|skip|only|todo))?\s*\(\s*(?:'((?:\\.|[^'\\])+)'|"((?:\\.|[^"\\])+)"|` + "`" + `((?:\\.|[^` + "`" + `\\])+)` + "`" + `)`)
)

// ScanTests discovers all test metadata mappings in Go tests, frontend unit tests,
// frontend E2E specs, and the optional verified binding registry.
func ScanTests(repoRoot string) ([]TestMapping, error) {
	var mappings []TestMapping

	testFiles, err := collectTestFiles(repoRoot)
	if err != nil {
		return nil, err
	}

	for _, relPath := range testFiles {
		absPath := filepath.Join(repoRoot, filepath.FromSlash(relPath))
		data, err := os.ReadFile(absPath)
		if err != nil {
			return nil, fmt.Errorf("read test file %s: %w", relPath, err)
		}
		fileMappings, err := parseInlineAnnotations(relPath, string(data))
		if err != nil {
			return nil, err
		}
		mappings = append(mappings, fileMappings...)
	}

	regMappings, err := loadVerifiedBindings(repoRoot)
	if err != nil {
		return nil, err
	}
	mappings = append(mappings, regMappings...)

	mappings = dedupMappings(mappings)
	sortMappings(mappings)
	return mappings, nil
}

func collectTestFiles(repoRoot string) ([]string, error) {
	var files []string
	skipDirs := map[string]bool{
		".git":         true,
		"node_modules": true,
		"dist":         true,
		"build":        true,
		"wailsjs":      true,
	}

	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}

		rel, err := filepath.Rel(repoRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		if isSupportedTestFile(rel) {
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk repository %s: %w", repoRoot, err)
	}
	sort.Strings(files)
	return files, nil
}

func isSupportedTestFile(rel string) bool {
	if strings.HasSuffix(rel, "_test.go") {
		return true
	}
	if strings.HasPrefix(rel, "frontend/src/") && strings.HasSuffix(rel, ".test.ts") {
		return true
	}
	if strings.HasPrefix(rel, "frontend/e2e/") && strings.HasSuffix(rel, ".spec.ts") {
		return true
	}
	return false
}

func classifyLayer(rel string) string {
	switch {
	case strings.HasPrefix(rel, "frontend/e2e/"):
		return "frontend-e2e"
	case strings.HasPrefix(rel, "frontend/src/"):
		return "frontend-unit"
	case strings.HasPrefix(rel, "internal/") || strings.HasPrefix(rel, "cmd/"):
		return "go-internal"
	default:
		return "go-app"
	}
}

func parseInlineAnnotations(relPath, content string) ([]TestMapping, error) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	layer := classifyLayer(relPath)

	var mappings []TestMapping
	var pendingIDs []string
	pendingLine := 0

	for i, raw := range lines {
		lineNum := i + 1
		if m := annotationLineRe.FindStringSubmatch(raw); m != nil {
			ids := splitScenarioIDs(m[1])
			if len(ids) == 0 {
				return nil, fmt.Errorf("%s:%d: empty @bdd-scenario annotation", relPath, lineNum)
			}
			if pendingLine == 0 {
				pendingLine = lineNum
			}
			pendingIDs = append(pendingIDs, ids...)
			continue
		}

		if len(pendingIDs) == 0 {
			continue
		}

		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "//") {
			continue
		}

		testName, ok := matchTestDeclaration(relPath, trimmed)
		if !ok {
			return nil, fmt.Errorf("%s:%d: @bdd-scenario annotation (%v) must immediately precede a test declaration, found %q", relPath, pendingLine, pendingIDs, trimmed)
		}

		for _, id := range pendingIDs {
			mappings = append(mappings, TestMapping{
				ScenarioID: id,
				File:       relPath,
				Line:       lineNum,
				TestName:   testName,
				Layer:      layer,
				Source:     "inline",
			})
		}
		pendingIDs = nil
		pendingLine = 0
	}

	if len(pendingIDs) > 0 {
		return nil, fmt.Errorf("%s:%d: dangling @bdd-scenario annotation at end of file (%v)", relPath, pendingLine, pendingIDs)
	}

	return mappings, nil
}

func splitScenarioIDs(raw string) []string {
	cleaned := strings.ReplaceAll(raw, ",", " ")
	fields := strings.Fields(cleaned)
	var ids []string
	for _, f := range fields {
		id := strings.TrimPrefix(strings.TrimSpace(f), "@")
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func matchTestDeclaration(relPath, trimmedLine string) (string, bool) {
	if strings.HasSuffix(relPath, ".go") {
		if m := goTestDeclRe.FindStringSubmatch(trimmedLine); m != nil {
			return m[1], true
		}
		return "", false
	}

	// TS test declarations: it('...', ...), test("...", ...), describe(`...`, ...)
	if m := tsTestDeclRe.FindStringSubmatch(trimmedLine); m != nil {
		for _, g := range m[1:] {
			if g != "" {
				return g, true
			}
		}
	}
	return "", false
}

func loadVerifiedBindings(repoRoot string) ([]TestMapping, error) {
	regPath := filepath.Join(repoRoot, "docs", "architecture", "features", "bdd-bindings.json")
	data, err := os.ReadFile(regPath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read bdd-bindings.json: %w", err)
	}

	var reg bindingRegistry
	if err := json.Unmarshal(data, &reg); err != nil {
		return nil, fmt.Errorf("parse bdd-bindings.json: %w", err)
	}
	if reg.SchemaVersion != 1 {
		return nil, fmt.Errorf("bdd-bindings.json: unsupported schema_version %d", reg.SchemaVersion)
	}

	fileLinesCache := make(map[string][]string)
	var mappings []TestMapping
	for idx, entry := range reg.Bindings {
		if entry.ScenarioID == "" || entry.File == "" || entry.TestName == "" {
			return nil, fmt.Errorf("bdd-bindings.json: entry %d has empty field", idx)
		}
		cleanRel := filepath.ToSlash(filepath.Clean(entry.File))
		if strings.HasPrefix(cleanRel, "../") || filepath.IsAbs(cleanRel) || !isSupportedTestFile(cleanRel) {
			return nil, fmt.Errorf("bdd-bindings.json: entry %d invalid test file %q", idx, entry.File)
		}
		lines, ok := fileLinesCache[cleanRel]
		if !ok {
			absPath := filepath.Join(repoRoot, filepath.FromSlash(cleanRel))
			raw, err := os.ReadFile(absPath)
			if err != nil {
				return nil, fmt.Errorf("bdd-bindings.json: entry %d missing file %q: %w", idx, cleanRel, err)
			}
			lines = strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
			fileLinesCache[cleanRel] = lines
		}

		matchedLine := findTestLine(cleanRel, lines, entry.TestName)
		if matchedLine == 0 {
			return nil, fmt.Errorf("bdd-bindings.json: entry %d test %q not found in %s", idx, entry.TestName, cleanRel)
		}

		mappings = append(mappings, TestMapping{
			ScenarioID: entry.ScenarioID,
			File:       cleanRel,
			Line:       matchedLine,
			TestName:   entry.TestName,
			Layer:      classifyLayer(cleanRel),
			Source:     "binding-registry",
		})
	}

	return mappings, nil
}

func findTestLine(relPath string, lines []string, testName string) int {
	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		name, ok := matchTestDeclaration(relPath, trimmed)
		if ok && name == testName {
			return i + 1
		}
	}
	return 0
}

func dedupMappings(in []TestMapping) []TestMapping {
	type key struct {
		id, file, test string
		line           int
	}
	seen := make(map[key]bool, len(in))
	out := make([]TestMapping, 0, len(in))
	for _, m := range in {
		k := key{id: m.ScenarioID, file: m.File, test: m.TestName, line: m.Line}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, m)
	}
	return out
}

func sortMappings(in []TestMapping) {
	sort.Slice(in, func(i, j int) bool {
		if in[i].ScenarioID != in[j].ScenarioID {
			return in[i].ScenarioID < in[j].ScenarioID
		}
		if in[i].File != in[j].File {
			return in[i].File < in[j].File
		}
		if in[i].Line != in[j].Line {
			return in[i].Line < in[j].Line
		}
		return in[i].TestName < in[j].TestName
	})
}
