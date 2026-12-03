package forge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testBaseURL = "https://api.github.test"
	testULID1   = "01ARZ3NDEKTSV4RRFFQ69G5FAV"
	testULID2   = "01BX5ZZKBKACTAV9WEVGEMMVRZ"
	testSHA1    = "1111111111111111111111111111111111111111"
	testSHA2    = "2222222222222222222222222222222222222222"
)

func testTokenProvider(tok string) TokenProvider {
	return func(context.Context) (string, error) { return tok, nil }
}

// handlerRoundTripper 透過 net/http/httptest.ResponseRecorder 直接驅動 http.Handler，
// 完整走過 http.Client / Request / Response 管線且不依賴本機 TCP port（sandbox 安全、零競態）。
type handlerRoundTripper struct {
	handler http.Handler
}

func (rt handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	rec := httptest.NewRecorder()
	cloned := req.Clone(req.Context())
	if cloned.Body == nil {
		cloned.Body = http.NoBody
	}
	rt.handler.ServeHTTP(rec, cloned)
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	resp := rec.Result()
	resp.Request = req
	return resp, nil
}

func newTestGitHubForge(t *testing.T, handler http.Handler) *GitHubForge {
	t.Helper()
	f, err := NewGitHubForge(GitHubConfig{
		BaseURL:       testBaseURL,
		HTTPClient:    &http.Client{Transport: handlerRoundTripper{handler: handler}},
		TokenProvider: testTokenProvider("ghp_test_secret"),
	})
	if err != nil {
		t.Fatalf("NewGitHubForge: %v", err)
	}
	return f
}

func TestGitHubForgeNoMergeMethod(t *testing.T) {
	typ := reflect.TypeOf((*GitHubForge)(nil))
	for i := 0; i < typ.NumMethod(); i++ {
		name := typ.Method(i).Name
		if strings.Contains(strings.ToLower(name), "merge") {
			t.Fatalf("B5 §6 禁止 merge 方法，卻發現 %s", name)
		}
	}
	iface := reflect.TypeOf((*Forge)(nil)).Elem()
	for i := 0; i < iface.NumMethod(); i++ {
		name := iface.Method(i).Name
		if strings.Contains(strings.ToLower(name), "merge") {
			t.Fatalf("Forge interface 禁止 merge 方法，卻發現 %s", name)
		}
	}
}

func TestNewGitHubForgeConfigValidation(t *testing.T) {
	f, err := NewGitHubForge(GitHubConfig{TokenProvider: testTokenProvider("tok")})
	if err != nil {
		t.Fatalf("預設 BaseURL 應成功：%v", err)
	}
	if f.baseURL.String() != DefaultGitHubBaseURL {
		t.Fatalf("got BaseURL=%q, want %q", f.baseURL.String(), DefaultGitHubBaseURL)
	}

	if _, err := NewGitHubForge(GitHubConfig{
		BaseURL:       "://bad-url",
		TokenProvider: testTokenProvider("tok"),
	}); err == nil {
		t.Fatal("無效 BaseURL 應失敗")
	}

	if _, err := NewGitHubForge(GitHubConfig{
		BaseURL:       "ftp://api.github.com",
		TokenProvider: testTokenProvider("tok"),
	}); err == nil {
		t.Fatal("非 http/https BaseURL 應失敗")
	}

	if _, err := NewGitHubForge(GitHubConfig{}); err == nil {
		t.Fatal("缺少 TokenProvider 應失敗")
	}
}

