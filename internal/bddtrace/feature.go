package bddtrace

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Scenario represents a single parsed Gherkin Scenario, Scenario Outline, or Example.
type Scenario struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Kind         string   `json:"kind"`
	Rule         string   `json:"rule,omitempty"`
	FeatureTitle string   `json:"feature_title"`
	File         string   `json:"file"`
	Line         int      `json:"line"`
	Tags         []string `json:"tags"`
	Active       bool     `json:"active"`
}

// FeatureFile represents a parsed .feature file.
type FeatureFile struct {
	File      string     `json:"file"`
	Title     string     `json:"title"`
	Scenarios []Scenario `json:"scenarios"`
}

var scenarioIDPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*(?:-[A-Za-z0-9]+)+$`)

var inactiveLifecycleTags = map[string]bool{
	"skip":     true,
	"wip":      true,
	"pending":  true,
	"deferred": true,
}

// ParseFeatureFile parses a Gherkin .feature file and validates scenario ID tags.
// Every active scenario must carry exactly one stable scenario ID tag on the
// tag line(s) immediately above its Scenario/Scenario Outline/Example header.
func ParseFeatureFile(relPath, content string) (*FeatureFile, error) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	ff := &FeatureFile{
		File: filepath.ToSlash(relPath),
	}

	var currentRule string
	var pendingTags []string

	for i, raw := range lines {
		lineNum := i + 1
		trimmed := strings.TrimSpace(raw)

		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			// Comments or blank lines clear pending tags only if they aren't
			// immediately adjacent; wait: in Gherkin blank lines between @tag
			// and Scenario are allowed, and app_plan.go:parseScenarioTags expects
			// @tag on the line immediately above Scenario. To stay strict and
			// compatible with app_plan.go, a blank line clears pendingTags unless it's
			// a contiguous tag block right above Scenario.
			if trimmed == "" {
				pendingTags = nil
			}
			continue
		}

		if strings.HasPrefix(trimmed, "@") {
			fields := strings.Fields(trimmed)
			allTags := true
			var lineTags []string
			for _, f := range fields {
				if !strings.HasPrefix(f, "@") || len(f) == 1 {
					allTags = false
					break
				}
				lineTags = append(lineTags, strings.TrimPrefix(f, "@"))
			}
			if allTags {
				pendingTags = append(pendingTags, lineTags...)
				continue
			}
		}

		if title, ok := cutKeyword(trimmed, "Feature:"); ok {
			ff.Title = title
			pendingTags = nil
			continue
		}

		if title, ok := cutKeyword(trimmed, "Rule:"); ok {
			currentRule = title
			pendingTags = nil
			continue
		}

		if _, ok := cutKeyword(trimmed, "Background:"); ok {
			pendingTags = nil
			continue
		}

		kind, title, isScenario := parseScenarioHeader(trimmed)
		if !isScenario {
			pendingTags = nil
			continue
		}

		active := true
		var idCandidates []string
		for _, tag := range pendingTags {
			if inactiveLifecycleTags[strings.ToLower(tag)] {
				active = false
				continue
			}
			if scenarioIDPattern.MatchString(tag) {
				idCandidates = append(idCandidates, tag)
			}
		}

		if active {
			if len(idCandidates) == 0 {
				return nil, fmt.Errorf("%s:%d: active %s %q is missing a stable scenario ID tag (e.g. @DS-E1)", ff.File, lineNum, kind, title)
			}
			if len(idCandidates) > 1 {
				return nil, fmt.Errorf("%s:%d: %s %q declares multiple scenario ID tags %v", ff.File, lineNum, kind, title, idCandidates)
			}
		}

		scenarioID := ""
		if len(idCandidates) == 1 {
			scenarioID = idCandidates[0]
		}

		tagsCopy := append([]string(nil), pendingTags...)
		ff.Scenarios = append(ff.Scenarios, Scenario{
			ID:           scenarioID,
			Title:        title,
			Kind:         kind,
			Rule:         currentRule,
			FeatureTitle: ff.Title,
			File:         ff.File,
			Line:         lineNum,
			Tags:         tagsCopy,
			Active:       active,
		})
		pendingTags = nil
	}

	return ff, nil
}

// LoadFeatures loads and validates all .feature files under docs/architecture/features
// inside repoRoot, rejecting duplicate scenario IDs across files.
func LoadFeatures(repoRoot string) ([]FeatureFile, error) {
	featuresDir := filepath.Join(repoRoot, "docs", "architecture", "features")
	entries, err := os.ReadDir(featuresDir)
	if err != nil {
		return nil, fmt.Errorf("read features directory %s: %w", featuresDir, err)
	}

	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".feature") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)

	if len(names) == 0 {
		return nil, fmt.Errorf("no .feature files found in %s", featuresDir)
	}

	seenIDs := make(map[string]string)
	var files []FeatureFile
	for _, name := range names {
		absPath := filepath.Join(featuresDir, name)
		data, err := os.ReadFile(absPath)
		if err != nil {
			return nil, fmt.Errorf("read feature file %s: %w", absPath, err)
		}
		relPath := filepath.ToSlash(filepath.Join("docs", "architecture", "features", name))
		ff, err := ParseFeatureFile(relPath, string(data))
		if err != nil {
			return nil, err
		}
		for _, sc := range ff.Scenarios {
			if sc.ID == "" {
				continue
			}
			if prev, exists := seenIDs[sc.ID]; exists {
				return nil, fmt.Errorf("duplicate scenario ID %q at %s:%d (already defined at %s)", sc.ID, sc.File, sc.Line, prev)
			}
			seenIDs[sc.ID] = fmt.Sprintf("%s:%d", sc.File, sc.Line)
		}
		files = append(files, *ff)
	}

	return files, nil
}

func cutKeyword(line, prefix string) (string, bool) {
	if !strings.HasPrefix(line, prefix) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(line, prefix)), true
}

func parseScenarioHeader(line string) (kind string, title string, ok bool) {
	for _, kw := range []string{"Scenario Outline:", "Scenario:", "Example:"} {
		if t, matched := cutKeyword(line, kw); matched {
			return strings.TrimSuffix(kw, ":"), t, true
		}
	}
	return "", "", false
}
