# 交接紀錄：m4-slice-convergence-p3-c2-sc4-e2e

- **目前狀態**：待審查 r3（已依 r2 意見修正，分支：`feat/m4-slice-convergence-p3-c2-sc4-e2e`，最新 SHA：`1de9d137b5170559c4e87086598243a94ef75f31`）
- **基準起點**：`m4-slice-convergence-base-v3`（`fcdeea36cab38cf7ac6a3c3c3faeb4c1946eefa5`）
- **相關連結**：規劃書 `m4-slice-convergence-plan-v1`（`docs/superpowers/plans/2026-12-04-m4-slice-convergence.md`） ｜ 票單 `m4-slice-convergence-plan-v1` ｜ 審查紀錄 `m4-slice-convergence/review-p3-r1.md`（r1 需修正）、`m4-slice-convergence/review-p3-r2.md`（r2 需修正；r3 待產出）

## 1. 已做的決定
- **嚴格提取 C2 並剝離軌道 D**（`eaf85bd03adae5c336f4ee1e0e4449692d7ed607`）：
  - `frontend/src/lib/planTemplates.ts` 與 `frontend/src/lib/planTemplates.test.ts`：將 `plan/permissions/<id>.yaml` 模板由純註解（`permissionsCommentOnly`）更新為 `permission_schema: 1` 骨架（`permissionsSchemaV1Skeleton`，含 `permission_schema: 1`、`allow: []`、`ask: []`、`deny: []`）並同步更新單元測試。
  - `frontend/e2e/playwright.config.ts`：`testIgnore` 加入 `'sc4/**'`，使預設煙霧套件不誤收 SC4 走查測試。
  - `frontend/e2e/playwright.sc4.config.ts`：獨立 SC4 Playwright 設定（`testDir: sc4`、`webServer` 使用 `npm run preview -- --host 127.0.0.1 --port 4173 --strictPort`、系統 Chrome）。
  - `frontend/e2e/sc4/sc4-authoring-to-gate3.spec.ts`：保留 B3b-ready 的 `ReadyAck` mock 與 C1 的 Spec/Gate 1 → Plan/Gate 2 → TCA → TaskRun/Implementation Evidence/Gate 3 完整 mock，**移除**軌道 D 的兩個 stub（`VerifyAuditLog` 與 `AdmissionStatus`）。
- **依審查 r1 修正 SC4 兩項 P2 驗證缺口**（`8a09313de5a4df85c56561e5faee4bc32258c5e8`，僅修改 `frontend/e2e/sc4/sc4-authoring-to-gate3.spec.ts`）：
  - **Plan 編輯、儲存與提交**：在建立 `plan/P1.yaml` 之後、送出 Gate 2 之前，透過 PlanWorkspace 的 CodeMirror 編輯器將 `plan/P1.yaml` 編輯為有效內容（補入 40 碼 `analysis_base_commit`、`spec_manifest`、task `T1` 的 `title: "Implement SC4 slice"`、`scenarios`、`minimum_risk_tier: medium`、`planner_risk_tier: high` 與 `test_contract`），點擊儲存觸發 `PlanWrite`，依序執行 `preview-commit`（`PreviewPlanCommit`）與 `confirm-commit`（`ConfirmPlanCommit`），再點擊送核（`SubmitPlanForApproval`）。mock 端驗證 commit token 與「已 commit 才可送核」前置條件，測試端嚴格斷言 `PlanWrite` 收到的編輯後內容及操作順序為 `['PlanWrite', 'PreviewPlanCommit', 'ConfirmPlanCommit', 'SubmitPlanForApproval']`。
  - **G2-SC4 風險決議斷言**：mock 的 `GateDecide` 對 `gate2` `approved` 強制要求非空 `riskSelections` 並保存 `recordedRiskSelections`，且 `StartTaskRunSession` 改從 `recordedRiskSelections` 讀取 `G2-SC4` 對 `T1` 的 `SelectedRiskTier`（缺漏即拋錯）；測試端嚴格斷言 `recordedRiskSelections` 等於 `[{ approvalId: 'G2-SC4', selections: [{ TaskID: 'T1', SelectedRiskTier: 'medium', OverrideReason: 'SC4 risk selection' }] }]`。
