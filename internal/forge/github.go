package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultGitHubBaseURL 是預設的 GitHub REST API base URL。
	DefaultGitHubBaseURL = "https://api.github.com"

	defaultHTTPTimeout = 30 * time.Second
	defaultUserAgent   = "sdlc-workbench-forge/1"
	githubAPIVersion   = "2022-11-28"
	maxResponseBytes   = 16 << 20 // 16 MiB
	maxPaginationPages = 1000
	taskRunMarkerPref  = "taskrun:"
)

var (
	// ErrUnauthorized 表示認證失敗（HTTP 401 或 token provider 失敗）。
	ErrUnauthorized = errors.New("forge/github: unauthorized")
	// ErrForbidden 表示授權不足（HTTP 403，非 rate limit）。
	ErrForbidden = errors.New("forge/github: forbidden")
	// ErrRateLimited 表示觸及 GitHub rate limit（HTTP 429 或 403 rate-limit）。
	ErrRateLimited = errors.New("forge/github: rate limited")
	// ErrNotFound 表示目標資源不存在（HTTP 404）。
	ErrNotFound = errors.New("forge/github: not found")
	// ErrServerError 表示 GitHub 伺服器錯誤（HTTP 5xx）。
	ErrServerError = errors.New("forge/github: server error")
	// ErrInvalidPayload 表示回應 JSON 格式錯誤或缺乏必要欄位。
	ErrInvalidPayload = errors.New("forge/github: invalid response payload")
)

var (
	reULID             = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
	reTaskRunMarkerAny = regexp.MustCompile(`taskrun:([A-Za-z0-9_-]+)`)
)

// APIError 封裝 GitHub REST API 的非 2xx 回應細節。
type APIError struct {
	StatusCode int
	Method     string
	URL        string
	Message    string
	RetryAfter time.Duration
	ResetAt    time.Time
	Err        error
}

func (e *APIError) Error() string {
	var parts []string
	parts = append(parts, fmt.Sprintf("%s %s -> HTTP %d", e.Method, e.URL, e.StatusCode))
	if e.Message != "" {
		parts = append(parts, e.Message)
	}
	if e.RetryAfter > 0 {
		parts = append(parts, fmt.Sprintf("retry_after=%s", e.RetryAfter))
	}
	if !e.ResetAt.IsZero() {
		parts = append(parts, fmt.Sprintf("reset_at=%s", e.ResetAt.UTC().Format(time.RFC3339)))
	}
	if e.Err != nil {
		return fmt.Sprintf("%s: %s", e.Err.Error(), strings.Join(parts, "; "))
	}
	return strings.Join(parts, "; ")
}

func (e *APIError) Unwrap() error { return e.Err }

// TokenProvider 回傳用於 Authorization: Bearer 的 token。
type TokenProvider func(ctx context.Context) (string, error)

// GitHubConfig 設定 GitHubForge adapter。
type GitHubConfig struct {
	BaseURL       string
	HTTPClient    *http.Client
	TokenProvider TokenProvider
	UserAgent     string
}

// GitHubForge 是滿足 forge.Forge 的 GitHub REST API adapter（B5 spec §6）。
// 本型別僅提供唯讀查詢與冪等 EnsurePullRequest，明確不含 Merge 方法。
type GitHubForge struct {
	baseURL       *url.URL
	httpClient    *http.Client
	tokenProvider TokenProvider
	userAgent     string
}

var _ Forge = (*GitHubForge)(nil)

// NewGitHubForge 建立 GitHubForge adapter。
func NewGitHubForge(cfg GitHubConfig) (*GitHubForge, error) {
	rawBase := strings.TrimSpace(cfg.BaseURL)
	if rawBase == "" {
		rawBase = DefaultGitHubBaseURL
	}
	parsed, err := url.Parse(rawBase)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("forge/github: invalid BaseURL %q", cfg.BaseURL)
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawQuery = ""
	parsed.Fragment = ""

	if cfg.TokenProvider == nil {
		return nil, errors.New("forge/github: TokenProvider is required")
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultHTTPTimeout}
	}

	ua := strings.TrimSpace(cfg.UserAgent)
	if ua == "" {
		ua = defaultUserAgent
	}

	return &GitHubForge{
		baseURL:       parsed,
		httpClient:    client,
		tokenProvider: cfg.TokenProvider,
		userAgent:     ua,
	}, nil
}

