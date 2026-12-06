# 交接紀錄：wave2-track-d-p1-d3-tca-sandbox

- **目前狀態**：待審查（第 2 輪修正完成；分支：`feat/wave2-track-d-p1-d3-tca-sandbox`，最新 SHA：`ca1f81fa70da668c298ebbe25956898daf78a3ea`；前次受審 SHA：`c9fc70a00cfe0b2849b58840d25ae975a68cb3f5`；未推送至遠端）
- **基準起點**：`wave2-track-d-base-v1`（`6efa3171d79992db3ef3bbb2cc9bdf358200c20f`）
- **相關連結**：規劃書 `wave2-track-d-plan-v1`（`docs/superpowers/plans/2026-12-05-wave2-track-d.md`） ｜ 票單 `wave2-track-d-plan-v1` ｜ r1 審查紀錄 [review-p1-r1.md](file:///Users/eason/playground/project/ai-software-engineering-records/wave2-track-d/review-p1-r1.md)

## 1. 已做的決定
- **TCA Gate Policy 綁定 repo root**：將 `app_gate.go` `ensureGate` 內 `gatepolicy.NewTCAPolicy(...)` 改為 `gatepolicy.NewTCAPolicyWithRepoRoot(..., root)`，並於 `internal/gatepolicy/tca.go` 強制 `ValidateTrustedTarget`、`ValidateTrustedRepo`、`ValidateTrustedCommand` 與 `ErrUntrustedTarget`。
- **r2 P2-1 修正 — `ReconcileBindings` fail-closed（`internal/gatepolicy/tca.go`）**：當 `repoRoot != ""` 時，改為一律先驗證 `ValidateTrustedTarget(p.repoRoot, ".")`、解析並驗證 `rec.Subject`（`parseAndValidateTCASubject`）、確認 `base_commit` 存在與 `p.loader != nil`、呼叫 `p.loader.LoadAt(gitOID(baseDigest), planID)` 與 `taskByID(pl, taskID)`，再執行 `ValidateTrustedCommand(p.repoRoot, task.TestContract.Command)`；上述任一步失敗即回傳明確錯誤（fail-closed），不影響無 `repoRoot` 既有測試行為；並於 `internal/gatepolicy/tca_test.go` 新增 `TestTCAReconcileBindingsRepoRootFailClosed` 涵蓋所有異常路徑。
- **r2 P2-2 修正 — 拒絕反斜線路徑繞過（`internal/gatepolicy/tca.go`、`internal/evidence/runner.go`）**：移除 `ValidateTrustedTarget`/`validateTrustedTarget` 將 `\` 轉成 `/` 的正規化邏輯，並於 `ValidateTrustedTarget`/`validateTrustedTarget`、`validateCommandToken`、`validateTrustedRepo`、`validateTrustedWorkDir` 明文拒絕含 `\` 的路徑或 token（回傳 `ErrUntrustedTarget`），消除驗證路徑與 `runCommand` 原始參數在 macOS/Unix 下之不一致；並於 `internal/gatepolicy/tca_test.go` 與 `internal/evidence/runner_test.go` 補齊含實體 `scripts\run.sh` escaping symlink（含 committed worktree symlink）在 `ValidateTrusted*`、`BuildDecision`、`ReconcileBindings`、`Run()` 與 `runCommand()` 均遭 `ErrUntrustedTarget` 拒絕之回歸測試。
- **Evidence Runner 信任邊界守衛與既有 helper 共用**：保留 `origin/main` 已含於 `internal/evidence/impl_evidence.go` 與 `impl_evidence_test.go` 的實作與測試 helper；於 `internal/evidence/runner.go` 補齊 `validateTrustedWorkDir`、`validateTrustedRunInputs`、`validateTrustedOracleDecl`，並在 `Run()` 與 `runCommand()` 啟用；`internal/evidence/runner_test.go` 重用 `impl_evidence_test.go` 已定義的 `plantMarkerScript`、`prependFakeGitToPath`、`assertMarkerUntouched`，避免重複宣告。
- **D3 Sandbox Scope 提案文件**：新增 `docs/architecture/tca-sandbox-scope-proposal.md`，載明 owner 立項閘門與退出條件；在未通過前維持 `ErrUntrustedTarget` 拒絕機制。
- **App 整合測試**：於 `app_tca_test.go` 補齊 `TestAppTCAGateAndRunnerRejectSymlinkEscapingCommand`，保留既有的 `// @bdd-scenario:` 註解不動。

## 2. 已驗證／未驗證
- **已驗證**（r2 受測 SHA：`ca1f81fa70da668c298ebbe25956898daf78a3ea`，worktree：`/Users/eason/playground/project/ai-software-engineering-wave2-s1`）：
  - `test -z "$(gofmt -l .)"` → 通過（exit code 0）
  - `go build ./... && go vet ./...` → 通過（exit code 0）
  - `go test -race ./internal/gatepolicy/... ./internal/evidence/... -count=1` → 通過（exit code 0，`internal/gatepolicy` 2.114s、`internal/evidence` 10.734s）
  - `go test -race -run TestAppTCA . -count=1` → 通過（exit code 0，3.597s）
  - `node .github/scripts/check-bdd-trace.mjs` → 通過（exit code 0，`BDD traceability OK: 8 features, 71/71 active scenarios covered, 162 test mappings.`）
  - `git diff --check wave2-track-d-base-v1...HEAD` → 通過（exit code 0）
  - `git diff --name-only wave2-track-d-base-v1...HEAD` → 僅含 7 個允許檔案（`app_gate.go`、`app_tca_test.go`、`docs/architecture/tca-sandbox-scope-proposal.md`、`internal/evidence/runner.go`、`internal/evidence/runner_test.go`、`internal/gatepolicy/tca.go`、`internal/gatepolicy/tca_test.go`），不含 `impl_evidence.go`／`impl_evidence_test.go`
- **未驗證**：
  - 全套整合驗證（`go test -race ./... -count=1`、`frontend` test/E2E、`SHA256SUMS` 等）→ 依工作流待整合者於合併進 `feat/wave2-track-d` 後執行（4.6）

## 3. 下一步
1. 整合者將 `feat/wave2-track-d-p1-d3-tca-sandbox`（`ca1f81fa70da668c298ebbe25956898daf78a3ea`）送 Codex 第 2 輪唯讀審查（4.4），並於 `workflow-records` commit 紀錄。
2. 審查通過後依 4.5／4.6 squash 合併進 `feat/wave2-track-d` 並執行整合驗證。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- 新建 worktree 執行 `go build ./...` 前，需先於 worktree 內建置前端靜態產物（`npm --prefix frontend ci && npm --prefix frontend run build`）以滿足 `main.go` `all:frontend/dist` embed 需求。
