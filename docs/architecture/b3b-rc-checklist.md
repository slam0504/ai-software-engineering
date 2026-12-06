# B3b Layer 3 Release Candidate Checklist & Release Policy (`B3b-RC-1`)

> 版本：v1.1（對應 `docs/architecture/pre-m4-readiness-backlog.md` `rev78`／`rev80`／`rev89`／`rev92`、[`2026-12-07-b3b-l1-smoke.md`](../superpowers/plans/2026-12-07-b3b-l1-smoke.md) 與 `docs/collaboration/development-contract-workflow.md` §0）
> 性質：**living 政策與執行檢查清單文件**（`B3b-RC-1` 產物；依 `rev80`／`rev89` 獨立於 L1 實作，可先行定稿與維護）。
> 適用對象：執行 Release Candidate（RC）實機視覺驗收（`B3b-RC-2`）的操作者、審查者與發布決策者（owner）。

---

## 1. B3b 三層驗證架構與現行邊界

依 [`pre-m4-readiness-backlog.md`](pre-m4-readiness-backlog.md)（`rev78` 重新定位、`rev89` 更新狀態、`rev92` 同步 L1 重新起案進度），原 B3b 驗收拆分為三個獨立驗證層次（與 `B3b-CI-1` 方案內部的「兩層 driver custody 架構」為不同概念）：

| 層次 | 票號 | 定位與驗證範圍 | 明確不主張項目 | 目前狀態與授權邊界（`rev92`） |
|---|---|---|---|---|
| **L1** | `B3b-CI`（`B3b-CI-1a`／`B3b-CI-1b`／`B3b-CI-2`） | `push` 至 `main` 時執行 packaged `.app` startup／bundle smoke（無 UI 斷言）：artifact 身分與安全解壓、隔離空 workspace 啟動、`startup` audit 檢查點、bundle CLI（`claude-code`／`codex`）存在與 `--version` 比對、有界 teardown 與 `term_converged=true`／`residual=0`；（`B3b-ready` 完成後）`frontend_ready` 恰好 1 筆。 | 不主張 Vue 已掛載（`B3b-ready` 前）、主要 pane 可見、CSS 正確、畫面非空白。 | 先前 repo 外 `b3b/` 舊目錄（`source032`／`PROPOSAL-FINAL.md`，原於 T0 暫停；見 [`development-contract-workflow.md`](../collaboration/development-contract-workflow.md) §0）已清除，Owner（2026-12-07）核准改於 repo 內以 **Go 單層 direct custody** 重新起案實作（[`2026-12-07-b3b-l1-smoke.md`](../superpowers/plans/2026-12-07-b3b-l1-smoke.md)）。目前 `feat/b3b-l1-smoke`（**尚未併入 `main`，待 PR 合併**）已落地 `p1`（[`features/b3b-l1-smoke.feature`](features/b3b-l1-smoke.feature) `@B3B-L1-01`–`@B3B-L1-08`、`internal/packsmoke/` 引擎與離線 fake-only `-race` 測試）與 `p2`（`cmd/smoke-packaged-app` 薄 CLI 與 [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml) 之 `main` push／`workflow_dispatch` `b3b-l1-smoke` job，採雙重 native gate 且維持既有 4 個 PR required checks 不變）。**首次真實 GitHub Actions `main` push `b3b-l1-smoke` 實跑將於 PR 合併進 `main` 後執行驗證**；取得 current `main` SHA 真實 L1 `success` 前發布資格仍為 **`NO-GO`**。 |
| **L2** | `B3b-ready` | 前端與 binding 就緒訊號（產品票）：前端僅於 `CLIInfo()` 成功、為最新 request token 且 `ready === "true"` 時呼叫 `ReadyAck()`；後端以一般交易閘保護的 thin wrapper `ReadyAck() error` 重讀自己的 `startupSnapshot()`，於 `phaseReady && ready == true` 時以可回報錯誤的 audit helper 恰好寫入一筆 `frontend_ready`（寫入失敗不鎖定狀態可重試；成功後重複／並行呼叫採 idempotent success）。 | **不主張像素已經畫出來**，亦不取代實機 GUI 視覺檢查。 | **已於 PR #48（`b65c646`）合併至 `main`（`rev90`）**；獨立產品票，不以前置 L1 實作為條件。 |
| **L3** | `B3b-RC`（`B3b-RC-1`／`B3b-RC-2`） | **Release Candidate 真實 Mac 視覺檢查**：在實體 macOS 機器上以不可變候選 artifact 啟動，實機目視確認主視窗與雙 pane 可見且有內容、實際 UI binding 往返、bundle CLI 版本核對、隱私處理截圖與結果封存。 | 不替代 CI required checks 或後端 `-race`／Playwright fake E2E 回歸驗證。 | **`B3b-RC-1`**（本文件）已於 PR #48（`b65c646`）合併至 `main`，並於 `v1.1` 同步 L1 現況。**`B3b-RC-2`**（首次實機視覺執行與證據封存）為外部實機任務，依賴本文件與可用的實體 Mac（尚未完成，發布資格維持 **`NO-GO`**）。 |