func TestGitHubForgeEnsurePullRequest(t *testing.T) {
	repo := RepoID{Owner: "slam0504", Repo: "ai-software-engineering"}
	headRef := BranchRef("refs/heads/feat/task1")
	baseRef := BranchRef("refs/heads/main")

	t.Run("create_when_zero_open_prs", func(t *testing.T) {
		var gotAuth, gotAPIVer string
		var postBody map[string]string
		var postCalls atomic.Int32

		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			gotAPIVer = r.Header.Get("X-GitHub-Api-Version")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/repos/slam0504/ai-software-engineering/pulls":
				if q := r.URL.Query(); q.Get("state") != "open" || q.Get("head") != "slam0504:feat/task1" || q.Get("base") != "main" {
					t.Fatalf("unexpected query params: %v", q)
				}
				_ = json.NewEncoder(w).Encode([]any{})
			case r.Method == http.MethodPost && r.URL.Path == "/repos/slam0504/ai-software-engineering/pulls":
				postCalls.Add(1)
				if err := json.NewDecoder(r.Body).Decode(&postBody); err != nil {
					t.Fatal(err)
				}
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"number": 42})
			default:
				t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
			}
		}))

		pr, err := f.EnsurePullRequest(context.Background(), repo, headRef, baseRef, testULID1, PRMeta{
			Title: "Implement C1b",
			Body:  "PR summary",
		})
		if err != nil {
			t.Fatalf("EnsurePullRequest: %v", err)
		}
		if pr.Number != 42 {
			t.Fatalf("got PR #%d, want #42", pr.Number)
		}
		if postCalls.Load() != 1 {
			t.Fatalf("want 1 POST call, got %d", postCalls.Load())
		}
		if gotAuth != "Bearer ghp_test_secret" {
			t.Fatalf("Authorization=%q", gotAuth)
		}
		if gotAPIVer != githubAPIVersion {
			t.Fatalf("X-GitHub-Api-Version=%q", gotAPIVer)
		}
		if postBody["title"] != "Implement C1b" || postBody["head"] != "feat/task1" || postBody["base"] != "main" {
			t.Fatalf("unexpected POST body: %+v", postBody)
		}
		if !strings.Contains(postBody["body"], "taskrun:"+testULID1) || !strings.Contains(postBody["body"], "PR summary") {
			t.Fatalf("body must contain original body + taskrun marker: %q", postBody["body"])
		}
	})

	t.Run("idempotent_reuse_when_one_open_pr_with_matching_marker", func(t *testing.T) {
		var postCalls atomic.Int32
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				postCalls.Add(1)
				t.Fatal("must not POST when matching open PR already exists")
			}
			if r.URL.Query().Get("page") == "" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/repos/slam0504/ai-software-engineering/pulls?page=2>; rel="next"`, testBaseURL))
				// Page 1 has unrelated PR
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{"number": 10, "state": "open", "body": "other", "head": map[string]any{"ref": "other"}, "base": map[string]any{"ref": "main"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number": 77,
					"state":  "open",
					"body":   "Summary\n\n<!-- taskrun:" + testULID1 + " -->",
					"head":   map[string]any{"ref": "feat/task1"},
					"base":   map[string]any{"ref": "main"},
				},
			})
		}))

		pr, err := f.EnsurePullRequest(context.Background(), repo, headRef, baseRef, testULID1, PRMeta{Title: "T"})
		if err != nil {
			t.Fatalf("EnsurePullRequest: %v", err)
		}
		if pr.Number != 77 || postCalls.Load() != 0 {
			t.Fatalf("got pr=%+v postCalls=%d", pr, postCalls.Load())
		}
	})

	t.Run("reuse_matching_marker_in_label", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Fatalf("unexpected %s", r.Method)
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number": 88,
					"state":  "open",
					"body":   "no marker in body",
					"labels": []map[string]any{{"name": "taskrun:" + testULID1}},
					"head":   map[string]any{"ref": "feat/task1"},
					"base":   map[string]any{"ref": "main"},
				},
			})
		}))
		pr, err := f.EnsurePullRequest(context.Background(), repo, headRef, baseRef, testULID1, PRMeta{Title: "T"})
		if err != nil || pr.Number != 88 {
			t.Fatalf("got %+v, err=%v", pr, err)
		}
	})

	t.Run("fail_loud_on_missing_marker", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Fatal("must not POST on missing marker")
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number": 55,
					"state":  "open",
					"body":   "manual PR without marker",
					"head":   map[string]any{"ref": "feat/task1"},
					"base":   map[string]any{"ref": "main"},
				},
			})
		}))
		_, err := f.EnsurePullRequest(context.Background(), repo, headRef, baseRef, testULID1, PRMeta{Title: "T"})
		if err == nil || !strings.Contains(err.Error(), "missing") {
			t.Fatalf("expected missing marker error, got %v", err)
		}
	})

	t.Run("fail_loud_on_marker_mismatch", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Fatal("must not POST on marker mismatch")
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number": 56,
					"state":  "open",
					"body":   "<!-- taskrun:" + testULID2 + " -->",
					"head":   map[string]any{"ref": "feat/task1"},
					"base":   map[string]any{"ref": "main"},
				},
			})
		}))
		_, err := f.EnsurePullRequest(context.Background(), repo, headRef, baseRef, testULID1, PRMeta{Title: "T"})
		if err == nil || !strings.Contains(err.Error(), "mismatched") {
			t.Fatalf("expected mismatched marker error, got %v", err)
		}
	})

	t.Run("fail_loud_on_multiple_open_prs", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Fatal("must not POST on multiple open PRs")
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number": 101,
					"state":  "open",
					"body":   "<!-- taskrun:" + testULID1 + " -->",
					"head":   map[string]any{"ref": "feat/task1"},
					"base":   map[string]any{"ref": "main"},
				},
				{
					"number": 102,
					"state":  "open",
					"body":   "<!-- taskrun:" + testULID1 + " -->",
					"head":   map[string]any{"ref": "feat/task1"},
					"base":   map[string]any{"ref": "main"},
				},
			})
		}))
		_, err := f.EnsurePullRequest(context.Background(), repo, headRef, baseRef, testULID1, PRMeta{Title: "T"})
		if err == nil || !strings.Contains(err.Error(), "multiple") {
			t.Fatalf("expected multiple open PRs error, got %v", err)
		}
	})

	t.Run("reject_non_refs_heads_or_bad_ulid", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("should fail validation before HTTP request")
		}))
		if _, err := f.EnsurePullRequest(context.Background(), repo, BranchRef("feat/x"), baseRef, testULID1, PRMeta{}); err == nil {
			t.Fatal("headRef without refs/heads/ must fail")
		}
		if _, err := f.EnsurePullRequest(context.Background(), repo, headRef, BranchRef("main"), testULID1, PRMeta{}); err == nil {
			t.Fatal("baseRef without refs/heads/ must fail")
		}
		if _, err := f.EnsurePullRequest(context.Background(), repo, headRef, baseRef, "not-a-ulid", PRMeta{}); err == nil {
			t.Fatal("invalid taskRunID must fail")
		}
	})
}

func TestGitHubForgeGetPullRequest(t *testing.T) {
	repo := RepoID{Owner: "o", Repo: "r"}
	cases := []struct {
		name    string
		payload map[string]any
		want    PRState
	}{
		{
			name: "open",
			payload: map[string]any{
				"state":  "open",
				"merged": false,
				"head":   map[string]any{"sha": testSHA1},
				"base":   map[string]any{"sha": testSHA2},
			},
			want: PRState{HeadOID: OID(testSHA1), BaseOID: OID(testSHA2), State: "open"},
		},
		{
			name: "closed_unmerged",
			payload: map[string]any{
				"state":  "closed",
				"merged": false,
				"head":   map[string]any{"sha": testSHA1},
				"base":   map[string]any{"sha": testSHA2},
			},
			want: PRState{HeadOID: OID(testSHA1), BaseOID: OID(testSHA2), State: "closed"},
		},
		{
			name: "merged",
			payload: map[string]any{
				"state":     "closed",
				"merged":    true,
				"merged_at": "2026-09-07T01:00:00Z",
				"head":      map[string]any{"sha": testSHA1},
				"base":      map[string]any{"sha": testSHA2},
			},
			want: PRState{HeadOID: OID(testSHA1), BaseOID: OID(testSHA2), State: "merged"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/o/r/pulls/12" {
					t.Fatalf("unexpected path: %s", r.URL.Path)
				}
				_ = json.NewEncoder(w).Encode(tc.payload)
			}))
			got, err := f.GetPullRequest(context.Background(), repo, PRRef{Number: 12})
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestGitHubForgeGetRequiredChecks(t *testing.T) {
	repo := RepoID{Owner: "o", Repo: "r"}
	head := OID(testSHA1)

	t.Run("paginated_rulesets_check_runs_and_commit_statuses_preserving_fields", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/o/r/pulls/5":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"number": 5,
					"state":  "open",
					"head":   map[string]any{"ref": "feat", "sha": testSHA1},
					"base":   map[string]any{"ref": "main", "sha": testSHA2},
				})
			case "/repos/o/r/rules/branches/main":
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"type": "required_status_checks",
						"parameters": map[string]any{
							"required_status_checks": []map[string]any{
								{"context": "go", "integration_id": 15368},
								{"context": "legacy/status", "integration_id": nil},
								{"context": "missing-check", "integration_id": 15368},
							},
						},
					},
				})
			case "/repos/o/r/branches/main/protection/required_status_checks":
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"message": "Branch not protected"})
			case "/repos/o/r/commits/" + testSHA1 + "/check-runs":
				if r.URL.Query().Get("page") == "" {
					w.Header().Set("Link", fmt.Sprintf(`<%s/repos/o/r/commits/%s/check-runs?page=2>; rel="next"`, testBaseURL, testSHA1))
					_ = json.NewEncoder(w).Encode(map[string]any{
						"check_runs": []map[string]any{
							{
								"id":         1001,
								"name":       "go",
								"head_sha":   testSHA1,
								"status":     "completed",
								"conclusion": "success",
								"started_at": "2026-09-07T01:00:00Z",
								"app":        map[string]any{"id": 15368},
							},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"check_runs": []map[string]any{
						{
							"id":         1002,
							"name":       "lint",
							"head_sha":   testSHA1,
							"status":     "in_progress",
							"conclusion": nil,
							"started_at": "2026-09-07T01:02:00Z",
							"app":        map[string]any{"id": 15368},
						},
					},
				})
			case "/repos/o/r/commits/" + testSHA1 + "/status":
				if r.URL.Query().Get("page") == "" {
					w.Header().Set("Link", fmt.Sprintf(`<%s/repos/o/r/commits/%s/status?page=2>; rel="next"`, testBaseURL, testSHA1))
					_ = json.NewEncoder(w).Encode(map[string]any{
						"sha": testSHA1,
						"statuses": []map[string]any{
							{
								"id":         1001, // intentional collision with CheckRun ID to verify RunID uniqueness
								"context":    "legacy/status",
								"state":      "pending",
								"updated_at": "2026-09-07T01:03:00Z",
								"app_id":     99,
							},
						},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"sha": testSHA1,
					"statuses": []map[string]any{
						{
							"id":         2002,
							"context":    "external/scan",
							"state":      "success",
							"created_at": "2026-09-07T01:04:00Z",
							"app":        map[string]any{"id": 777},
						},
					},
				})
			default:
				t.Fatalf("unexpected request: %s %s", r.Method, r.URL.String())
			}
		}))

		rc, err := f.GetRequiredChecks(context.Background(), repo, PRRef{Number: 5}, head)
		if err != nil {
			t.Fatalf("GetRequiredChecks: %v", err)
		}
		if len(rc.Required) != 3 {
			t.Fatalf("want 3 required refs, got %+v", rc.Required)
		}
		if rc.Required[0].Context != "go" || rc.Required[0].AppID == nil || *rc.Required[0].AppID != 15368 {
			t.Fatalf("required[0]=%+v", rc.Required[0])
		}
		if rc.Required[1].Context != "legacy/status" || rc.Required[1].AppID != nil {
			t.Fatalf("required[1] should preserve nil AppID: %+v", rc.Required[1])
		}

		if len(rc.Runs) != 4 {
			t.Fatalf("want 4 runs across paginated check-runs & statuses, got %+v", rc.Runs)
		}

		seenRunIDs := map[int64]bool{}
		byName := map[string]CheckRun{}
		for _, r := range rc.Runs {
			if seenRunIDs[r.RunID] {
				t.Fatalf("duplicate RunID %d", r.RunID)
			}
			seenRunIDs[r.RunID] = true
			byName[r.Name] = r
		}

		// Completed check run
		if goRun := byName["go"]; goRun.AppID != 15368 || goRun.RunID != 1001 || goRun.HeadOID != head ||
			goRun.Status != "completed" || goRun.Conclusion != "success" || goRun.StartedAt != "2026-09-07T01:00:00Z" {
			t.Fatalf("unexpected go run: %+v", goRun)
		}
		// Pending check run
		if lintRun := byName["lint"]; lintRun.Status != "in_progress" || lintRun.Conclusion != "" {
			t.Fatalf("unexpected pending lint run: %+v", lintRun)
		}
		// Pending commit status preserving Context & AppID
		if legacyRun := byName["legacy/status"]; legacyRun.AppID != 99 || legacyRun.Status != "in_progress" ||
			legacyRun.Conclusion != "" || legacyRun.StartedAt != "2026-09-07T01:03:00Z" {
			t.Fatalf("unexpected pending commit status: %+v", legacyRun)
		}
		// Completed commit status preserving Context & AppID
		if extRun := byName["external/scan"]; extRun.AppID != 777 || extRun.RunID != 2002 ||
			extRun.Status != "completed" || extRun.Conclusion != "success" {
			t.Fatalf("unexpected completed commit status: %+v", extRun)
		}
		// Missing check is absent from Runs while present in Required
		if _, exists := byName["missing-check"]; exists {
			t.Fatal("missing-check should not appear in Runs")
		}
	})

	t.Run("classic_branch_protection_preserves_context_and_app_id_without_duplicating_contexts", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/o/r/pulls/9":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"number": 9, "state": "open",
					"head": map[string]any{"ref": "feat", "sha": testSHA1},
					"base": map[string]any{"ref": "release/v1", "sha": testSHA2},
				})
			case "/repos/o/r/rules/branches/release/v1":
				w.WriteHeader(http.StatusNotFound)
			case "/repos/o/r/branches/release/v1/protection/required_status_checks":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"contexts": []string{"ci/build", "ci/lint"},
					"checks": []map[string]any{
						{"context": "ci/build", "app_id": 15368},
						{"context": "ci/lint", "app_id": nil},
					},
				})
			case "/repos/o/r/commits/" + testSHA1 + "/check-runs":
				_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": []any{}})
			case "/repos/o/r/commits/" + testSHA1 + "/status":
				_ = json.NewEncoder(w).Encode(map[string]any{"sha": testSHA1, "statuses": []any{}})
			default:
				t.Fatalf("unexpected path: %s (raw=%s)", r.URL.Path, r.URL.RawPath)
			}
		}))

		rc, err := f.GetRequiredChecks(context.Background(), repo, PRRef{Number: 9}, head)
		if err != nil {
			t.Fatal(err)
		}
		if len(rc.Required) != 2 {
			t.Fatalf("must not duplicate checks & contexts; got %+v", rc.Required)
		}
		if rc.Required[0].Context != "ci/build" || rc.Required[0].AppID == nil || *rc.Required[0].AppID != 15368 {
			t.Fatalf("req[0]=%+v", rc.Required[0])
		}
		if rc.Required[1].Context != "ci/lint" || rc.Required[1].AppID != nil {
			t.Fatalf("req[1]=%+v", rc.Required[1])
		}
	})

	t.Run("fail_closed_when_both_rules_and_protection_404", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/repos/o/r/pulls/5" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"number": 5, "state": "open",
					"head": map[string]any{"ref": "feat", "sha": testSHA1},
					"base": map[string]any{"ref": "main", "sha": testSHA2},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		_, err := f.GetRequiredChecks(context.Background(), repo, PRRef{Number: 5}, head)
		if err == nil || !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound fail closed, got %v", err)
		}
	})
}

func TestGitHubForgeGetReviews(t *testing.T) {
	repo := RepoID{Owner: "o", Repo: "r"}

	f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/pulls/3/reviews" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/o/r/pulls/3/reviews?page=2>; rel="next"`, testBaseURL))
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":           101,
					"user":         map[string]any{"login": "alice"},
					"state":        "APPROVED",
					"commit_id":    testSHA1,
					"submitted_at": "2026-09-07T09:00:00.123456+08:00",
				},
				{
					"id":           102,
					"user":         map[string]any{"login": "bob"},
					"state":        "CHANGES_REQUESTED",
					"commit_id":    testSHA1,
					"submitted_at": "2026-09-07T01:05:00+00:00",
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"id":           103,
				"user":         map[string]any{"login": "carol"},
				"state":        "DISMISSED",
				"commit_id":    testSHA1,
				"submitted_at": "2026-09-07T01:10:00Z",
			},
			{
				"id":           104,
				"user":         map[string]any{"login": "dave"},
				"state":        "COMMENTED",
				"commit_id":    testSHA1,
				"submitted_at": "2026-09-07T01:11:00Z",
			},
			{
				"id":           105,
				"user":         map[string]any{"login": "eve"},
				"state":        "PENDING",
				"commit_id":    testSHA1,
				"submitted_at": nil,
			},
		})
	}))

	reviews, err := f.GetReviews(context.Background(), repo, PRRef{Number: 3})
	if err != nil {
		t.Fatalf("GetReviews: %v", err)
	}
	if len(reviews) != 5 {
		t.Fatalf("want all 5 reviews across pages without filtering, got %+v", reviews)
	}

	// Verify CHANGES_REQUESTED is preserved
	if reviews[1].ReviewerLogin != "bob" || reviews[1].State != "CHANGES_REQUESTED" {
		t.Fatalf("CHANGES_REQUESTED must not be filtered: %+v", reviews[1])
	}
	// Verify UTC RFC3339Nano normalization (+08:00 -> UTC, fractional seconds kept, +00:00 -> Z)
	if reviews[0].SubmittedAt != "2026-09-07T01:00:00.123456Z" {
		t.Fatalf("SubmittedAt[0]=%q, want UTC RFC3339Nano", reviews[0].SubmittedAt)
	}
	if reviews[1].SubmittedAt != "2026-09-07T01:05:00Z" {
		t.Fatalf("SubmittedAt[1]=%q, want UTC RFC3339Nano", reviews[1].SubmittedAt)
	}
	if reviews[4].State != "PENDING" || reviews[4].SubmittedAt != "" {
		t.Fatalf("PENDING review=%+v", reviews[4])
	}
}

