package bddtrace

import (
	"encoding/json"
	"fmt"
	"strings"
)

// FormatMarkdown renders a deterministic Markdown acceptance traceability report.
func FormatMarkdown(r *Report) string {
	var b strings.Builder
	b.WriteString("# BDD Acceptance Traceability Report\n\n")
	fmt.Fprintf(&b, "- Features: %d\n", r.TotalFeatures)
	fmt.Fprintf(&b, "- Scenarios: %d total (%d active, %d covered, %d uncovered)\n",
		r.TotalScenarios, r.ActiveScenarios, r.CoveredScenarios, len(r.UncoveredScenarios))
	fmt.Fprintf(&b, "- Test Mappings: %d (many-to-many)\n\n", r.TotalTestMappings)

	if len(r.UncoveredScenarios) > 0 {
		b.WriteString("## Uncovered Active Scenarios\n\n")
		for _, id := range r.UncoveredScenarios {
			fmt.Fprintf(&b, "- %s\n", id)
		}
		b.WriteString("\n")
	}

	for _, ft := range r.Features {
		fmt.Fprintf(&b, "## %s — %s (%d/%d active covered)\n\n", ft.File, ft.Title, ft.CoveredCount, ft.ActiveCount)
		b.WriteString("| Scenario ID | Active | Scenario | Mapped Tests |\n")
		b.WriteString("|---|---|---|---|\n")
		for _, st := range ft.Scenarios {
			activeStr := "yes"
			if !st.Scenario.Active {
				activeStr = "no"
			}
			var testRefs []string
			for _, tm := range st.Tests {
				testRefs = append(testRefs, fmt.Sprintf("`%s:%d` (%s, `%s`)", tm.File, tm.Line, tm.Layer, escapePipe(tm.TestName)))
			}
			mapped := strings.Join(testRefs, "<br>")
			if mapped == "" {
				mapped = "_NONE_"
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n",
				escapePipe(st.Scenario.ID),
				activeStr,
				escapePipe(st.Scenario.Title),
				mapped,
			)
		}
		b.WriteString("\n")
	}

	return b.String()
}

// FormatJSON renders a deterministic indented JSON traceability report.
func FormatJSON(r *Report) ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

func escapePipe(s string) string {
	return strings.ReplaceAll(s, "|", "\\|")
}