---

## 2. Fail-Closed 發布資格政策（`rev78`／`rev85`／`rev89`／`rev92`）

Workbench App 的發布資格採 **fail-closed 雙閘門**原則，任一閘門未滿足即阻擋發布（`NO-GO`）：

1. **L1 CI 閘門（current `main` SHA）**：
   - 僅當 **current `main` SHA** 對應的 L1 run **已存在、狀態為 `completed` 且 `conclusion=success`** 時，才具備發布前置資格。
   - 缺席、尚未完成（`queued`／`in_progress`），或任何非 `success` 結果（如 `failure`、`cancelled`、`timed_out`、`skipped`）一律阻擋發布。
   - 舊 `main` SHA 的 L1 `success` 不得沿用；若失敗，必須透過新的 PR（fix-forward）修正，並由新的 current `main` SHA 重新取得 L1 `success` 才可解除阻擋。
   - **現行狀態宣告（`rev92`）**：先前 repo 外 L1 目錄（原於 T0 暫停）已清除，Owner（2026-12-07）核准改以 repo 內 **Go 單層 direct custody** 重新起案於 `feat/b3b-l1-smoke`（`p1` 核心引擎與 `p2` CLI／`main` push `b3b-l1-smoke` job 已落地，待 PR 合併進 `main` 後執行首次真實 `main` push 實跑驗收）。在未併入 `main` 並取得 current `main` SHA 的真實 L1 `success`，且尚未完成 L3 `B3b-RC-2` 實體 Mac 視覺簽核通過前，**目前仍不具備 Workbench App 版本發布資格（`NO-GO`）**。本發布政策不影響 [`ci-merge-policy.md`](ci-merge-policy.md) 所規範的一般 PR 與文件合併流程（required checks 仍為 `go`、`frontend`、`wails-build`、`checksums`）。
2. **L3 實機 RC 視覺閘門（`B3b-RC-2`）**：
   - 必須在實體 macOS 環境使用與候選版本完全相同的不可變 artifact 完成 §3 全部 6 項檢查，且無任何未解決的阻擋項。
3. **例外放行規則（Exception Policy）**：
   - 任何情況下若要繞過 L1 閘門或針對 L3 檢查失敗進行例外放行，**必須取得 owner 的明確書面同意**，並於交付／發布紀錄留下書面理由、適用範圍、Exact Head SHA、Artifact ID／Digest 與 UTC 時間戳記。口頭同意或未留存紀錄的放行一律無效。

---

## 3. L3 Release Candidate 實機檢查清單（6 項必檢）

操作者執行 `B3b-RC-2` 時，須依序完成以下 6 項檢查；任何一項未通過即判定整體為 `NO-GO`。

### Check 1 — 不可變候選 Artifact 身分核對（Immutable Candidate Artifact Identity）