func TestGitHubForgeGetCollaboratorPermission(t *testing.T) {
	repo := RepoID{Owner: "o", Repo: "r"}

	for _, perm := range []Permission{PermissionAdmin, PermissionMaintain, PermissionWrite, PermissionRead, PermissionNone} {
		perm := perm
		t.Run("valid_"+string(perm), func(t *testing.T) {
			f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/o/r/collaborators/alice/permission" {
					t.Fatalf("unexpected path: %s", r.URL.Path)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"permission": string(perm),
					"user":       map[string]any{"login": "alice"},
				})
			}))
			got, err := f.GetCollaboratorPermission(context.Background(), repo, "alice")
			if err != nil || got != perm {
				t.Fatalf("got (%q, %v), want (%q, nil)", got, err, perm)
			}
		})
	}

	t.Run("fail_closed_on_404_missing_user", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "ghost is not a user"})
		}))
		_, err := f.GetCollaboratorPermission(context.Background(), repo, "ghost")
		if err == nil || !errors.Is(err, ErrNotFound) {
			t.Fatalf("404 must fail closed with ErrNotFound, got %v", err)
		}
	})

	t.Run("fail_closed_on_unknown_permission", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"permission": "triage"})
		}))
		_, err := f.GetCollaboratorPermission(context.Background(), repo, "alice")
		if err == nil || !errors.Is(err, ErrInvalidPayload) {
			t.Fatalf("unknown permission must fail closed, got %v", err)
		}
	})

	t.Run("fail_closed_on_empty_login", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Fatal("should fail before HTTP call")
		}))
		if _, err := f.GetCollaboratorPermission(context.Background(), repo, ""); err == nil {
			t.Fatal("empty login must fail closed")
		}
	})
}