// EnsurePullRequest 以 (repo, headRef, baseRef, taskrun:<ULID>) 確定性收斂：
//   - 0 open PRs -> 建立 PR 並於 body 寫入 taskrun:<ULID> marker
//   - 1 open PR 且 marker 相符 -> 冪等回傳之
//   - 1 open PR 且 marker 缺失或不符，或 >1 open PRs -> fail loud
func (g *GitHubForge) EnsurePullRequest(
	ctx context.Context,
	repo RepoID,
	headRef, baseRef BranchRef,
	taskRunID string,
	meta PRMeta,
) (PRRef, error) {
	if err := validateRepo(repo); err != nil {
		return PRRef{}, err
	}
	headBranch, err := stripBranchRef(headRef)
	if err != nil {
		return PRRef{}, fmt.Errorf("forge/github: invalid headRef: %w", err)
	}
	baseBranch, err := stripBranchRef(baseRef)
	if err != nil {
		return PRRef{}, fmt.Errorf("forge/github: invalid baseRef: %w", err)
	}
	if !reULID.MatchString(taskRunID) {
		return PRRef{}, fmt.Errorf("forge/github: invalid taskRunID %q (want 26-char Crockford ULID)", taskRunID)
	}

	expectedMarker := taskRunMarkerPref + taskRunID
	bodyWithMarker, err := injectTaskRunMarker(meta.Body, expectedMarker)
	if err != nil {
		return PRRef{}, err
	}

	matches, err := g.listOpenMatchingPRs(ctx, repo, headBranch, baseBranch)
	if err != nil {
		return PRRef{}, err
	}
	if len(matches) > 0 {
		return convergeExistingPRs(matches, headRef, baseRef, expectedMarker)
	}

	createReq := struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Head  string `json:"head"`
		Base  string `json:"base"`
	}{
		Title: meta.Title,
		Body:  bodyWithMarker,
		Head:  headBranch,
		Base:  baseBranch,
	}
	var created ghPullRequest
	createPath := fmt.Sprintf("/repos/%s/%s/pulls", url.PathEscape(repo.Owner), url.PathEscape(repo.Repo))
	if err := g.doJSON(ctx, http.MethodPost, createPath, createReq, &created); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnprocessableEntity {
			// 併發建立競態時再查一次：若已存在相符的 open PR 則收斂，否則保留原 422 錯誤。
			recheck, rerr := g.listOpenMatchingPRs(ctx, repo, headBranch, baseBranch)
			if rerr == nil && len(recheck) > 0 {
				return convergeExistingPRs(recheck, headRef, baseRef, expectedMarker)
			}
		}
		return PRRef{}, err
	}
	if created.Number <= 0 {
		return PRRef{}, fmt.Errorf("%w: created pull request missing positive number", ErrInvalidPayload)
	}
	return PRRef{Number: created.Number}, nil
}

// GetPullRequest 讀取 PR 的 HeadOID、BaseOID 與 State（"open"／"closed"／"merged"）。
func (g *GitHubForge) GetPullRequest(ctx context.Context, repo RepoID, pr PRRef) (PRState, error) {
	if err := validateRepo(repo); err != nil {
		return PRState{}, err
	}
	if pr.Number <= 0 {
		return PRState{}, fmt.Errorf("forge/github: invalid PR number %d", pr.Number)
	}
	raw, err := g.fetchPullRequest(ctx, repo, pr.Number)
	if err != nil {
		return PRState{}, err
	}
	if strings.TrimSpace(raw.Head.SHA) == "" || strings.TrimSpace(raw.Base.SHA) == "" {
		return PRState{}, fmt.Errorf("%w: pull request #%d missing head/base SHA", ErrInvalidPayload, pr.Number)
	}
	state, err := normalizePRState(raw)
	if err != nil {
		return PRState{}, err
	}
	return PRState{
		HeadOID: OID(raw.Head.SHA),
		BaseOID: OID(raw.Base.SHA),
		State:   state,
	}, nil
}