- [ ] 取得目標發布版本的 exact `head SHA`（須與 `refs/heads/main` 一致）。
- [ ] 從對應的 [`ci.yml`](../../.github/workflows/ci.yml) `wails-build` workflow run 下載不可變候選 artifact `wails-app-tar`（GitHub Actions 預設會將 `sdlc-workbench.app.tgz` 封裝於外層 ZIP 檔中下載），並記錄：
  - `head SHA`（40 字元完整 commit OID）
  - GitHub Actions `workflow run ID` 與 `run attempt`
  - `artifact ID`、`artifact name`（`wails-app-tar`）與 GitHub API 回報的 `digest`（對應外層 artifact ZIP，若有）
  - 三層產物實測 SHA-256（`shasum -a 256`）：
    1. **原始下載 ZIP**（外層 artifact ZIP，例如 `wails-app-tar.zip`）的 SHA-256
    2. **解壓後 `.tgz`**（ZIP 內含之 `sdlc-workbench.app.tgz`）的 SHA-256
    3. **解壓後 App binary**（`sdlc-workbench.app/Contents/MacOS/sdlc-workbench`）的 SHA-256
- [ ] 確認**原始下載 ZIP 的 SHA-256** 與來源 run／GitHub Actions artifact API `digest` 一致（注意：`digest` 對應外層 artifact ZIP，不可拿內含 `sdlc-workbench.app.tgz` 的雜湊直接比對），再依序解壓外層 ZIP 與 `sdlc-workbench.app.tgz`；確認該 artifact 確實來自同一個 `head SHA` 的無修改產物（禁止使用本機臨時重編版本冒充候選 artifact）。
- [ ] 記錄實體測試機器的 **macOS 版本與 build 號**（`sw_vers`）、**硬體機型與架構**（`uname -m`、`sysctl -n hw.model`）、**操作者**與 **UTC 時間戳記**（`date -u +"%Y-%m-%dT%H:%M:%SZ"`）。

### Check 2 — 全新 Workspace 原生啟動與雙 Pane 視覺驗證（Fresh-Workspace Native Launch & Visual Verification）

- [ ] 建立一個全新、空白、canonical、非 symlink 的測試 workspace 目錄（例如 `mkdir -p /tmp/rc-ws-<run> && cd /tmp/rc-ws-<run> && pwd -P`；勿直接沿用含有舊 `.workbench/` 狀態的目錄）。
- [ ] 清除可能干擾 bundle 解析的開發覆寫環境變數（確認 `unset WORKBENCH_TOOLS_DIR` 及其他 dev overrides），並以明確設定 `WORKBENCH_WORKSPACE` 的方式從終端機啟動封裝後的原生 `.app` 執行檔：
  ```bash
  WORKBENCH_WORKSPACE="<canonical_fresh_workspace>" \
    "<extracted_dir>/sdlc-workbench.app/Contents/MacOS/sdlc-workbench"
  ```
- [ ] 確認畫面頂部狀態列顯示 `ws: env @ <canonical_fresh_workspace>`，**未意外退回 `$HOME`**。
  - 若該輪同時驗證 `$HOME` fallback 行為（例如由 Finder 直接雙擊啟動或未設定 `WORKBENCH_WORKSPACE` 時），須明確記錄為獨立子檢查，並確認紅色高風險警示條（`WorkspaceConfirmBanner`）顯示且於確認前阻擋 AI 寫入／發送。
- [ ] 目視確認原生視窗正常顯示，且**主視窗與兩個主要 pane 皆可見、有實際內容且非空白**（例如左側 `SessionList`／`FileTree`、中央雙 pane 對話區 `DualPane` 或對應工作區內容、右側 `GateConsole`／`EscalationInbox` 側欄與底部狀態列皆正常排版渲染，無白屏、卡死在啟動載入或版面崩潰）。

### Check 3 — 實際 Binding 往返互動與 Audit 檢查（Live Binding Round-Trip Check）

