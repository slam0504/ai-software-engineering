# 交接紀錄：m4-slice-convergence-p2-c1-m4-slice

- **目前狀態**：待審查 r2（分支：`feat/m4-slice-convergence-p2-c1-m4-slice`，最新 SHA：`5484158ccc890ab8bf771fe65a2374382d466743`）
- **基準起點**：`m4-slice-convergence-base-v2`（`7847195c9da7c87c55cbb91917a4e544c83a21ec`）
- **相關連結**：規劃書 `m4-slice-convergence-plan-v1`（`docs/superpowers/plans/2026-12-04-m4-slice-convergence.md`） ｜ 票單 `m4-slice-convergence-plan-v1` ｜ 審查紀錄 `m4-slice-convergence/review-p2-r1.md`（r1 需修正；r2 待產出）

## 1. 已做的決定
- **嚴格剝離軌道 D 與 C2**：
  - `app.go` 僅併入 C1a／C1b 接線（`taskRun*`/`forge*`/`activeGate3Ctx`、`SessionInfo.TaskRunID`/`SnapshotDigest`、`startupRepairTaskRuns`、`closeTaskRunJournal`、`ensureGate()` 改接 `a.gate3Deps()`、`gateListReconciled`、`gateDecide`、`scopeForSubject` `"gate3_promotion"`、`reconcileLocked`、`startSession`/`removeSession` TaskRun 接線、`allocateClaudeResources`/`startClaudeWithOptions` 注入 `SettingsJSON` 與 `TASK_RUN_ID`），保留 p1 的 `auditErr()` 回滾實作與 `ReadyAck` 不動，未引入 `internal/audit`（D2a）、`admission`（D4）、`NewTCAPolicyWithRepoRoot`（D3）或 `codexBroadcastNotifications`/`codexFrameIdentity`（12/03 未列票修復）。
  - 保留 `app.go` 的 `createSession` → `createSessionImpl` 薄包裝分層（移除 `ensureAdmission()` 呼叫），讓 `app_taskrun.go` 的 `startTaskRunSession` 能通過 `TestProtectedImplementationsAreOnlyReachedThroughTheirWrapper`。
  - `app_taskrun.go` 與 `app_taskrun_test.go` 移除 D2a（`AuditVerifyResultDTO`、`VerifyAuditLog`/`verifyAuditLog`、`TestAuditFailClosedOnCorruptChain_D2a`）與 D4（`AdmissionSnapshotDTO`、`AdmissionStatus`/`admissionStatus`、4 處 `ensureAdmission()` 呼叫、`TestVerifyAuditLog_D2aAndAdmissionStatus_D4`），保留 `TestTaskRunStartupRepairedLatchNotSetOnError`。
  - `internal/evidence/runner.go` 僅加入 `impl_evidence.go`／`impl_evidence_test.go` 編譯與測試所需的最小 `ErrUntrustedTarget` 及 `validateTrustedRepo`/`validateTrustedStatePath`/`validateTrustedIdentifier`/`validateTrustedCommitRef`/`validateTrustedTarget`/`validateTrustedCommand` 等 helper，未更動既有的 `Run`/`runCommand`（D3）；將 `impl_evidence_test.go` 使用的三個測試輔助函式（`plantMarkerScript`、`prependFakeGitToPath`、`assertMarkerUntouched`）內聯至 `impl_evidence_test.go`，避免更動 `runner_test.go`。
  - 移除自原工作樹複製測試檔中混入的 D5 `// @bdd-scenario:` 註解（`app_gate_test.go`、`frontend/src/components/SessionList.test.ts`、`frontend/src/stores/session.test.ts`），以及所有 `frontend/wailsjs/**` 與 `frontend/src/**` 中的 `VerifyAuditLog`/`AdmissionStatus`/`AuditVerifyResult*`/`AdmissionSnapshot*`。
  - 未更動 `planTemplates.ts`、`frontend/e2e/sc4/**`（C2）與 `docs/architecture/pre-m4-readiness-backlog.md`。
