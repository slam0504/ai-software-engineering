# 交接紀錄：wave2-track-d-p4-backlog-sync

- **目前狀態**：待審查（分支：`feat/wave2-track-d-p4-backlog-sync`，最新 SHA：`8e8245605655d9081413adce1f62a33a1441366b`；未推送至遠端）
- **基準起點**：`feat/wave2-track-d`（`1663a2f7bfed3a3d4c8d7e30cb3ab7d34041122a`）
- **相關連結**：規劃書 `wave2-track-d-plan-v1`（`docs/superpowers/plans/2026-12-05-wave2-track-d.md`）｜ 票單 `wave2-track-d-plan-v1` ｜ 審查紀錄 待整合者送審

## 1. 已做的決定
- **僅修改目標文件**：嚴格限定僅更新 `docs/architecture/pre-m4-readiness-backlog.md` 至 rev91，未改動任何程式碼、`docs/architecture/SHA256SUMS` 或凍結計畫文件；未改動主工作樹、`main` 或 `feat/wave2-track-d`，未執行 `git push`，亦未於 `records` worktree 執行 `git commit`。
- **嚴格依據 `feat/wave2-track-d`（`1663a2f7bfed3a3d4c8d7e30cb3ab7d34041122a`）實況區分 Wave 1 與 Wave 2 狀態**：
  - **Wave 1（PR #50 已合併至 `main` `a48e5dd`）**：更新檔頭、軌道 D 邊界說明、`D1`／`D5`／`D6a`／`D7a` 狀態（`rev91`）與修訂記錄。其中 `D1` 明確標示 M4.5 前置項（`internal/domainspec/step_rank_check.go`、`internal/domainspec/a9_fixture_test.go`、`domainspec-m45-preconditions.md`）已進 `main`、M4.5 實作仍須待 M4 完成與 owner 放行；`D5`（`internal/bddtrace/`、`.github/scripts/check-bdd-trace.mjs`、71/71 active scenarios、162 mappings，已掛入 `.github/workflows/ci.yml` `checksums` job）與 `D6a`（`d6a-exploratory-workflow-contract.md`、`schemas/exploratory-observation.schema.json`、`.github/scripts/validate-d6a-observation.mjs`，selftest 已掛入 CI `checksums` job）與 `D7a`（`gherkin-runner-spike.md`）已進 `main`，且保留 `D6b` 未授權／待 owner 裁決與 `D7b` 暫停（依賴 `D6b` 與 owner 裁決）。
  - **Wave 2（已落地於 `feat/wave2-track-d`，待 PR 合併進 `main`，未誤寫為已併入 `main`）**：更新 `D3`（`app_gate.go`、`internal/gatepolicy/tca.go`、`internal/evidence/runner.go`、fail-closed `ReconcileBindings`、反斜線與 symlink escape 防護、`tca-sandbox-scope-proposal.md`；保留 sandbox 提案立項與退出條件由 owner 裁決）、`D2a`（`internal/audit/chain.go`、`app.go`、`app_lifecycle.go`、`app_taskrun.go`、前端 `VerifyAuditLog` binding、`d2a-audit-tamper-evident-boundaries.md`；保留宣稱邊界檢核表與 `D2b` 外部簽章／checkpoint／資料治理政策為未授權／待 owner 裁決）與 `D4`（`internal/appcore/admission.go`、`app_admission.go`、`app_sessions.go`、`app_session_restore.go`、`app_evidence.go`、`app_taskrun.go`、前端 `AdmissionStatus` binding、`d4-admission-control.md`：涵蓋每 provider session 上限、兩階段 idle parking／suspend 與多代殘留清理確認、CPU／RSS 警示、完整 context 與三條 log 路徑寫入前有界上限並保留 terminal `state_change` 收尾、evidence runner 併行上限；保留正式上限數值由 owner 裁決）。
- **保留既有狀態與歷史紀錄**：`B1`/`B2`/`B3a`/`B3b`/`C` 軌既有狀態、估點表、歷史小計與 `rev1`–`rev90` 原文均維持不變；`pre-m4-readiness-backlog.md` 內 56 處相對連結與所有提及檔案路徑皆已確認在 `ai-software-engineering-wave2-s4` 存在。

## 2. 已驗證／未驗證
- **已驗證**（於 `/Users/eason/playground/project/ai-software-engineering-wave2-s4` 對最終 commit `8e8245605655d9081413adce1f62a33a1441366b` 實跑通過）：
  - `(cd docs/architecture && shasum -a 256 -c SHA256SUMS)` → 通過（exit code 0：`sdlc-workbench-m0-plan.md: OK`、`sdlc-workbench-m1-plan.md: OK`、`sdlc-workbench-m1.5-plan.md: OK`）
  - `node .github/scripts/check-bdd-trace.mjs` → 通過（exit code 0：`BDD traceability OK: 8 features, 71/71 active scenarios covered, 162 test mappings.`）
  - `git diff --check 1663a2f7bfed3a3d4c8d7e30cb3ab7d34041122a...HEAD` → 通過（exit code 0，無空白錯誤）
  - `git diff --name-only 1663a2f7bfed3a3d4c8d7e30cb3ab7d34041122a...HEAD` → 僅輸出 `docs/architecture/pre-m4-readiness-backlog.md`
  - 補充檢查：`pre-m4-readiness-backlog.md` 內 56 處相對檔案連結檢查 56/56 存在（0 missing）；`git status --short` 為空。
- **未驗證**：
  - 本階段為純文件同步（僅修改 `docs/architecture/pre-m4-readiness-backlog.md`），未重跑 Go / 前端測試或 `wails build`（p1–p3 整合驗證已於基準 `1663a2f7bfed3a3d4c8d7e30cb3ab7d34041122a` 完成，p4 整合驗證依 4.6 由整合者合併後執行）。

## 3. 下一步
1. 整合者將 `feat/wave2-track-d-p4-backlog-sync`（受審 SHA：`8e8245605655d9081413adce1f62a33a1441366b`，基準 SHA：`1663a2f7bfed3a3d4c8d7e30cb3ab7d34041122a`）送 Codex 唯讀審查（草案 4.4）。
2. 審查通過後依 4.5／4.6 squash 合併進 `feat/wave2-track-d` 並執行整合驗證；於 `workflow-records` worktree 提交紀錄。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- 本階段僅修改文件並執行 checksums／BDD trace／git diff 檢查，不需額外 `.env`、建置 `frontend/dist` 或啟動相依服務。
