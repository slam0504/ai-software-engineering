# m4-slice-convergence 規劃書

- Topic：`m4-slice-convergence`
- 整合分支：`feat/m4-slice-convergence`
- 基準 commit：`22d8851d2010aace33f4ddc357542f142dd74312`（`origin/main`）
- 紀錄分支：`workflow-records`（worktree：`../ai-software-engineering-records`）
- 整合 worktree：`../ai-software-engineering-m4-integ`（主 checkout `/Users/eason/playground/project/ai-software-engineering` 作為 `rev90` 唯讀提取來源，原樣保留不動）
- MR 策略：完成 4.7 步驟 1 驗證後向使用者確認，再以 GitHub PR 合併回 `main`；PR #48（`docs-and-app-split`）暫緩合併，待本批次落地後再 rebase。

## 目標

將主工作樹中已完成工程實作、但尚未完整驗證與分批提交的軌道 B 尾聲（`B3b-ready`、`B3b-RC-1`）與軌道 C（`C1a`、`C1b`、`C1c`、`C2`）依序拆成三個乾淨階段，解開與尚未經 Owner 裁決之軌道 D（`D1`、`D2a`、`D3`、`D4`、`D5`、`D6a`、`D7a`）的耦合，逐批通過完整驗證、Codex 唯讀審查與整合驗證。

## 驗證指令

每個階段在各自 worktree（以及整合者在 4.6／4.7）執行完整驗證：

```bash
npm --prefix frontend run test \
  && npm --prefix frontend run build \
  && test -f frontend/dist/index.html \
  && test -z "$(gofmt -l .)" \
  && go build ./... \
  && go vet ./... \
  && go test -race ./... -count=1 \
  && (cd schemas/codex && shasum -a 256 -c SHA256SUMS) \
  && (cd docs/architecture && shasum -a 256 -c SHA256SUMS) \
  && git diff --check origin/main...HEAD
```

- p3（C2）除上述指令外，須另行執行 SC4 Playwright 走查測試並記錄結果。

## 階段規劃（因 17 個跨批共用檔，三階段嚴格依序進行）

### p1：`feat/m4-slice-convergence-p1-b3b-ready-rc`（B3b-ready + B3b-RC-1）

| 欄位 | 內容 |
|---|---|
| 範圍 | `app.go`（僅 `B3b-ready`：`readyAckMu`/`readyAckRecorded`、`auditErr`、`ReadyAck`/`readyAck`）、`app_cliinfo_ready_test.go`、`docs/architecture/b3b-rc-checklist.md`、`frontend/wailsjs/go/main/App.d.ts`、`frontend/wailsjs/go/main/App.js`（僅 `ReadyAck`）、`frontend/src/types.ts`（僅 `ReadyBindings`）、`frontend/src/lib/bindings.ts`（僅 `ReadyAck`）、`frontend/src/lib/bindings.test.ts`（僅 `ReadyAck`）、`frontend/src/App.vue`（僅 `refreshCliInfo()` `ReadyAck` 閘控）、`frontend/src/App.test.ts`（僅 `B3b-ready`）、`frontend/src/cliInfoReady.test.ts`（僅 `B3b-ready`）、`frontend/src/paneLayout.test.ts`／`frontend/src/registryUncertain.test.ts`／`frontend/src/workspaceConfirmationApp.test.ts`（僅補齊 `ReadyAck` mock） |
| 前置階段 | 無 |
| 共用檔案負責者 | 僅 p1 修改上述檔案之 `B3b-ready` 區塊；**不得**帶入 C1／C2、軌道 D（`D2a` `auditChain`／`VerifyAuditLog`、`D4` `AdmissionStatus`）或 12/03 未列票 Codex 修復 |
| 允許開始條件 | `m4-slice-convergence-base-v1` 已建立並推送 |
| 完成條件 | 1. `app.go` 的 `auditErr()` 不依賴 `a.auditChain`（D2a），改為在持有 `auditMu` 下直接將 JSON 行寫入 `a.auditF` 並 `Sync()`，維持 fail-loud、audit 失敗不 latch 可重試、成功後 idempotent 的全部 `B3b-ready` 契約。<br>2. `docs/architecture/b3b-rc-checklist.md` 完整納入。<br>3. 上述完整驗證指令（`vitest`、`frontend build`、`gofmt`、`go build`、`go vet`、`go test -race ./... -count=1`、checksums、`git diff --check`）全數通過。 |