- **r1 審查意見修正（commit `5484158ccc890ab8bf771fe65a2374382d466743`）**：
  - **[P1] `internal/evidence/impl_evidence.go` + `impl_evidence_test.go`**：新增 `validateImplWorktreeCommand` / `rejectAbsoluteCommandToken`，在保留 `validateTrustedCommand` 既有信任邊界防護的同時，於配置 worktree 前及建立 detached worktree 後（對 `canonicalRoot` 與 `w.Dir`）檢查 `Executable`、每個 `Argv` 元素與 `key=value` 參數值，拒絕任何絕對路徑（含指向原 `repoRoot` 或其 symlink 展開路徑）與逃逸至 detached worktree 外的 symlink，fail-closed 回傳 `ErrUntrustedTarget`；於 `impl_evidence_test.go` 補上 `TestRunImplementationEvidence_RejectsRepoRootAbsolutePathBypass`（指定 `HeadCommit` 失敗、原工作樹同路徑改成成功，以 `sh <absRepoRoot>/run_test.sh` 等變體呼叫均回傳 `ErrUntrustedTarget` 且不產生 `green` evidence 或 zombie worktree）。
  - **[P2] `frontend/src/components/TaskRunWorkspace.vue` + `TaskRunWorkspace.test.ts`**：將固定取第一筆 active Gate 2 的 `activeGate2` 改為先整理 `activeGate2s`，再依 `selectedPlanId`（優先取 `planIdInput.trim()`，其次取所選 TCA subject 的 `planId`）比對 `subject === 'plan:' + planId`，同時保留無 TCA 時由首筆 `plan:` Gate 2 初始化 `planIdInput` 的行為；若該計畫無 active Gate 2 則回傳 `undefined`，不再誤送其他計畫的 `gate2_approval_id`；於 `TaskRunWorkspace.test.ts` 補上多計畫（`P1`/`G2-P1`/`TCA-P1` 與 `P2`/`G2-P2`/`TCA-P2`）切換及缺少該計畫 Gate 2 的兩項回歸測試。

## 2. 已驗證／未驗證
- **已驗證**（受測程式碼與 `5484158ccc890ab8bf771fe65a2374382d466743` 完全一致）：
  - `npm --prefix frontend run test` → 通過（50 test files / 728 tests passed）
  - `npm --prefix frontend run build && test -f frontend/dist/index.html` → 通過（`vue-tsc --noEmit && vite build`，`built in 4.59s`）
  - `test -z "$(gofmt -l .)"` → 通過
  - `go build ./...` → 通過
  - `go vet ./...` → 通過
  - `go test -race ./... -count=1` → 通過（全 24 個含測試之 Go packages 通過，另 3 個無測試檔套件；含新增 `TestRunImplementationEvidence_RejectsRepoRootAbsolutePathBypass`）
  - `(cd schemas/codex && shasum -a 256 -c SHA256SUMS)` → 通過
  - `(cd docs/architecture && shasum -a 256 -c SHA256SUMS)` → 通過
  - `git diff --check origin/main...HEAD` → 通過（於 `5484158ccc890ab8bf771fe65a2374382d466743` 提交後再次執行確認通過）
- **未驗證**：
  - C2 SC4 Playwright 走查測試 → 依規劃書屬 p3 階段範圍。
  - 真實 GitHub API 端到端呼叫 → 本階段以 `internal/forge/github_test.go` 與 `httptest` 替身驗證（`WORKBENCH_GITHUB_TOKEN` 等連線測試非本機單元測試範圍）。
  - Codex 唯讀審查 r2 → 待整合者針對 `5484158ccc890ab8bf771fe65a2374382d466743` 執行並產出 `review-p2-r2.md`。

## 3. 下一步
1. 整合者依 `git-branch-workflow` skill 第 5 節對 `/Users/eason/playground/project/ai-software-engineering-m4-p2` 呼叫 `codex exec -s read-only` 審查 `5484158ccc890ab8bf771fe65a2374382d466743`（基準 SHA `7847195c9da7c87c55cbb91917a4e544c83a21ec`），產出 `m4-slice-convergence/review-p2-r2.md`。
2. 審查通過後，整合者於 `/Users/eason/playground/project/ai-software-engineering-m4-integ` 依草案 4.5／4.6 執行 squash merge 至 `feat/m4-slice-convergence` 與整合驗證，並建立 `m4-slice-convergence-base-v3` 以啟動 p3。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- 本階段無需在 `.env` 寫入密碼或 Token（測試皆使用 `httptest`／fake CLI）；若於開發環境實際使用 C1b GitHub Forge，需設定 `WORKBENCH_GITHUB_TOKEN`（或 `GITHUB_TOKEN`／`GH_TOKEN`）與 repo 識別（可由 git `origin` remote 推導）。
- 每個 worktree 需各自安裝前端依賴：`cd /Users/eason/playground/project/ai-software-engineering-m4-p2 && npm --prefix frontend ci`（實測耗時 4.871 秒）。
- 因 p2 worktree 位於主工作樹外且 Go 測試需使用 unix socket／loopback，在 AI agent 沙箱中執行需開啟 `BypassSandbox: true`。
