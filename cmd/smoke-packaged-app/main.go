// Command smoke-packaged-app provides the CLI entrypoint for running the B3b L1
// packaged-app startup and bundle smoke suite via internal/packsmoke.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/packsmoke"
)

func main() {
	code := runCLI(os.Args[1:], envMapFromEnviron(os.Environ()), os.Stdout, os.Stderr)
	os.Exit(code)
}

func envMapFromEnviron(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, entry := range environ {
		if k, v, ok := strings.Cut(entry, "="); ok {
			m[k] = v
		}
	}
	return m
}

func runCLI(args []string, env map[string]string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	var (
		artifactZip          string
		artifactTGZ          string
		runID                string
		attempt              string
		headSHA              string
		artifactID           string
		artifactName         string
		apiDigest            string
		expectedRunID        string
		expectedHeadSHA      string
		expectedArtifactID   string
		expectedArtifactName string
		expectedSHA256       string
		repoRoot             string
		outDir               string
		totalTimeout         time.Duration
		teardownReserve      time.Duration
		finalizeReserve      time.Duration
		identityWindow       time.Duration
		auditTimeout         time.Duration
		postAuditWindow      time.Duration
		requireFrontendReady bool
		allowNative          bool
	)

	fs := flag.NewFlagSet("smoke-packaged-app", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&artifactZip, "artifact-zip", "", "path to downloaded GitHub Actions artifact ZIP containing sdlc-workbench.app.tgz")
	fs.StringVar(&artifactTGZ, "artifact-tgz", "", "path to direct sdlc-workbench.app.tgz archive")
	fs.StringVar(&runID, "run-id", "", "observed GitHub Actions workflow run ID")
	fs.StringVar(&attempt, "attempt", "", "observed GitHub Actions workflow run attempt")
	fs.StringVar(&headSHA, "head-sha", "", "observed workflow run head commit SHA")
	fs.StringVar(&artifactID, "artifact-id", "", "observed GitHub Actions artifact ID")
	fs.StringVar(&artifactName, "artifact-name", "", "observed GitHub Actions artifact name")
	fs.StringVar(&apiDigest, "api-digest", "", "expected sha256:... digest reported by GitHub Artifacts API")
	fs.StringVar(&expectedRunID, "expected-run-id", "", "expected GitHub Actions workflow run ID")
	fs.StringVar(&expectedHeadSHA, "expected-head-sha", "", "expected workflow run head commit SHA")
	fs.StringVar(&expectedArtifactID, "expected-artifact-id", "", "expected GitHub Actions artifact ID")
	fs.StringVar(&expectedArtifactName, "expected-artifact-name", "", "expected GitHub Actions artifact name")
	fs.StringVar(&expectedSHA256, "expected-sha256", "", "optional expected sha256:... digest of the input archive")
	fs.StringVar(&repoRoot, "repo-root", "", "path to repository root for reading tools/*/package.json pins")
	fs.StringVar(&outDir, "out-dir", "", "output directory for result.json, steps/*.json, and audit evidence")
	fs.DurationVar(&totalTimeout, "total-timeout", 0, "monotonic total deadline across all phases (0 uses packsmoke default)")
	fs.DurationVar(&teardownReserve, "teardown-reserve", 0, "budget reserved at end of run for bounded teardown (0 uses packsmoke default)")
	fs.DurationVar(&finalizeReserve, "finalize-reserve", 0, "budget reserved at end of run for evidence finalization (0 uses packsmoke default)")
	fs.DurationVar(&identityWindow, "identity-window", 0, "post-launch identity survival window (0 uses packsmoke default)")
	fs.DurationVar(&auditTimeout, "audit-timeout", 0, "timeout for observing audit checkpoints (0 uses packsmoke default)")
	fs.DurationVar(&postAuditWindow, "post-audit-window", 0, "post-audit survival window before teardown (0 uses packsmoke default)")
	fs.BoolVar(&requireFrontendReady, "require-frontend-ready", true, "require frontend_ready checkpoint in audit.jsonl")
	fs.BoolVar(&allowNative, "allow-native", false, "explicitly allow native .app execution (also requires B3B_ALLOW_NATIVE=1)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected positional arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}

	zipPath := strings.TrimSpace(artifactZip)
	tgzPath := strings.TrimSpace(artifactTGZ)
	if zipPath == "" && tgzPath == "" {
		fmt.Fprintln(stderr, "missing required flag: specify either --artifact-zip or --artifact-tgz")
		return 2
	}
	if zipPath != "" && tgzPath != "" {
		fmt.Fprintln(stderr, "--artifact-zip and --artifact-tgz are mutually exclusive")
		return 2
	}

	artifactPath := zipPath
	if artifactPath == "" {
		artifactPath = tgzPath
	}

	cfg := packsmoke.Config{
		Artifact: packsmoke.ArtifactInput{
			Path:                 artifactPath,
			RunID:                runID,
			ExpectedRunID:        expectedRunID,
			Attempt:              attempt,
			HeadSHA:              headSHA,
			ExpectedHeadSHA:      expectedHeadSHA,
			ArtifactID:           artifactID,
			ExpectedArtifactID:   expectedArtifactID,
			ArtifactName:         artifactName,
			ExpectedArtifactName: expectedArtifactName,
			APIDigest:            apiDigest,
			ExpectedSHA256:       expectedSHA256,
		},
		OutputDir:            outDir,
		RepoRoot:             repoRoot,
		AllowNative:          allowNative,
		FakeMode:             false,
		RequireFrontendReady: packsmoke.BoolPtr(requireFrontendReady),
		EnvLookup: func(k string) string {
			if env == nil {
				return ""
			}
			return env[k]
		},
		TotalTimeout:    totalTimeout,
		TeardownReserve: teardownReserve,
		FinalizeReserve: finalizeReserve,
		IdentityWindow:  identityWindow,
		ObserveTimeout:  auditTimeout,
		PostAuditWindow: postAuditWindow,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	res, err := packsmoke.Run(ctx, cfg)
	printSummary(stdout, stderr, cfg.OutputDir, res, err)

	if err == nil && res != nil && res.Overall == packsmoke.OverallPass && res.ExitCode == 0 {
		return 0
	}
	if res != nil && res.ExitCode != 0 {
		return res.ExitCode
	}
	return 1
}

func printSummary(stdout, stderr io.Writer, outDir string, res *packsmoke.Result, runErr error) {
	if res != nil {
		fmt.Fprintf(stdout, "overall=%s exit_code=%d mode=%s\n", res.Overall, res.ExitCode, res.Mode)
		if strings.TrimSpace(outDir) != "" {
			fmt.Fprintf(stdout, "result_json=%s\n", filepath.Join(outDir, "result.json"))
		} else {
			fmt.Fprintln(stdout, "result_json=(not written: --out-dir not set)")
		}
		for _, st := range res.Steps {
			if st.Message != "" {
				fmt.Fprintf(stdout, "step=%s status=%s rc=%d duration_ms=%d message=%s\n",
					st.Name, st.Status, st.RC, st.DurationMS, st.Message)
			} else {
				fmt.Fprintf(stdout, "step=%s status=%s rc=%d duration_ms=%d\n",
					st.Name, st.Status, st.RC, st.DurationMS)
			}
		}
		fmt.Fprintf(stdout, "teardown custody=%s exited=%v cleanup_incomplete=%v term_converged=%v residual=%d\n",
			res.Teardown.Custody, res.Teardown.Exited, res.Teardown.CleanupIncomplete, res.Teardown.TermConverged, res.Teardown.Residual)
	}
	if runErr != nil {
		fmt.Fprintf(stderr, "smoke-packaged-app failed: %v\n", runErr)
	} else if res != nil && res.Error != "" {
		fmt.Fprintf(stderr, "smoke-packaged-app failed: %s\n", res.Error)
	}
}