### p2：`feat/m4-slice-convergence-p2-c1-m4-slice`（C1a + C1b + C1c）

| 欄位 | 內容 |
|---|---|
| 範圍 | C1a／C1b／C1c 全部 40 個專屬檔（`internal/taskrun/**`、`internal/claude/permissions*.go`、`internal/evidence/impl_evidence*.go`、`internal/evidence/types.go`、`internal/evidence/journal*.go`、`internal/forge/github*.go`、`internal/gatepolicy/gate3*.go`、`frontend/src/components/TaskRunWorkspace.*`、`GateConsole.*`、`SessionList.*`、`frontend/src/i18n/**`、`gateRouting.*`、`stores/gate.*`、`stores/session.*`）、`app.go`（僅 C1a／C1b 接線）、`app_taskrun.go`、`app_taskrun_test.go`、`app_gate_test.go`（僅 C1b 測試更新，不含 D5 註解）、`internal/evidence/runner.go`（僅 `impl_evidence.go` 所需的最小 `ErrUntrustedTarget` 與 `validateTrusted*` helper）、`frontend/wailsjs/**` 與 `frontend/src/*` 共用檔（僅 C1c 10 個 TaskRun／Gate 3 bindings 與 UI 整合，不含 `VerifyAuditLog`／`AdmissionStatus`） |
| 前置階段 | `p1` 已整合並通過 4.6 驗證 |
| 共用檔案負責者 | 僅 p2 修改；**嚴格剝離軌道 D**：不含 `internal/audit/`（D2a）、`internal/appcore/admission.go`（D4）、`app_taskrun.go` 中 4 處 `ensureAdmission()` 呼叫與 `VerifyAuditLog`/`AdmissionStatus` bindings、D3 `tca-sandbox-scope-proposal.md` 與 `tca.go` 變更、D5 `@bdd-scenario` 註解 |
| 允許開始條件 | `m4-slice-convergence-base-v2` 已建立並推送 |
| 完成條件 | 1. C1a（TaskRun domain／journal／repair／STALE、permission schema v1、`implementation_evidence`）、C1b（GitHub forge adapter、`Gate3Deps` 接線）、C1c（`TaskRunWorkspace.vue`、`GateConsole.vue`、i18n 與前端 bindings）完整落地且不依賴軌道 D。<br>2. 完整驗證指令全數通過。 |

### p3：`feat/m4-slice-convergence-p3-c2-sc4-e2e`（C2 SC4 E2E）

| 欄位 | 內容 |
|---|---|
| 範圍 | `frontend/src/lib/planTemplates.ts`、`frontend/src/lib/planTemplates.test.ts`、`frontend/e2e/playwright.config.ts`、`frontend/e2e/playwright.sc4.config.ts`、`frontend/e2e/sc4/sc4-authoring-to-gate3.spec.ts`（移除 D2a/D4 mock stub） |
| 前置階段 | `p2` 已整合並通過 4.6 驗證 |
| 共用檔案負責者 | 僅 p3 修改上述 5 檔 |
| 允許開始條件 | `m4-slice-convergence-base-v3` 已建立並推送 |
| 完成條件 | 1. `planTemplates.ts` 產出 `permission_schema: 1` 骨架並通過 vitest。<br>2. `playwright.sc4.config.ts` 與 `sc4-authoring-to-gate3.spec.ts` 獨立於預設 E2E suite，且實際執行 SC4 Playwright 測試通過。<br>3. 完整驗證指令全數通過。 |