- [ ] 在 UI 中執行至少一次**真實的 binding 互動**（不經由開發者工具注入或繞過前端按鈕），例如：
  - 建立／切換一個 session 並送出互動，或切換並載入 `GateConsole`／`EscalationInbox`／`Spec`／`Plan`／`WorkspaceConfirmBanner` 確認狀態等實際觸發 Go backend binding 的操作。
- [ ] 確認後端回應正確回傳並即時反映／顯示在 UI 畫面上（含對應狀態更新、列表或訊息顯示，無未處理的錯誤提示）。
- [ ] 檢查該 workspace 對應 `stateDir`（`audit.jsonl`）的啟動與就緒稽核紀錄：
  - 確認存在 `startup` 紀錄，且 `workspace` 與本次 canonical workspace 相符、`workspace_source="env"`、`startup_error=""`、`tools_source="bundle"`、`tools_dir` 指向解壓 `.app` 內的 canonical `Contents/Resources/tools`。
  - 若受測候選版本已包含 `B3b-ready`（L2）：確認 `audit.jsonl` 中存在 `frontend_ready` 紀錄且筆數恰好為 **1**。

### Check 4 — Bundle CLI 版本與可執行性核對（Bundled CLI Verification）

依 [`tools/claude-cli/package.json`](../../tools/claude-cli/package.json)、[`tools/codex-cli/package.json`](../../tools/codex-cli/package.json)、[`scripts/check-cli.sh`](../../scripts/check-cli.sh) 與 [`scripts/bundle-clis.sh`](../../scripts/bundle-clis.sh) 的固定版本，於解壓後的 `.app/Contents/Resources/tools/` 內實測：

- [ ] 確認 `Contents/Resources/tools/claude-cli/node_modules/.bin/claude` 與 `Contents/Resources/tools/codex-cli/node_modules/.bin/codex` 皆存在、可執行，且真實路徑（`realpath`）位於 `.app/Contents/Resources/tools/` 內部（無逃出 bundle 的 symlink）。
- [ ] 執行 `--version` 檢查，確認回傳 `exit code = 0` 且版本與 repo pin 完全一致：
  - `@anthropic-ai/claude-code`：**`2.1.223`**
  - `@openai/codex`：**`0.146.1`**
- [ ] 記錄 UI 頂部或 `startup` audit 顯示的 `tools_source`（須為 `bundle`）與解析到的 `node` 路徑及版本（CI 基準為 Node 26；依 L1 規格記錄實際 `node_path` 與 `node` 版本）。

### Check 5 — 隱私處理截圖與證據封存（Evidence Archival）

- [ ] 擷取至少包含以下畫面的螢幕截圖：
  1. 原生主視窗啟動完成畫面（含頂部 `ws:` 與 `tools:` 資訊列、左欄、主區域雙 pane 與右側欄，證明非空白且雙 pane 有內容）。
  2. 執行實際 UI binding 往返互動後的畫面（證明 UI 已反映後端回應）。
  3. （若適用）高風險 `$HOME` 確認警示畫面或錯誤提示畫面。
- [ ] **隱私與機密遮罩（Privacy Redaction）**：保存前檢查所有截圖與複製出的 `audit.jsonl` 片段，遮罩個人使用者名稱、完整 `$HOME` 路徑、API key／token、帳號資訊與無關背景視窗。
- [ ] 將以下內容一併封存至 **repo 外的指定證據目錄**（禁止將含有本機路徑或截圖的暫存證據直接提交進程式碼倉庫，除非另有明確核准的 docs evidence 流程）：
  - 填妥的 Check 1–6 檢查清單結果（§4 範本）
  - 經隱私遮罩處理的截圖檔
  - `audit.jsonl` 相關紀錄摘錄（已核對且無洩漏機密）
  - 所有證據檔案的 `SHA256SUMS` 清單（`shasum -a 256`）

### Check 6 — 失敗即阻擋發布（Fail-Closed Release Gate）

