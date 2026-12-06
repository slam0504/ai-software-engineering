package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type ciWorkflow struct {
	Name string                 `yaml:"name"`
	On   map[string]any         `yaml:"on"`
	Jobs map[string]ciJobConfig `yaml:"jobs"`
}

type ciJobConfig struct {
	Name           string            `yaml:"name"`
	Needs          any               `yaml:"needs"`
	If             string            `yaml:"if"`
	RunsOn         string            `yaml:"runs-on"`
	TimeoutMinutes int               `yaml:"timeout-minutes"`
	Permissions    map[string]string `yaml:"permissions"`
	Steps          []ciStepConfig    `yaml:"steps"`
}

type ciStepConfig struct {
	Name  string         `yaml:"name"`
	Uses  string         `yaml:"uses"`
	If    string         `yaml:"if"`
	Shell string         `yaml:"shell"`
	Env   map[string]any `yaml:"env"`
	With  map[string]any `yaml:"with"`
	Run   string         `yaml:"run"`
}

func parseStringList(v any) []string {
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) == "" {
			return nil
		}
		return []string{x}
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func TestCIWorkflowB3bL1SmokeStructure(t *testing.T) {
	ciPath := filepath.Join("..", "..", ".github", "workflows", "ci.yml")
	raw, err := os.ReadFile(ciPath)
	if err != nil {
		t.Fatalf("read %s: %v", ciPath, err)
	}

	var wf ciWorkflow
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatalf("unmarshal %s: %v", ciPath, err)
	}

	expectedJobs := []string{"frontend", "go", "wails-build", "checksums", "b3b-l1-smoke"}
	if len(wf.Jobs) != len(expectedJobs) {
		t.Fatalf("expected %d jobs, got %d (%v)", len(expectedJobs), len(wf.Jobs), wf.Jobs)
	}
	for _, jobID := range expectedJobs {
		job, ok := wf.Jobs[jobID]
		if !ok {
			t.Fatalf("missing job %q in ci.yml", jobID)
		}
		if job.Name != jobID {
			t.Fatalf("job %q has unexpected name %q", jobID, job.Name)
		}
	}

	for _, prJob := range []string{"frontend", "go", "wails-build", "checksums"} {
		if wf.Jobs[prJob].If != "" {
			t.Fatalf("existing PR required check job %q must not gain an if condition, got %q", prJob, wf.Jobs[prJob].If)
		}
	}

	smoke := wf.Jobs["b3b-l1-smoke"]
	needs := parseStringList(smoke.Needs)
	if !slices.Contains(needs, "wails-build") {
		t.Fatalf("b3b-l1-smoke needs must include wails-build, got %v", needs)
	}
	if smoke.RunsOn != "macos-15-intel" {
		t.Fatalf("b3b-l1-smoke runs-on must be macos-15-intel, got %q", smoke.RunsOn)
	}
	if smoke.TimeoutMinutes != 20 {
		t.Fatalf("b3b-l1-smoke timeout-minutes must be 20, got %d", smoke.TimeoutMinutes)
	}
	if smoke.Permissions["contents"] != "read" || smoke.Permissions["actions"] != "read" {
		t.Fatalf("b3b-l1-smoke permissions must grant contents:read and actions:read, got %v", smoke.Permissions)
	}

	wantIf := "(github.event_name == 'push' && github.ref == 'refs/heads/main') || github.event_name == 'workflow_dispatch'"
	if strings.TrimSpace(smoke.If) != wantIf {
		t.Fatalf("b3b-l1-smoke if mismatch:\ngot:  %q\nwant: %q", smoke.If, wantIf)
	}
	if strings.Contains(smoke.If, "pull_request") {
		t.Fatalf("b3b-l1-smoke must never run on pull_request: %q", smoke.If)
	}

	expectedPinnedUses := map[string]string{
		"actions/checkout":        "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",
		"actions/setup-go":        "actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e",
		"actions/setup-node":      "actions/setup-node@820762786026740c76f36085b0efc47a31fe5020",
		"actions/upload-artifact": "actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a",
	}
	seenActions := make(map[string]bool)
	var uploadSteps []ciStepConfig
	var foundSmokeRun bool

	for _, step := range smoke.Steps {
		if strings.Contains(step.Run, "${{") {
			t.Fatalf("step %q contains ${{ directly inside run:; must pass via env:", step.Name)
		}
		if step.Uses != "" {
			matchedPrefix := false
			for prefix, pinned := range expectedPinnedUses {
				if strings.HasPrefix(step.Uses, prefix+"@") {
					matchedPrefix = true
					if step.Uses != pinned {
						t.Fatalf("step uses %q, expected pinned %q", step.Uses, pinned)
					}
					seenActions[prefix] = true
				}
			}
			if !matchedPrefix {
				t.Fatalf("unexpected action in b3b-l1-smoke: %q", step.Uses)
			}
			if strings.HasPrefix(step.Uses, "actions/setup-go@") {
				if step.With["go-version"] != "1.26.5" {
					t.Fatalf("setup-go go-version must be 1.26.5, got %v", step.With["go-version"])
				}
			}
			if strings.HasPrefix(step.Uses, "actions/setup-node@") {
				if step.With["node-version"] != "26" {
					t.Fatalf("setup-node node-version must be 26, got %v", step.With["node-version"])
				}
			}
			if strings.HasPrefix(step.Uses, "actions/upload-artifact@") {
				uploadSteps = append(uploadSteps, step)
			}
		}
		if strings.Contains(step.Run, "./cmd/smoke-packaged-app") {
			foundSmokeRun = true
			if step.Env["B3B_ALLOW_NATIVE"] != "1" {
				t.Fatalf("smoke CLI step must set env B3B_ALLOW_NATIVE='1', got %v", step.Env["B3B_ALLOW_NATIVE"])
			}
			for _, requiredArg := range []string{
				"--allow-native",
				"--artifact-zip b3b-l1-evidence/wails-app-tar.zip",
				"--out-dir b3b-l1-evidence",
				"b3b-l1-evidence/smoke-cli.out",
				"b3b-l1-evidence/smoke-cli.rc",
			} {
				if !strings.Contains(step.Run, requiredArg) {
					t.Fatalf("smoke CLI step missing %q in run script:\n%s", requiredArg, step.Run)
				}
			}
		}
	}

	for prefix := range expectedPinnedUses {
		if !seenActions[prefix] {
			t.Fatalf("b3b-l1-smoke missing expected action %q", prefix)
		}
	}
	if !foundSmokeRun {
		t.Fatalf("b3b-l1-smoke missing step invoking ./cmd/smoke-packaged-app")
	}

	if len(uploadSteps) != 1 {
		t.Fatalf("expected exactly 1 upload-artifact step in b3b-l1-smoke, got %d", len(uploadSteps))
	}
	up := uploadSteps[0]
	if strings.TrimSpace(up.If) != "always()" {
		t.Fatalf("upload-artifact step must have if: always(), got %q", up.If)
	}
	if up.With["if-no-files-found"] != "error" {
		t.Fatalf("upload-artifact step must have if-no-files-found: error, got %v", up.With["if-no-files-found"])
	}
	if up.With["include-hidden-files"] != true {
		t.Fatalf("upload-artifact step must have include-hidden-files: true, got %v", up.With["include-hidden-files"])
	}
	if up.With["path"] != "b3b-l1-evidence" {
		t.Fatalf("upload-artifact step must upload b3b-l1-evidence, got %v", up.With["path"])
	}
}
