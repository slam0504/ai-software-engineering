# 交接紀錄：wave1-track-d-p2-d5-bddtrace

- **目前狀態**：待審查 r2（分支：`feat/wave1-track-d-p2-d5-bddtrace`，最新 SHA：`91efa058177e4d9ccadb76be0baa3d9a3a256704`；前版 `50fe69421902d2e2d2071c9cfe34e92907e102bc` 經 `review-p2-r1.md` 指出兩項 P2 問題，已於本 SHA 修正）
- **基準起點**：`wave1-track-d-base-v1`（`3326bba794a0617020000e954413ba6bb49beb7f`）
- **相關連結**：規劃書 `wave1-track-d-plan-v1`（`docs/superpowers/plans/2026-12-05-wave1-track-d.md`） ｜ 票單 `wave1-track-d-plan-v1` ｜ 審查紀錄 `wave1-track-d/review-p2-r1.md`

## 1. 已做的決定
- **嚴格範圍隔離（僅萃取 D5，共 48 檔）**：
  - `internal/bddtrace/`（5 檔：`feature.go`、`scanner.go`、`verify.go`、`report.go`、`bddtrace_test.go`），並將 `feature.go` 註解中的 `app.go:parseScenarioTags` 更新為 PR #49 拆分後的位置 `app_plan.go:parseScenarioTags`。
  - `.github/scripts/check-bdd-trace.mjs` 與 `.github/scripts/check-bdd-trace.selftest.mjs`（2 檔），與 Go 套件維持相同解析、驗證與報告輸出語意（0 新增外部相依）。
  - `docs/architecture/features/bdd-bindings.json`（19 筆 verified bindings，涵蓋 `frontend/src/App.test.ts` 的 `SPE-15`/`SPE-16`、`internal/evidence/runner_test.go` 的 `TCA-01`、`internal/gatepolicy/tca_test.go` 的 `TCA-02`..`TCA-06`）。
  - `docs/architecture/features/*.feature`（8 檔，僅在 active scenario 上方補上 71 個 `@ID` tag，無其他文字修改）。
  - 32 檔既有測試（Go root 16 檔、Go internal 2 檔、Frontend unit 9 檔、Frontend E2E 5 檔）僅加入 `// @bdd-scenario: <ID>` 註解（含 `app_per_wsid_writer_test.go` 註解前空註解行 `//`）。
- **r1 審查修正（SHA `91efa058177e4d9ccadb76be0baa3d9a3a256704`）**：
  - **[P2-1] TS/JS 測試名稱引號比對與跳脫修正**：在 `.github/scripts/check-bdd-trace.mjs`（`TS_TEST_DECL_RE`）與 `internal/bddtrace/scanner.go`（`tsTestDeclRe`）顯式拆開 `'...'`、`"`...`"`、`` `...` `` 三種定界符，使用 `(?:\\.|[^<quote>\\])+` 精確核對起始引號並支援反斜線跳脫（`\'`、`\"`、`` \` ``、`\\`）。`WorkspaceConfirmBanner.test.ts:27`、`:64`、`:71` 已正確擷取含 `role="alert"`／`role="status"` 之完整名稱；並於 `internal/bddtrace/bddtrace_test.go`（`TestVerify_TSQuoteMatchingAndEscapes`）與 `.github/scripts/check-bdd-trace.selftest.mjs` 補齊混用引號與跳脫字元回歸測試。
  - **[P2-2] PG-03／PG-04 Go 映射修正**：移除 `internal/plan/riskpolicy_test.go`（`PG-03`）與 `internal/plan/validate_test.go`（`PG-04`）兩處不精確註解（兩檔與 `wave1-track-d-base-v1` 恢復為 0 差異），改於 `internal/gatepolicy/gate2_test.go:329` 之 `TestGate2BuildDecisionApproved` 加上 `// @bdd-scenario: PG-03, PG-04`，對齊實際驗證 `selected_risk_tier` 低於 `planner_risk_tier` 須附 `override_reason`、以及低於 `minimum_risk_tier` 必拒絕之測試行為。
- **`app_tca_test.go` 防護守則**：僅萃取 `// @bdd-scenario: TCA-01` 與 `// @bdd-scenario: TCA-05` 兩行註解，完整保留 `origin/main` 程式碼，未帶入 D3 的 `TestAppTCAGateAndRunnerRejectSymlinkEscapingCommand` 與 4 個 D3 import（`errors`、`os`、`internal/evidence`、`internal/gatepolicy`）。
- **本機整合限制（不執行 `git push`）**：依指示本階段 commit 保留於本機分支 `feat/wave1-track-d-p2-d5-bddtrace`，不推送至遠端；交接紀錄僅寫入紀錄 worktree 檔案，不於紀錄 worktree 執行 `git commit`。