- **依審查 r2 修正 SC4 scenario tag 與 Plan 引用對齊**（`1de9d137b5170559c4e87086598243a94ef75f31`，僅修改 `frontend/e2e/sc4/sc4-authoring-to-gate3.spec.ts`）：
  - 依正式後端 `app.go:4544` `parseScenarioTags` 僅擷取 `Scenario:` 上一行 `@tag` 作為 scenario ID 的契約，在 `spec/features/sc4.feature` 的 `Scenario: Complete flow` 上方加入 `@SC4`，並將 `plan/P1.yaml` 中 task `T1` 的 `scenarios: ["Complete flow"]` 改為 `scenarios: ["SC4"]`，同時新增 `expect(p1Writes[1].content).toContain('scenarios: ["SC4"]')` 明確斷言；保留既有 Plan 內容、`['PlanWrite', 'PreviewPlanCommit', 'ConfirmPlanCommit', 'SubmitPlanForApproval']` 操作順序與 `G2-SC4` 風險決議斷言。
- **嚴守檔案邊界**：本輪僅修改 `frontend/e2e/sc4/sc4-authoring-to-gate3.spec.ts`，未引入軌道 D、未變更 Go 程式碼或 `docs/architecture/pre-m4-readiness-backlog.md`，亦未 rebase 或 force push。

## 2. 已驗證／未驗證
- **已驗證**（受測程式碼與 `1de9d137b5170559c4e87086598243a94ef75f31` 完全一致）：
  - `npm --prefix frontend run test` → 通過（50 test files / 728 tests passed）
  - `npm --prefix frontend run build && test -f frontend/dist/index.html` → 通過（`vue-tsc --noEmit && vite build`，built in 4.70s）
  - `npm --prefix frontend run typecheck:e2e` → 通過（`tsc --noEmit -p tsconfig.e2e.json`）
  - `cd frontend && npx playwright test --config=e2e/playwright.sc4.config.ts` → 通過（1 passed in 3.7s，使用本機 Chrome 與 `npm run preview`）
  - `test -z "$(gofmt -l .)"` → 通過
  - `go build ./...` → 通過
  - `go vet ./...` → 通過
  - `go test -race ./... -count=1` → 通過（24 個含測試 Go packages 全部 `ok`，另 3 個 `[no test files]`）
  - `(cd schemas/codex && shasum -a 256 -c SHA256SUMS)` → 通過
  - `(cd docs/architecture && shasum -a 256 -c SHA256SUMS)` → 通過
  - `git diff --check origin/main...HEAD` → 通過
  - `test -z "$(git status --porcelain)"` → 通過（工作區乾淨）
- **未驗證**：
  - 真實 Wails 後端執行期（非 Playwright mock）下的 SC4 走查 → 本階段定位為前端 E2E 驗收套件（以 `window.go.main.App` mock 驅動），實際 Wails/GitHub 整合行為屬後端與整合測試範疇。
  - Codex 唯讀審查 r3 → 待整合者針對 `1de9d137b5170559c4e87086598243a94ef75f31` 執行並產出 `m4-slice-convergence/review-p3-r3.md`。

## 3. 下一步
1. 整合者依 `git-branch-workflow` skill 第 5 節對 `/Users/eason/playground/project/ai-software-engineering-m4-p3` 呼叫 `codex exec -s read-only` 審查 `1de9d137b5170559c4e87086598243a94ef75f31`（基準 SHA `fcdeea36cab38cf7ac6a3c3c3faeb4c1946eefa5`），產出 `m4-slice-convergence/review-p3-r3.md`。
2. 審查通過後，整合者依草案 4.5–4.7 合併 p3 至 `feat/m4-slice-convergence`、執行整合驗證，並於合併回 `main` 前向使用者確認 PR 流程。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- 本階段無需在 `.env` 寫入密碼或 Token。
- 每個 worktree 需各自安裝前端依賴：`cd /Users/eason/playground/project/ai-software-engineering-m4-p3 && npm --prefix frontend ci`（前次實測耗時 5.647 秒，安裝 310 packages）。
- 執行 `playwright.sc4.config.ts` 需先建置 `frontend/dist`（`npm --prefix frontend run build`），且本機須可執行系統 Chrome（`channel: 'chrome'`）並於 `127.0.0.1:4173` 啟動 `vite preview`；在 AI agent 沙箱中執行 worktree 指令、Playwright 與 Go 測試需開啟 `BypassSandbox: true`。