- [ ] 確認以上 Check 1–5 **全部通過**且無任何未解釋的異常。
- [ ] **失敗處理規定（owner 2026-10-01 裁定）**：
  - 任一項目失敗、截圖遺漏、版本不符、雙 pane 任一空白、binding 無回應，或 L1 CI 閘門未滿足，**立即判定阻擋發布（`NO-GO`）**。
  - 禁止於同一份舊候選版本上局部覆蓋或口頭豁免；必須修正程式並透過新 PR（fix-forward）合入 `main`，於新 `head SHA` 重新建置不可變 artifact 後重跑驗證。
  - 如需例外放行，必須於 §4 簽核表中完整附上 **owner 書面同意原文／連結與理由**。

---

## 4. `B3b-RC-2` 操作者簽核範本（Copy-Ready Sign-Off Template）

> 使用方式：複製以下 Markdown 區塊至本次 RC 外部證據目錄中的 `rc-signoff.md`，逐欄據實填寫後產生 `SHA256SUMS`。未知欄位不得留白猜測，請明確標註 `UNKNOWN` 或 `N/A` 並說明原因。

```markdown
# B3b-RC-2 Release Candidate 實機視覺簽核紀錄

## 1. 候選版本與環境身分（Check 1）

| 欄位 | 填寫值 |
|---|---|
| Candidate `head SHA` | `<40-char git commit SHA>` |
| 目標分支 | `refs/heads/main` |
| L1 CI Gate（current `main` SHA L1 run） | `<run_id / status / conclusion — 若尚未整合則填 NOT_INTEGRATED (BLOCKED)>` |
| `wails-build` Workflow Run ID / Attempt | `<run_id> / attempt <n>` |
| Artifact ID / Name | `<artifact_id> / wails-app-tar` |
| Artifact API Digest（外層 ZIP） | `<sha256:... or N/A>` |
| 原始下載 ZIP SHA-256（與 API Digest 比對） | `<sha256>` |
| 解壓後 `sdlc-workbench.app.tgz` SHA-256 | `<sha256>` |
| 解壓後 App Binary（`sdlc-workbench.app/Contents/MacOS/sdlc-workbench`）SHA-256 | `<sha256>` |
| macOS 版本 (`sw_vers`) | `<ProductName ProductVersion BuildVersion>` |
| 硬體機型與架構 (`hw.model` / `uname -m`) | `<e.g. MacBookPro... / arm64 or x86_64>` |
| 操作者 (Operator) | `<name / handle>` |
| 執行 UTC 時間 (`RFC3339`) | `<YYYY-MM-DDTHH:MM:SSZ>` |

## 2. 檢查項目逐項結果（Checks 1–6）

| Check | 檢查項目 | 結果 (`PASS` / `FAIL` / `BLOCKED`) | 實測摘要與佐證檔名 |
|---|---|---|---|
| Check 1 | 不可變候選 Artifact 身分核對 | `<PASS/FAIL>` | `<原始下載 ZIP 與 API digest 比對、sdlc-workbench.app.tgz 與 App binary 雜湊及平台紀錄>` |
| Check 2 | 全新 Workspace 原生啟動與雙 Pane 視覺驗證 | `<PASS/FAIL>` | `<workspace 路徑(已去識別化)、ws: 顯示、主視窗與雙 pane 截圖檔名>` |
| Check 3 | 實際 Binding 往返互動與 Audit 檢查 | `<PASS/FAIL>` | `<執行的 UI 操作、畫面結果、startup / frontend_ready 筆數>` |
| Check 4 | Bundle CLI 版本與可執行性核對 | `<PASS/FAIL>` | `<claude=2.1.223, codex=0.146.1, node=...>` |
| Check 5 | 隱私處理截圖與證據封存 | `<PASS/FAIL>` | `<截圖清單、redaction 確認、證據 SHA256SUMS>` |
| Check 6 | Fail-Closed 發布閘門判定 | `<PASS/FAIL/BLOCKED>` | `<L1 + L3 雙閘門檢查結果>` |

## 3. Bundle CLI 與 Audit 實測紀錄（Checks 3 & 4）

- `WORKBENCH_WORKSPACE`（canonical，去識別化後）：`<path>`
- `ws:` 畫面顯示：`ws: <source> @ <path>`
- `tools_source`：`bundle`（確認位於 `.app/Contents/Resources/tools/`）
- `node_path` / `node` version：`<path> / <version>`
- `claude --version` 實測輸出：`<output>`（pin：`2.1.223`）
- `codex --version` 實測輸出：`<output>`（pin：`0.146.1`）
- `audit.jsonl` `startup` 紀錄筆數與檢查結果：`<count=1, startup_error="">`
- `audit.jsonl` `frontend_ready` 紀錄筆數（僅 `B3b-ready` 存在時適用）：`<count=1 | N/A (pre-B3b-ready)>`

## 4. 證據清單與雜湊（Check 5）

> 所有截圖與文字檔須先確認已完成隱私遮罩（無 token、個人目錄名、機密資訊），再執行 `shasum -a 256`。

| 檔案名稱 | 類型 | 隱私遮罩確認 | SHA-256 |
|---|---|---|---|
| `rc-signoff.md` | 簽核紀錄 | `YES` | `<sha256>` |
| `01-launch-dual-pane-redacted.png` | 主視窗與雙 pane 截圖 | `YES` | `<sha256>` |
| `02-live-binding-roundtrip-redacted.png` | Binding 往返互動截圖 | `YES` | `<sha256>` |
| `audit-excerpt-redacted.jsonl` | `startup`／`frontend_ready` 摘錄 | `YES` | `<sha256>` |

## 5. 最終發布判定與例外紀錄（Check 6）

- **L1 閘門結果**：`<PASS | BLOCKED (reason)>`
- **L3 實機 RC 結果**：`<PASS | FAIL (details)>`
- **最終發布判定（Final Disposition）**：`<GO | NO-GO (BLOCKED) | EXCEPTION_APPROVED>`
- **若為 `NO-GO`，阻擋原因與 fix-forward 追蹤單**：`<details>`
- **若為 `EXCEPTION_APPROVED`，Owner 書面核准紀錄（未經 owner 書面同意不得選用）**：
  - Owner：`<name>`
  - 核准 UTC 時間：`<YYYY-MM-DDTHH:MM:SSZ>`
  - 書面理由與核准原文引用：`<verbatim rationale & message/issue reference>`
```

