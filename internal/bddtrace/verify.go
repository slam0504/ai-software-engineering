package bddtrace

import (
	"fmt"
	"sort"
	"strings"
)

// ScenarioTrace summarizes a single scenario and all tests mapped to it.
type ScenarioTrace struct {
	Scenario Scenario      `json:"scenario"`
	Tests    []TestMapping `json:"tests"`
	Covered  bool          `json:"covered"`
}

// FeatureTrace groups ScenarioTrace entries for a single .feature file.
type FeatureTrace struct {
	File           string          `json:"file"`
	Title          string          `json:"title"`
	TotalScenarios int             `json:"total_scenarios"`
	ActiveCount    int             `json:"active_scenarios"`
	CoveredCount   int             `json:"covered_scenarios"`
	Scenarios      []ScenarioTrace `json:"scenarios"`
}

// Report is the full acceptance traceability report generated from .feature files
// and test metadata.
type Report struct {
	TotalFeatures      int            `json:"total_features"`
	TotalScenarios     int            `json:"total_scenarios"`
	ActiveScenarios    int            `json:"active_scenarios"`
	CoveredScenarios   int            `json:"covered_scenarios"`
	UncoveredScenarios []string       `json:"uncovered_scenarios,omitempty"`
	TotalTestMappings  int            `json:"total_test_mappings"`
	Features           []FeatureTrace `json:"features"`
}

// Verify loads all .feature files and test metadata under repoRoot, validates
// that there are no unknown scenario IDs and every active scenario has >= 1
// mapped test, and returns the deterministic traceability report.
func Verify(repoRoot string) (*Report, error) {
	features, err := LoadFeatures(repoRoot)
	if err != nil {
		return nil, err
	}
	mappings, err := ScanTests(repoRoot)
	if err != nil {
		return nil, err
	}

	knownIDs := make(map[string]Scenario)
	for _, ff := range features {
		for _, sc := range ff.Scenarios {
			if sc.ID != "" {
				knownIDs[sc.ID] = sc
			}
		}
	}

	byID := make(map[string][]TestMapping)
	var unknownErrors []string
	for _, m := range mappings {
		if _, exists := knownIDs[m.ScenarioID]; !exists {
			unknownErrors = append(unknownErrors, fmt.Sprintf("%s:%d (%s) references unknown scenario ID %q", m.File, m.Line, m.TestName, m.ScenarioID))
			continue
		}
		byID[m.ScenarioID] = append(byID[m.ScenarioID], m)
	}
	if len(unknownErrors) > 0 {
		sort.Strings(unknownErrors)
		return nil, fmt.Errorf("unknown scenario IDs in test metadata:\n  - %s", strings.Join(unknownErrors, "\n  - "))
	}

	rep := &Report{
		TotalFeatures:     len(features),
		TotalTestMappings: len(mappings),
	}

	for _, ff := range features {
		ft := FeatureTrace{
			File:           ff.File,
			Title:          ff.Title,
			TotalScenarios: len(ff.Scenarios),
		}
		for _, sc := range ff.Scenarios {
			rep.TotalScenarios++
			tests := append([]TestMapping(nil), byID[sc.ID]...)
			sortMappings(tests)
			covered := len(tests) > 0
			if sc.Active {
				rep.ActiveScenarios++
				ft.ActiveCount++
				if covered {
					rep.CoveredScenarios++
					ft.CoveredCount++
				} else {
					rep.UncoveredScenarios = append(rep.UncoveredScenarios, fmt.Sprintf("%s (%s:%d)", sc.ID, sc.File, sc.Line))
				}
			}
			ft.Scenarios = append(ft.Scenarios, ScenarioTrace{
				Scenario: sc,
				Tests:    tests,
				Covered:  covered,
			})
		}
		rep.Features = append(rep.Features, ft)
	}

	if len(rep.UncoveredScenarios) > 0 {
		return rep, fmt.Errorf("active scenarios without mapped tests (%d): %s", len(rep.UncoveredScenarios), strings.Join(rep.UncoveredScenarios, ", "))
	}

	return rep, nil
}