// GetRequiredChecks 讀取 PR base branch 的 required checks（rulesets 與/或
// classic branch protection）以及 head commit 的 check runs 與 commit statuses。
func (g *GitHubForge) GetRequiredChecks(ctx context.Context, repo RepoID, pr PRRef, head OID) (RequiredChecks, error) {
	if err := validateRepo(repo); err != nil {
		return RequiredChecks{}, err
	}
	if pr.Number <= 0 {
		return RequiredChecks{}, fmt.Errorf("forge/github: invalid PR number %d", pr.Number)
	}
	if err := validatePathToken(string(head), "head OID"); err != nil {
		return RequiredChecks{}, err
	}

	prResp, err := g.fetchPullRequest(ctx, repo, pr.Number)
	if err != nil {
		return RequiredChecks{}, err
	}
	if strings.TrimSpace(prResp.Base.Ref) == "" {
		return RequiredChecks{}, fmt.Errorf("%w: pull request #%d missing base ref", ErrInvalidPayload, pr.Number)
	}

	required, err := g.fetchRequiredCheckRefs(ctx, repo, prResp.Base.Ref)
	if err != nil {
		return RequiredChecks{}, err
	}

	runs, usedRunIDs, err := g.fetchCheckRuns(ctx, repo, head)
	if err != nil {
		return RequiredChecks{}, err
	}

	statusRuns, err := g.fetchCommitStatuses(ctx, repo, head, usedRunIDs)
	if err != nil {
		return RequiredChecks{}, err
	}
	runs = append(runs, statusRuns...)

	return RequiredChecks{
		Required: required,
		Runs:     runs,
	}, nil
}