---

## 5. 修訂記錄

- v1.0（`B3b-RC-1`）：建立 L3 Release Candidate 檢查清單與發布政策文件，涵蓋 B3b 三層架構與 `rev89` T0 暫停／授權邊界、fail-closed 發布資格政策、Checks 1–6 實機驗收步驟與可複製簽核範本。
- v1.0.1（`B3b-RC-1` r1 修正）：在 Check 1 與 §4 簽核範本明確分列外層下載 artifact ZIP（與 GitHub Actions API `digest` 比對）、解壓後 `sdlc-workbench.app.tgz` 與 `sdlc-workbench.app/Contents/MacOS/sdlc-workbench` 三層 SHA-256。
- v1.1（`rev92` 文件同步）：同步 B3b L1 現況——舊 repo 外 `b3b/` 目錄已清除，Owner（2026-12-07）核准改於 repo 內以 Go 單層 direct custody 重新起案於 `feat/b3b-l1-smoke`（待 PR 合併進 `main` 後執行首次真實 `main` push `b3b-l1-smoke` 實跑驗收），並同步 `B3b-ready`／`B3b-RC-1` 已由 PR #48 合併狀態；在取得 current `main` SHA 真實 L1 `success` 與 L3 `B3b-RC-2` 通過前仍維持 `NO-GO`。§3 Checks 1–6 與 §4 簽核範本維持不變。
