# Wave 2 Track D 規劃書（D3 / D2a / D4）

- **Topic**：`wave2-track-d`
- **整合分支**：`feat/wave2-track-d`
- **基底**：`origin/main`（`a48e5ddf026f528d9127cc3f78ecfaf09047e440`，PR #50 合併後）
- **唯讀參考來源**：`/Users/eason/playground/project/ai-software-engineering`（全程不動）
- **紀錄分支**：`workflow-records`（`/Users/eason/playground/project/ai-software-engineering-records/wave2-track-d/`）
- **開發原則**：依 `git-branch-workflow`（階段獨立 worktree＋Codex 唯讀審查＋依序 squash 整合＋`chore(verify)`）與 **BDD → TDD → 自動化驗收**。

---

## 階段切分與平行策略

### 第一批（平行、零重疊，起點 `wave2-track-d-base-v1`）

#### `wave2-track-d-p1`：D3（TCA runner 信任邊界拒絕與 sandbox scope 提案）
- **分支 / Worktree**：`feat/wave2-track-d-p1-d3-tca-sandbox` / `../ai-software-engineering-wave2-s1`
- **範圍與允許修改檔案**：
  - 新增：`docs/architecture/tca-sandbox-scope-proposal.md`
  - 修改：`app_gate.go`（`ensureGate` 改用 `NewTCAPolicyWithRepoRoot`）、`internal/gatepolicy/tca.go`、`internal/gatepolicy/tca_test.go`、`internal/evidence/runner.go`（補上 `validateTrustedWorkDir`、`validateTrustedRunInputs`、`validateTrustedOracleDecl` 並於 `Run()`/`runCommand()` 啟用守衛）、`internal/evidence/runner_test.go`、`app_tca_test.go`（補 `TestAppTCAGateAndRunnerRejectSymlinkEscapingCommand`）
- **硬性邊界**：
  - **禁止覆蓋** `internal/evidence/impl_evidence.go` 與 `internal/evidence/impl_evidence_test.go`（`origin/main` 已含較新完整實作）。
  - 不更動任何前端檔案或 `pre-m4-readiness-backlog.md`。
- **驗證指令**：
  - `test -z "$(gofmt -l .)"`
  - `go build ./... && go vet ./...`
  - `go test -race ./internal/gatepolicy/... ./internal/evidence/... -count=1`
  - `go test -race -run TestAppTCA . -count=1`
  - `node .github/scripts/check-bdd-trace.mjs`
  - `git diff --check wave2-track-d-base-v1...HEAD`

#### `wave2-track-d-p2`：D2a（Audit tamper-evident 無金鑰 SHA-256 雜湊鏈）
- **分支 / Worktree**：`feat/wave2-track-d-p2-d2a-audit-chain` / `../ai-software-engineering-wave2-s2`
- **範圍與允許修改檔案**：
  - 新增：`docs/architecture/d2a-audit-tamper-evident-boundaries.md`、`internal/audit/chain.go`、`internal/audit/chain_test.go`
  - 修改 Go：`app.go`、`app_lifecycle.go`、`app_taskrun.go`（`AuditVerifyResultDTO`、`VerifyAuditLog`、`verifyAuditLog`）、`app_taskrun_test.go`（拆出獨立 `TestAuditFailClosedOnCorruptChain_D2a`、`TestVerifyAuditLog_D2a`，不含 D4）
  - 修改前端（Wails binding 與 mock 表面）：`frontend/wailsjs/go/main/App.d.ts`、`App.js`、`models.ts`、`frontend/src/types.ts`、`frontend/src/lib/bindings.ts`、`frontend/src/lib/bindings.test.ts`、以及 6 份 mock 測試檔（`App.test.ts`、`cliInfoReady.test.ts`、`paneLayout.test.ts`、`registryUncertain.test.ts`、`workspaceConfirmationApp.test.ts`、`frontend/e2e/sc4/sc4-authoring-to-gate3.spec.ts`）
- **硬性邊界**：
  - **必須保留** `app.go` `auditErr` 內既有的 `hookAuditErrWrite`、`hookAuditErrSync` 與寫入／`Sync` 失敗 `Truncate`＋`Seek` rollback；失敗 rollback 時 `auditChain` 的 sequence 與 tip hash **不得前進**（必須保留並通過 `TestReadyAckRollbackWhenSyncFailsAndRetrySucceedsOnce` 與 `TestReadyAckRollbackWhenPartialWriteFailsAndRetrySucceedsOnce`）。
  - 不帶入任何 D4 程式碼或 `pre-m4-readiness-backlog.md` 修改。
- **驗證指令**：
  - `test -z "$(gofmt -l .)"`
  - `go build ./... && go vet ./...`
  - `go test -race ./internal/audit/... -count=1`
  - `go test -race -run 'TestReadyAckRollback|TestAudit|TestVerifyAuditLog_D2a|TestBindingSurface' . -count=1`
  - `npm --prefix frontend run test && npm --prefix frontend run build && npm --prefix frontend run typecheck:e2e`
  - `node .github/scripts/check-bdd-trace.mjs`
  - `git diff --check wave2-track-d-base-v1...HEAD`

---

### 第二批（待 p1 與 p2 合併進 `feat/wave2-track-d` 後依序開工）

#### `wave2-track-d-p3`：D4（資源 admission control）
- **分支 / Worktree**：`feat/wave2-track-d-p3-d4-admission` / `../ai-software-engineering-wave2-s3`
- **起點**：p2 合併並 `chore(verify)` 後之 `feat/wave2-track-d`
- **範圍**：`docs/architecture/d4-admission-control.md`、`internal/appcore/admission.go`、`internal/appcore/admission_test.go`、`app.go`、`app_sessions.go`、`app_session_restore.go`、`app_evidence.go`、`app_taskrun.go`、`app_taskrun_test.go`（獨立 `TestAdmissionStatus_D4`），以及前端 `AdmissionStatus` Wails binding 與 mock 表面。

#### `wave2-track-d-p4`：Backlog 狀態收尾（rev91）
- **分支 / Worktree**：`feat/wave2-track-d-p4-backlog-sync` / `../ai-software-engineering-wave2-s4`
- **起點**：p3 合併並 `chore(verify)` 後之 `feat/wave2-track-d`
- **範圍**：統一更新 `docs/architecture/pre-m4-readiness-backlog.md`（同步 Wave 1 PR #50 已合併與 Wave 2 D2a/D3/D4 現況，維持 `D2b`/`D6b`/`D7b` 與各項 Owner 閘門邊界不變）。

---

## 全套整合驗證指令（Gate 1）

```bash
npm --prefix frontend run test \
  && npm --prefix frontend run build \
  && npm --prefix frontend run typecheck:e2e \
  && npm --prefix frontend run selftest:all \
  && test -f frontend/dist/index.html \
  && test -z "$(gofmt -l .)" \
  && go build ./... \
  && go vet ./... \
  && go test -race ./... -count=1 \
  && node .github/scripts/check-bdd-trace.selftest.mjs \
  && node .github/scripts/check-bdd-trace.mjs \
  && node .github/scripts/validate-d6a-observation.selftest.mjs \
  && node .github/scripts/workflow-and-syntax.selftest.mjs \
  && (cd schemas/codex && shasum -a 256 -c SHA256SUMS) \
  && (cd docs/architecture && shasum -a 256 -c SHA256SUMS) \
  && git diff --check origin/main...HEAD
```