## 2. 已驗證／未驗證
- **Worktree 環境準備時間**：
  - `npm --prefix frontend ci && npm --prefix frontend run build` → 耗時 `real 15.10s`（`user 15.93s`, `sys 4.39s`），`frontend/node_modules` 與 `frontend/dist` 維持 untracked/gitignored。
- **已驗證**（受測 SHA：`91efa058177e4d9ccadb76be0baa3d9a3a256704`，驗證當下即為最終工作目錄內容且與該 commit 相同；commit 後複驗 `git status --porcelain` 為空與 `git diff --check wave1-track-d-base-v1...HEAD` 通過）：
  - `npm --prefix frontend run test` → 通過（50 test files, 729 tests passed）
  - `npm --prefix frontend run build` → 通過（`vue-tsc --noEmit && vite build` 成功，`frontend/dist/index.html` 存在）
  - `npm --prefix frontend run typecheck:e2e` → 通過
  - `npm --prefix frontend run selftest:all` → 通過（`7 passed`、`3 passed`、`10 passed`）
  - `test -z "$(gofmt -l .)"` → 通過（無未格式化檔案）
  - `go build ./...` → 通過
  - `go vet ./...` → 通過
  - `go test -race ./internal/bddtrace/... -count=1` → 通過（`ok github.com/slam0504/sdlc-workbench/internal/bddtrace 1.820s`）
  - `go test -race ./... -count=1` → 通過（root package `213.986s` + `cmd/probe-codex-parallel` + 全數 21 個含測試之 `internal/*` packages 皆通過；`internal/ports`、`cmd/probe-codex-approval`、`cmd/probe-multiturn` 無測試檔）
  - `node .github/scripts/check-bdd-trace.selftest.mjs` → 通過（`8 passed, 0 failed`）
  - `node .github/scripts/check-bdd-trace.mjs` → 通過（`BDD traceability OK: 8 features, 71/71 active scenarios covered, 162 test mappings.`）
  - `node .github/scripts/check-bdd-trace.mjs --json` 與 Go `internal/bddtrace.Verify` 結果比對（stdout/pipe 比對）→ 通過（8 features、71/71 active covered、162 mappings 全數一致；`WorkspaceConfirmBanner.test.ts:27`/`:64`/`:71` 與 `PG-03`/`PG-04` -> `TestGate2BuildDecisionApproved` 皆正確）
  - `node .github/scripts/workflow-and-syntax.selftest.mjs` → 通過（`50 passed, 0 failed`）
  - `(cd schemas/codex && shasum -a 256 -c SHA256SUMS)` → 通過（全數 `OK`）
  - `(cd docs/architecture && shasum -a 256 -c SHA256SUMS)` → 通過（`sdlc-workbench-m0-plan.md`、`m1-plan.md`、`m1.5-plan.md` 全數 `OK`）
  - `git diff --check wave1-track-d-base-v1...HEAD` → 通過（0 whitespace/conflict 錯誤，48 files changed, 1951 insertions(+)）
- **未驗證**：
  - 全階段合併（S1–S4）後之整合驗證（需待整合者依 4.5 / 4.6 依序 squash 合併後於 `feat/wave1-track-d` 執行）。
  - Playwright 瀏覽器 E2E 實機執行（本階段僅驗證 `typecheck:e2e`、5 個 E2E spec 之 `// @bdd-scenario:` 註解追溯與既有 unit/selftest）。

## 3. 下一步
1. 由整合者執行 Codex 唯讀審查 r2（`codex exec -C /Users/eason/playground/project/ai-software-engineering-wave1-s2 -s read-only -o /Users/eason/playground/project/ai-software-engineering-records/wave1-track-d/review-p2-r2.md ...`），基準 SHA `3326bba794a0617020000e954413ba6bb49beb7f`、受審 SHA `91efa058177e4d9ccadb76be0baa3d9a3a256704`。
2. 審查通過後，由整合者於 `../ai-software-engineering-wave1-integ` 依 4.5 / 4.6 執行 `git merge --squash` 合併並執行整合驗證。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- S2 worktree：`/Users/eason/playground/project/ai-software-engineering-wave1-s2`
- 需各自執行 `npm --prefix frontend ci && npm --prefix frontend run build` 以產生 `frontend/node_modules` 與 `frontend/dist/index.html`（供 Go `//go:embed all:frontend/dist` 使用）；不需額外 `.env` 或機密設定。