// GetReviews 讀取 PR 的完整分頁 review 列表（不過濾 CHANGES_REQUESTED），
// 並將 SubmittedAt 正規化為 UTC RFC3339Nano。
func (g *GitHubForge) GetReviews(ctx context.Context, repo RepoID, pr PRRef) ([]Review, error) {
	if err := validateRepo(repo); err != nil {
		return nil, err
	}
	if pr.Number <= 0 {
		return nil, fmt.Errorf("forge/github: invalid PR number %d", pr.Number)
	}

	nextPath := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews?per_page=100",
		url.PathEscape(repo.Owner), url.PathEscape(repo.Repo), pr.Number)

	var out []Review
	err := g.paginate(ctx, nextPath, func(body []byte) error {
		var page []ghReview
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("%w: decode reviews: %v", ErrInvalidPayload, err)
		}
		for _, rv := range page {
			if rv.ID <= 0 {
				return fmt.Errorf("%w: review missing positive id", ErrInvalidPayload)
			}
			if rv.User == nil || strings.TrimSpace(rv.User.Login) == "" {
				return fmt.Errorf("%w: review %d missing reviewer login", ErrInvalidPayload, rv.ID)
			}
			if strings.TrimSpace(rv.State) == "" {
				return fmt.Errorf("%w: review %d missing state", ErrInvalidPayload, rv.ID)
			}
			submittedAt := ""
			if rv.SubmittedAt != nil && strings.TrimSpace(*rv.SubmittedAt) != "" {
				ts, err := time.Parse(time.RFC3339Nano, *rv.SubmittedAt)
				if err != nil {
					return fmt.Errorf("%w: review %d invalid submitted_at %q: %v", ErrInvalidPayload, rv.ID, *rv.SubmittedAt, err)
				}
				submittedAt = ts.UTC().Format(time.RFC3339Nano)
			} else if rv.State != "PENDING" {
				return fmt.Errorf("%w: review %d (state=%s) missing submitted_at", ErrInvalidPayload, rv.ID, rv.State)
			}
			out = append(out, Review{
				ReviewID:        rv.ID,
				ReviewerLogin:   rv.User.Login,
				State:           rv.State,
				ReviewedHeadOID: OID(rv.CommitID),
				SubmittedAt:     submittedAt,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// GetCollaboratorPermission 查詢使用者對 repo 的 collaborator permission。
// 查無使用者（404）、未知 permission 或任何 HTTP／網路錯誤一律 fail closed。
func (g *GitHubForge) GetCollaboratorPermission(ctx context.Context, repo RepoID, login string) (Permission, error) {
	if err := validateRepo(repo); err != nil {
		return PermissionNone, err
	}
	if err := validatePathToken(login, "collaborator login"); err != nil {
		return PermissionNone, err
	}

	path := fmt.Sprintf("/repos/%s/%s/collaborators/%s/permission",
		url.PathEscape(repo.Owner), url.PathEscape(repo.Repo), url.PathEscape(login))

	var resp struct {
		Permission string `json:"permission"`
		User       *struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	if err := g.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return PermissionNone, err
	}
	if resp.User != nil && resp.User.Login != "" && !strings.EqualFold(resp.User.Login, login) {
		return PermissionNone, fmt.Errorf("%w: collaborator permission response user %q != requested %q",
			ErrInvalidPayload, resp.User.Login, login)
	}

	p := Permission(resp.Permission)
	switch p {
	case PermissionAdmin, PermissionMaintain, PermissionWrite, PermissionRead, PermissionNone:
		return p, nil
	default:
		return PermissionNone, fmt.Errorf("%w: unknown collaborator permission %q for %s",
			ErrInvalidPayload, resp.Permission, login)
	}
}

// --- 內部 DTO 與輔助函式 ---

type ghUser struct {
	Login string `json:"login"`
}

type ghPRRef struct {
	Ref   string  `json:"ref"`
	SHA   string  `json:"sha"`
	Label string  `json:"label"`
	User  *ghUser `json:"user"`
	Repo  *struct {
		Owner *ghUser `json:"owner"`
	} `json:"repo"`
}

type ghLabel struct {
	Name string `json:"name"`
}

type ghPullRequest struct {
	Number   int       `json:"number"`
	State    string    `json:"state"`
	Merged   bool      `json:"merged"`
	MergedAt *string   `json:"merged_at"`
	Body     string    `json:"body"`
	Labels   []ghLabel `json:"labels"`
	Head     ghPRRef   `json:"head"`
	Base     ghPRRef   `json:"base"`
}

type ghReview struct {
	ID          int64   `json:"id"`
	User        *ghUser `json:"user"`
	State       string  `json:"state"`
	CommitID    string  `json:"commit_id"`
	SubmittedAt *string `json:"submitted_at"`
}

func (g *GitHubForge) fetchPullRequest(ctx context.Context, repo RepoID, number int) (ghPullRequest, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d",
		url.PathEscape(repo.Owner), url.PathEscape(repo.Repo), number)
	var pr ghPullRequest
	if err := g.doJSON(ctx, http.MethodGet, path, nil, &pr); err != nil {
		return ghPullRequest{}, err
	}
	return pr, nil
}

func normalizePRState(pr ghPullRequest) (string, error) {
	if pr.Merged || (pr.MergedAt != nil && strings.TrimSpace(*pr.MergedAt) != "") {
		return "merged", nil
	}
	switch pr.State {
	case "open", "closed", "merged":
		return pr.State, nil
	default:
		return "", fmt.Errorf("%w: unknown PR state %q", ErrInvalidPayload, pr.State)
	}
}

func (g *GitHubForge) listOpenMatchingPRs(ctx context.Context, repo RepoID, headBranch, baseBranch string) ([]ghPullRequest, error) {
	q := url.Values{}
	q.Set("state", "open")
	q.Set("head", repo.Owner+":"+headBranch)
	q.Set("base", baseBranch)
	q.Set("per_page", "100")

	path := fmt.Sprintf("/repos/%s/%s/pulls?%s",
		url.PathEscape(repo.Owner), url.PathEscape(repo.Repo), q.Encode())

	var matches []ghPullRequest
	err := g.paginate(ctx, path, func(body []byte) error {
		var page []ghPullRequest
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("%w: decode pulls: %v", ErrInvalidPayload, err)
		}
		for _, item := range page {
			if item.State != "" && item.State != "open" {
				continue
			}
			if item.Base.Ref != baseBranch || item.Head.Ref != headBranch {
				continue
			}
			if !matchesHeadOwner(item.Head, repo.Owner) {
				continue
			}
			matches = append(matches, item)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return matches, nil
}

func matchesHeadOwner(head ghPRRef, owner string) bool {
	if head.Repo != nil && head.Repo.Owner != nil && head.Repo.Owner.Login != "" {
		return strings.EqualFold(head.Repo.Owner.Login, owner)
	}
	if head.User != nil && head.User.Login != "" {
		return strings.EqualFold(head.User.Login, owner)
	}
	if idx := strings.IndexByte(head.Label, ':'); idx > 0 {
		return strings.EqualFold(head.Label[:idx], owner)
	}
	return true
}

func convergeExistingPRs(matches []ghPullRequest, headRef, baseRef BranchRef, expectedMarker string) (PRRef, error) {
	if len(matches) > 1 {
		nums := make([]string, len(matches))
		for i, m := range matches {
			nums[i] = fmt.Sprintf("#%d", m.Number)
		}
		return PRRef{}, fmt.Errorf("forge/github: multiple (%d) open pull requests for %s -> %s: %s",
			len(matches), headRef, baseRef, strings.Join(nums, ", "))
	}
	pr := matches[0]
	if pr.Number <= 0 {
		return PRRef{}, fmt.Errorf("%w: existing pull request missing positive number", ErrInvalidPayload)
	}
	markers := extractTaskRunMarkers(pr)
	if len(markers) == 0 {
		return PRRef{}, fmt.Errorf("forge/github: open PR #%d for %s -> %s missing %s marker",
			pr.Number, headRef, baseRef, expectedMarker)
	}
	if len(markers) > 1 || !markers[expectedMarker] {
		found := make([]string, 0, len(markers))
		for m := range markers {
			found = append(found, m)
		}
		return PRRef{}, fmt.Errorf("forge/github: open PR #%d for %s -> %s has mismatched taskrun marker(s) %v (want %s)",
			pr.Number, headRef, baseRef, found, expectedMarker)
	}
	return PRRef{Number: pr.Number}, nil
}

func extractTaskRunMarkers(pr ghPullRequest) map[string]bool {
	found := map[string]bool{}
	for _, m := range reTaskRunMarkerAny.FindAllString(pr.Body, -1) {
		found[m] = true
	}
	for _, lbl := range pr.Labels {
		for _, m := range reTaskRunMarkerAny.FindAllString(lbl.Name, -1) {
			found[m] = true
		}
	}
	return found
}

func injectTaskRunMarker(body, expectedMarker string) (string, error) {
	existing := reTaskRunMarkerAny.FindAllString(body, -1)
	hasExpected := false
	for _, m := range existing {
		if m != expectedMarker {
			return "", fmt.Errorf("forge/github: PRMeta.Body contains conflicting marker %q (want %q)", m, expectedMarker)
		}
		hasExpected = true
	}
	if hasExpected {
		return body, nil
	}
	markerLine := fmt.Sprintf("<!-- %s -->", expectedMarker)
	trimmed := strings.TrimRight(body, "\r\n")
	if trimmed == "" {
		return markerLine, nil
	}
	return trimmed + "\n\n" + markerLine, nil
}

func (g *GitHubForge) fetchRequiredCheckRefs(ctx context.Context, repo RepoID, baseBranch string) ([]RequiredCheckRef, error) {
	var required []RequiredCheckRef

	rulesPath := fmt.Sprintf("/repos/%s/%s/rules/branches/%s?per_page=100",
		url.PathEscape(repo.Owner), url.PathEscape(repo.Repo), url.PathEscape(baseBranch))
	rulesNotFound := false
	err := g.paginate(ctx, rulesPath, func(body []byte) error {
		var rules []struct {
			Type       string `json:"type"`
			Parameters *struct {
				RequiredStatusChecks []struct {
					Context       string `json:"context"`
					IntegrationID *int64 `json:"integration_id"`
				} `json:"required_status_checks"`
			} `json:"parameters"`
		}
		if err := json.Unmarshal(body, &rules); err != nil {
			return fmt.Errorf("%w: decode branch rules: %v", ErrInvalidPayload, err)
		}
		for _, r := range rules {
			if r.Type != "required_status_checks" || r.Parameters == nil {
				continue
			}
			for _, chk := range r.Parameters.RequiredStatusChecks {
				if strings.TrimSpace(chk.Context) == "" {
					return fmt.Errorf("%w: rule required_status_checks entry missing context", ErrInvalidPayload)
				}
				required = append(required, RequiredCheckRef{
					Context: chk.Context,
					AppID:   chk.IntegrationID,
				})
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			rulesNotFound = true
		} else {
			return nil, err
		}
	}

	protectionPath := fmt.Sprintf("/repos/%s/%s/branches/%s/protection/required_status_checks",
		url.PathEscape(repo.Owner), url.PathEscape(repo.Repo), url.PathEscape(baseBranch))
	protectionNotFound := false
	var bp struct {
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string `json:"context"`
			AppID   *int64 `json:"app_id"`
		} `json:"checks"`
	}
	err = g.doJSON(ctx, http.MethodGet, protectionPath, nil, &bp)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			protectionNotFound = true
		} else {
			return nil, err
		}
	} else {
		if bp.Checks != nil {
			for _, chk := range bp.Checks {
				if strings.TrimSpace(chk.Context) == "" {
					return nil, fmt.Errorf("%w: branch protection check missing context", ErrInvalidPayload)
				}
				required = append(required, RequiredCheckRef{
					Context: chk.Context,
					AppID:   chk.AppID,
				})
			}
		} else {
			for _, c := range bp.Contexts {
				if strings.TrimSpace(c) == "" {
					return nil, fmt.Errorf("%w: branch protection context empty", ErrInvalidPayload)
				}
				required = append(required, RequiredCheckRef{
					Context: c,
					AppID:   nil,
				})
			}
		}
	}

	if rulesNotFound && protectionNotFound {
		return nil, fmt.Errorf("%w: neither branch rules nor branch protection found for %s", ErrNotFound, baseBranch)
	}
	return required, nil
}

func (g *GitHubForge) fetchCheckRuns(ctx context.Context, repo RepoID, head OID) ([]CheckRun, map[int64]bool, error) {
	path := fmt.Sprintf("/repos/%s/%s/commits/%s/check-runs?per_page=100",
		url.PathEscape(repo.Owner), url.PathEscape(repo.Repo), url.PathEscape(string(head)))

	var runs []CheckRun
	usedIDs := map[int64]bool{}
	err := g.paginate(ctx, path, func(body []byte) error {
		var page struct {
			CheckRuns []struct {
				ID         int64   `json:"id"`
				Name       string  `json:"name"`
				HeadSHA    string  `json:"head_sha"`
				Status     string  `json:"status"`
				Conclusion *string `json:"conclusion"`
				StartedAt  *string `json:"started_at"`
				App        *struct {
					ID int64 `json:"id"`
				} `json:"app"`
			} `json:"check_runs"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("%w: decode check-runs: %v", ErrInvalidPayload, err)
		}
		for _, cr := range page.CheckRuns {
			if cr.ID <= 0 {
				return fmt.Errorf("%w: check run missing positive id", ErrInvalidPayload)
			}
			if usedIDs[cr.ID] {
				return fmt.Errorf("%w: duplicate check run id %d", ErrInvalidPayload, cr.ID)
			}
			if strings.TrimSpace(cr.Name) == "" {
				return fmt.Errorf("%w: check run %d missing name", ErrInvalidPayload, cr.ID)
			}
			if strings.TrimSpace(cr.Status) == "" {
				return fmt.Errorf("%w: check run %d missing status", ErrInvalidPayload, cr.ID)
			}
			usedIDs[cr.ID] = true

			var appID int64
			if cr.App != nil {
				appID = cr.App.ID
			}
			var conclusion string
			if cr.Conclusion != nil {
				conclusion = *cr.Conclusion
			}
			var startedAt string
			if cr.StartedAt != nil {
				startedAt = *cr.StartedAt
			}
			runs = append(runs, CheckRun{
				Name:       cr.Name,
				AppID:      appID,
				RunID:      cr.ID,
				HeadOID:    OID(cr.HeadSHA),
				Status:     cr.Status,
				Conclusion: conclusion,
				StartedAt:  startedAt,
			})
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return runs, usedIDs, nil
}

func (g *GitHubForge) fetchCommitStatuses(ctx context.Context, repo RepoID, head OID, usedIDs map[int64]bool) ([]CheckRun, error) {
	path := fmt.Sprintf("/repos/%s/%s/commits/%s/status?per_page=100",
		url.PathEscape(repo.Owner), url.PathEscape(repo.Repo), url.PathEscape(string(head)))

	var runs []CheckRun
	var nextSynthID int64 = -1
	err := g.paginate(ctx, path, func(body []byte) error {
		var page struct {
			SHA      string `json:"sha"`
			Statuses []struct {
				ID        int64  `json:"id"`
				State     string `json:"state"`
				Context   string `json:"context"`
				CreatedAt string `json:"created_at"`
				UpdatedAt string `json:"updated_at"`
				AppID     *int64 `json:"app_id"`
				App       *struct {
					ID int64 `json:"id"`
				} `json:"app"`
			} `json:"statuses"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("%w: decode commit statuses: %v", ErrInvalidPayload, err)
		}
		headOID := head
		if strings.TrimSpace(page.SHA) != "" {
			headOID = OID(page.SHA)
		}
		for _, st := range page.Statuses {
			if strings.TrimSpace(st.Context) == "" {
				return fmt.Errorf("%w: commit status missing context", ErrInvalidPayload)
			}
			status, conclusion, err := mapCommitStatusState(st.State)
			if err != nil {
				return err
			}
			var appID int64
			if st.App != nil {
				appID = st.App.ID
			} else if st.AppID != nil {
				appID = *st.AppID
			}
			runID := st.ID
			if runID <= 0 || usedIDs[runID] {
				for usedIDs[nextSynthID] {
					nextSynthID--
				}
				runID = nextSynthID
				nextSynthID--
			}
			usedIDs[runID] = true

			startedAt := st.UpdatedAt
			if strings.TrimSpace(startedAt) == "" {
				startedAt = st.CreatedAt
			}
			runs = append(runs, CheckRun{
				Name:       st.Context,
				AppID:      appID,
				RunID:      runID,
				HeadOID:    headOID,
				Status:     status,
				Conclusion: conclusion,
				StartedAt:  startedAt,
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return runs, nil
}

func mapCommitStatusState(state string) (status, conclusion string, err error) {
	switch state {
	case "pending":
		return "in_progress", "", nil
	case "success":
		return "completed", "success", nil
	case "failure":
		return "completed", "failure", nil
	case "error":
		return "completed", "error", nil
	default:
		return "", "", fmt.Errorf("%w: unknown commit status state %q", ErrInvalidPayload, state)
	}
}

func (g *GitHubForge) doJSON(ctx context.Context, method, pathOrURL string, reqBody any, dst any) error {
	body, _, err := g.doRequest(ctx, method, pathOrURL, reqBody)
	if err != nil {
		return err
	}
	if dst == nil {
		return nil
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPayload, err)
	}
	return nil
}

func (g *GitHubForge) paginate(ctx context.Context, initialPath string, handlePage func([]byte) error) error {
	nextTarget := initialPath
	seen := map[string]bool{}
	for page := 0; page < maxPaginationPages && nextTarget != ""; page++ {
		if seen[nextTarget] {
			return fmt.Errorf("%w: pagination loop detected at %s", ErrInvalidPayload, nextTarget)
		}
		seen[nextTarget] = true

		body, linkHdr, err := g.doRequest(ctx, http.MethodGet, nextTarget, nil)
		if err != nil {
			return err
		}
		if err := handlePage(body); err != nil {
			return err
		}
		nextTarget, err = g.nextLinkURL(linkHdr)
		if err != nil {
			return err
		}
	}
	if nextTarget != "" {
		return fmt.Errorf("%w: pagination exceeded max pages (%d)", ErrInvalidPayload, maxPaginationPages)
	}
	return nil
}

func (g *GitHubForge) doRequest(ctx context.Context, method, pathOrURL string, reqBody any) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	targetURL, err := g.resolveURL(pathOrURL)
	if err != nil {
		return nil, "", err
	}

	token, err := g.tokenProvider(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("%w: token provider: %v", ErrUnauthorized, err)
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, "", fmt.Errorf("%w: empty token", ErrUnauthorized)
	}

	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return nil, "", fmt.Errorf("forge/github: marshal request: %w", err)
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return nil, "", fmt.Errorf("forge/github: build request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", g.userAgent)
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := g.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	limited := io.LimitReader(resp.Body, maxResponseBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxResponseBytes {
		return nil, "", fmt.Errorf("%w: response body exceeded %d bytes", ErrInvalidPayload, maxResponseBytes)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", classifyHTTPError(method, targetURL, resp.StatusCode, resp.Header, data)
	}
	return data, resp.Header.Get("Link"), nil
}

func (g *GitHubForge) resolveURL(pathOrURL string) (string, error) {
	ref, err := url.Parse(pathOrURL)
	if err != nil {
		return "", fmt.Errorf("%w: invalid URL %q: %v", ErrInvalidPayload, pathOrURL, err)
	}
	if ref.IsAbs() {
		if ref.Scheme != g.baseURL.Scheme || ref.Host != g.baseURL.Host {
			return "", fmt.Errorf("%w: URL %q escapes configured base host %q", ErrInvalidPayload, pathOrURL, g.baseURL.Host)
		}
		return ref.String(), nil
	}
	resolved := *g.baseURL
	relPath := ref.Path
	if !strings.HasPrefix(relPath, "/") {
		relPath = "/" + relPath
	}
	if g.baseURL.Path != "" {
		resolved.Path = g.baseURL.Path + relPath
	} else {
		resolved.Path = relPath
	}
	if ref.RawPath != "" {
		rawRel := ref.RawPath
		if !strings.HasPrefix(rawRel, "/") {
			rawRel = "/" + rawRel
		}
		if g.baseURL.Path != "" {
			resolved.RawPath = strings.TrimRight(g.baseURL.EscapedPath(), "/") + rawRel
		} else {
			resolved.RawPath = rawRel
		}
	}
	resolved.RawQuery = ref.RawQuery
	return resolved.String(), nil
}

func (g *GitHubForge) nextLinkURL(linkHeader string) (string, error) {
	if strings.TrimSpace(linkHeader) == "" {
		return "", nil
	}
	for _, part := range splitLinkHeader(linkHeader) {
		part = strings.TrimSpace(part)
		if !strings.HasPrefix(part, "<") {
			continue
		}
		end := strings.IndexByte(part, '>')
		if end <= 1 {
			continue
		}
		rawURL := part[1:end]
		params := part[end+1:]
		if hasRelNext(params) {
			resolved, err := g.resolveURL(rawURL)
			if err != nil {
				return "", err
			}
			return resolved, nil
		}
	}
	return "", nil
}

func splitLinkHeader(h string) []string {
	var parts []string
	inAngles := false
	inQuotes := false
	start := 0
	for i := 0; i < len(h); i++ {
		switch h[i] {
		case '<':
			if !inQuotes {
				inAngles = true
			}
		case '>':
			if !inQuotes {
				inAngles = false
			}
		case '"':
			inQuotes = !inQuotes
		case ',':
			if !inAngles && !inQuotes {
				parts = append(parts, h[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, h[start:])
	return parts
}

func hasRelNext(params string) bool {
	for _, seg := range strings.Split(params, ";") {
		seg = strings.TrimSpace(seg)
		if !strings.HasPrefix(strings.ToLower(seg), "rel=") {
			continue
		}
		val := strings.TrimSpace(seg[4:])
		val = strings.Trim(val, `"'`)
		for _, tok := range strings.Fields(val) {
			if tok == "next" {
				return true
			}
		}
	}
	return false
}

func classifyHTTPError(method, targetURL string, status int, hdr http.Header, body []byte) error {
	var ghErr struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &ghErr)
	msg := strings.TrimSpace(ghErr.Message)

	apiErr := &APIError{
		StatusCode: status,
		Method:     method,
		URL:        targetURL,
		Message:    msg,
		RetryAfter: parseRetryAfter(hdr.Get("Retry-After")),
		ResetAt:    parseRateLimitReset(hdr.Get("X-RateLimit-Reset")),
	}

	switch {
	case status == http.StatusUnauthorized:
		apiErr.Err = ErrUnauthorized
	case status == http.StatusTooManyRequests:
		apiErr.Err = ErrRateLimited
	case status == http.StatusForbidden:
		if isRateLimit403(hdr, msg) {
			apiErr.Err = ErrRateLimited
		} else {
			apiErr.Err = ErrForbidden
		}
	case status == http.StatusNotFound:
		apiErr.Err = ErrNotFound
	case status >= 500 && status <= 599:
		apiErr.Err = ErrServerError
	}
	return apiErr
}

func isRateLimit403(hdr http.Header, msg string) bool {
	if strings.TrimSpace(hdr.Get("X-RateLimit-Remaining")) == "0" {
		return true
	}
	if strings.TrimSpace(hdr.Get("Retry-After")) != "" {
		return true
	}
	return strings.Contains(strings.ToLower(msg), "rate limit")
}

func parseRetryAfter(val string) time.Duration {
	val = strings.TrimSpace(val)
	if val == "" {
		return 0
	}
	if secs, err := strconv.Atoi(val); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if ts, err := http.ParseTime(val); err == nil {
		if d := time.Until(ts); d > 0 {
			return d
		}
	}
	return 0
}

func parseRateLimitReset(val string) time.Time {
	val = strings.TrimSpace(val)
	if val == "" {
		return time.Time{}
	}
	unixSecs, err := strconv.ParseInt(val, 10, 64)
	if err != nil || unixSecs <= 0 {
		return time.Time{}
	}
	return time.Unix(unixSecs, 0).UTC()
}

func validateRepo(repo RepoID) error {
	if err := validatePathToken(repo.Owner, "repo.Owner"); err != nil {
		return err
	}
	if err := validatePathToken(repo.Repo, "repo.Repo"); err != nil {
		return err
	}
	return nil
}

func validatePathToken(val, field string) error {
	if val == "" || val == "." || val == ".." {
		return fmt.Errorf("forge/github: invalid %s %q", field, val)
	}
	if strings.ContainsAny(val, "/\\?# \t\r\n") {
		return fmt.Errorf("forge/github: invalid %s %q", field, val)
	}
	return nil
}

func stripBranchRef(ref BranchRef) (string, error) {
	s := string(ref)
	if !strings.HasPrefix(s, "refs/heads/") {
		return "", fmt.Errorf("branch ref %q must have refs/heads/ prefix", s)
	}
	branch := strings.TrimPrefix(s, "refs/heads/")
	if branch == "" || strings.ContainsAny(branch, "\\?# \t\r\n") {
		return "", fmt.Errorf("invalid branch name in %q", s)
	}
	return branch, nil
}
