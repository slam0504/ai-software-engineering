# 交接紀錄：docs-and-app-split-p1-readme-docs

- **目前狀態**：待審查（分支：`feat/docs-and-app-split-p1-readme-docs`，最新 SHA：`a563be697f9f2374b432c2104611d43648878cd8`）
- **基準起點**：`docs-and-app-split-base-v1`（`bc05596da0f6bfd68e702699a0eed594268a3186`）
- **相關連結**：規劃書 `docs-and-app-split-plan-v1`（`docs/superpowers/plans/2026-12-03-docs-and-app-split.md`） ｜ 票單 `docs-and-app-split-plan-v1` ｜ 審查紀錄 待建立（`docs-and-app-split/review-p1-r1.md`）

## 1. 已做的決定
- **Browser E2E 細節搬移**：將 `README.md` 原 `### Browser E2E（B3a-1）` 段落的所有底層維運細節（證據目錄、執行期環境變數、StartHidden 與已知限制、兩層網路判定、受版控產物執行前後檢查、完整 16 列負控制環境變數表與手動前置狀態說明、純函式 selftest 說明、offline sandbox 模式 `E2E_OFFLINE_SANDBOX=1`、B3a-1 施工期歷史已知限制）完整搬移至新增的 `docs/testing/browser-e2e.md`，無資訊遺漏；`README.md` 僅保留簡潔定位、與 native GUI 驗收界線、常用指令與指向 `docs/testing/browser-e2e.md` 的連結，並同步更新環境變數表 `WORKBENCH_E2E_START_HIDDEN` 的導引連結。
- **系統架構圖**：在 `README.md`「架構」段落補入繁體中文 Mermaid `flowchart TB` 系統整體架構圖，與 `docs/architecture/diagrams/c4-container.mmd` 一致，呈現 Vue 3 UI ⇄ Go Host（`app.go`）⇄ Go Core（`appcore`／`contract`／`plan`／`gate`／`gatepolicy`／`evidence`／`escalation`）⇄ Claude／Codex CLI 與 `.workbench/` 持久層的資料流向。
- **Pre-M4／B3a-1／B3a-CI 現況校對**：依 `origin/main` 內的 `docs/architecture/pre-m4-readiness-backlog.md`（rev89）與 `.github/workflows/b3a-e2e-ci.yml` 更新 `README.md` 的 Browser E2E 與「開發藍圖 → Pre-M4 準備」敘述（B3a-1／B3a-2a／B3a-2b／A3–A5／B4／B4-F1 已完成並合併、`.github/workflows/b3a-e2e-ci.yml` 已整合為受控 label-triggered non-required workflow、CI-3a／CI-3b 尚未啟用、B3b-CI-1 暫停中），未提前宣稱任何未併入 `main` 的改動（例如 M4 實作或本機未提交工作）。

## 2. 已驗證／未驗證
- **已驗證**：
  - `(cd schemas/codex && shasum -a 256 -c SHA256SUMS)` → 通過（受測 SHA：`a563be697f9f2374b432c2104611d43648878cd8`）
  - `(cd docs/architecture && shasum -a 256 -c SHA256SUMS)` → 通過，3/3 OK（受測 SHA：`a563be697f9f2374b432c2104611d43648878cd8`）
  - `git diff --check origin/main...HEAD` → 通過，無空白／換行違規（受測 SHA：`a563be697f9f2374b432c2104611d43648878cd8`）
  - 相對路徑連結與圖片存在性檢查（Python 腳本掃描 `README.md` 與 `docs/testing/browser-e2e.md` 共 34 條相對連結與 `<img>`）→ 全部存在通過（受測 SHA：`a563be697f9f2374b432c2104611d43648878cd8`）
  - `git status --porcelain` → 為空，已推送至 `origin/feat/docs-and-app-split-p1-readme-docs`（受測 SHA：`a563be697f9f2374b432c2104611d43648878cd8`）
- **未驗證**：
  - Mermaid 圖表實際瀏覽器渲染 → 本階段為純文件重整且無瀏覽器預覽環境，僅人工核對語法（`flowchart TB`、所有含括號／斜線的節點標籤皆以雙引號包覆，與 `c4-container.mmd` 結構一致）。
  - Go／前端 build 與測試 → 本階段僅修改 `README.md` 與新增 `docs/testing/browser-e2e.md`，未動任何程式碼或凍結檔；完整 Go／前端驗證留待整合階段（4.6／4.7）。

## 3. 下一步
1. 由整合者呼叫 Codex 審查者（`codex exec -s read-only`）審查 `feat/docs-and-app-split-p1-readme-docs`（受審 SHA：`a563be697f9f2374b432c2104611d43648878cd8`），輸出審查紀錄至 `docs-and-app-split/review-p1-r1.md`。
2. 審查通過後，由整合者依草案 4.5–4.6 於整合 worktree 執行 squash 合併與整合驗證。

## 4. 環境設定（嚴禁寫入密碼或 Token）
- 本階段為純文件作業，無需 `.env`、套件安裝或相依服務；worktree 準備時間約 0 秒（整合者已預先建立 `/Users/eason/playground/project/ai-software-engineering-p1`）。

## 5. 試跑觀察（供整合者視需要轉記 `trial-log.md`）
- **沙箱與獨立 worktree 路徑**：因獨立階段 worktree（`/Users/eason/playground/project/ai-software-engineering-p1`）位於主 workspace 目錄（`/Users/eason/playground/project/ai-software-engineering`）之外，標準沙箱內執行 `git -C ../ai-software-engineering-p1 ...` 會出現 `Unable to read current working directory: Operation not permitted`，需以 `BypassSandbox: true` 執行 git 與驗證指令；檔案讀寫工具（`read_file`／`write_file`／`edit_file`）則可直接存取，無需額外調整。