func TestGitHubForgeErrorCases(t *testing.T) {
	repo := RepoID{Owner: "o", Repo: "r"}

	t.Run("401_unauthorized", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Bad credentials"})
		}))
		_, err := f.GetPullRequest(context.Background(), repo, PRRef{Number: 1})
		if !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("want ErrUnauthorized, got %v", err)
		}
	})

	t.Run("403_forbidden", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Resource not accessible by integration"})
		}))
		_, err := f.GetReviews(context.Background(), repo, PRRef{Number: 1})
		if !errors.Is(err, ErrForbidden) || errors.Is(err, ErrRateLimited) {
			t.Fatalf("want ErrForbidden (not rate limited), got %v", err)
		}
	})

	t.Run("429_rate_limit", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Too many requests"})
		}))
		_, err := f.GetCollaboratorPermission(context.Background(), repo, "alice")
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("want ErrRateLimited, got %v", err)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.RetryAfter != 30*time.Second {
			t.Fatalf("expected RetryAfter=30s in APIError, got %+v", apiErr)
		}
	})

	t.Run("403_rate_limit", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "1700000000")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "API rate limit exceeded"})
		}))
		_, err := f.GetPullRequest(context.Background(), repo, PRRef{Number: 1})
		if !errors.Is(err, ErrRateLimited) {
			t.Fatalf("want ErrRateLimited on 403 rate limit, got %v", err)
		}
	})

	t.Run("5xx_server_error", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("bad gateway"))
		}))
		_, err := f.GetCollaboratorPermission(context.Background(), repo, "alice")
		if !errors.Is(err, ErrServerError) {
			t.Fatalf("want ErrServerError, got %v", err)
		}
	})

	t.Run("malformed_json", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"not": valid`))
		}))
		_, err := f.GetReviews(context.Background(), repo, PRRef{Number: 1})
		if !errors.Is(err, ErrInvalidPayload) {
			t.Fatalf("want ErrInvalidPayload on malformed JSON, got %v", err)
		}
	})

	t.Run("context_cancellation", func(t *testing.T) {
		started := make(chan struct{})
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-r.Context().Done()
		}))
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			_, err := f.GetPullRequest(ctx, repo, PRRef{Number: 1})
			errCh <- err
		}()
		select {
		case <-started:
			cancel()
			err := <-errCh
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("want context.Canceled, got %v", err)
			}
		case err := <-errCh:
			cancel()
			t.Fatalf("request returned before reaching handler: %v", err)
		}
	})

	t.Run("reject_cross_host_pagination_link", func(t *testing.T) {
		f := newTestGitHubForge(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Link", `<https://evil.example.com/steal-token>; rel="next"`)
			_ = json.NewEncoder(w).Encode([]any{})
		}))
		_, err := f.GetReviews(context.Background(), repo, PRRef{Number: 1})
		if !errors.Is(err, ErrInvalidPayload) {
			t.Fatalf("cross-host pagination Link must fail closed, got %v", err)
		}
	})

	t.Run("token_provider_error_fails_closed", func(t *testing.T) {
		f, err := NewGitHubForge(GitHubConfig{
			BaseURL: testBaseURL,
			HTTPClient: &http.Client{Transport: handlerRoundTripper{handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Fatal("must not call HTTP server when token provider fails")
			})}},
			TokenProvider: func(context.Context) (string, error) {
				return "", errors.New("keychain locked")
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.GetPullRequest(context.Background(), repo, PRRef{Number: 1})
		if !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("want ErrUnauthorized when token provider fails, got %v", err)
		}
	})
}
