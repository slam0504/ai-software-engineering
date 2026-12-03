# git-branch-workflow 試跑紀錄

- **2026-12-03｜整合者｜4.1 規劃與整合 worktree 建立**：主 checkout（`/Users/eason/playground/project/ai-software-engineering`）的 `main` 工作樹上已有約 100 檔尚未提交的 `rev90` 開發改動。依使用者指示保留主工作樹不動，改以 `git worktree add -b feat/docs-and-app-split ../ai-software-engineering-integ origin/main` 建立獨立整合 worktree，不直接於主 checkout 執行 `git switch -c`。後續 4.7 合併回 `main` 時亦須注意主 checkout 的 dirty 狀態。
- **2026-12-04｜階段執行者（p1 轉記）｜4.3 階段開發**：獨立 worktree（`../ai-software-engineering-p1`）位於主 workspace 之外，標準沙箱內執行 `git -C` 會因目錄存取受限報 `Operation not permitted`，改由 `BypassSandbox: true` 執行 git 與驗證指令；`read_file`/`write_file`/`edit_file` 可直接存取。p1 為純文件階段，worktree 準備時間 ~0 秒。
- **2026-12-04｜審查者（Codex p1 r1 轉記）｜4.4 審查**：`-s read-only` 沙箱內 git 偶發 `/tmp/xcrun_db-*` 快取寫入警告但不影響結果；Python here-doc 受唯讀沙箱限制改用 `python3 -B -c`；Mermaid 語法解析需借用既有 `jsdom` 補 DOM 環境。
- **2026-12-04｜階段執行者（p2 轉記）｜4.3 階段開發**：獨立 worktree（`../ai-software-engineering-p2`）準備 `frontend/dist`（`npm ci` 7s + `npm run build` 4.91s）總計約 15 秒；同 p1，在主工作區外的 worktree 執行 shell 需 `BypassSandbox: true`。
- **2026-12-04｜審查者（Codex p2 r1 轉記）｜4.4 審查**：`-s read-only` 沙箱內執行 `go build`/`go vet`/`go test` 因無法建立 Go 暫存工作目錄遭拒絕，依 skill 第 5 節列為未驗證項目（已以記憶體內詞法比對驗證 402 個頂層宣告、註解與 40 個 import 完全一致，實測編譯與 race test 由整合者於 4.6 獨立執行驗證）。
- **2026-12-04｜階段執行者（m4 p1 轉記）｜4.3 階段開發**：`../ai-software-engineering-m4-p1` 環境準備（`npm --prefix frontend ci`）耗時 2.73s（310 packages）；在獨立階段 worktree 執行 git/npm/go 須用 `BypassSandbox: true`。
- **2026-12-04｜審查者（Codex m4 p1 r1／r2 轉記）｜4.4 審查**：r1 審查成功抓出 `auditErr()` `Sync()` 失敗未回滾的 P1 契約缺口與 RC 清單 ZIP/`.tgz`/binary 雜湊區分的 P2 問題，經新派 `flash` subagent 修正後 r2 通過；唯讀沙箱仍會阻擋 Vite `.vite-temp` 與 Go build 暫存目錄，完整測試由整合者於 4.6 獨立執行補齊。
- **2026-12-04｜階段執行者（m4 p2 轉記）｜4.3 階段開發**：`../ai-software-engineering-m4-p2` 環境準備（`npm --prefix frontend ci`）耗時 4.87s；提取 57 檔 C1a–C1c 並剝離軌道 D，全套 vitest（50 檔）與 Go `-race`（24 套件）一次全綠。
- **2026-12-04｜審查者（Codex m4 p2 r1／r2 轉記）｜4.4 審查**：r1 抓出 `impl_evidence.go` 允許指向原工作樹絕對路徑繞過 detached worktree 隔離的 P1 漏洞，以及 `TaskRunWorkspace.vue` 多計畫環境誤送第一筆 Gate 2 ID 的 P2 缺陷（並於記憶體掛載 Vue 元件實測重現），經新派 `flash` subagent 修正並補齊回歸測試後 r2 通過。
- **2026-12-04｜階段執行者（m4 p3 轉記）｜4.3 階段開發**：`../ai-software-engineering-m4-p3` 環境準備（`npm --prefix frontend ci`）耗時 5.65s；`playwright.sc4.config.ts` 的 `webServer` 使用 `vite preview`，須先執行 `npm --prefix frontend run build`。
- **2026-12-04｜審查者（Codex m4 p3 r1–r3 轉記）｜4.4 審查**：r1 抓出 SC4 未實際走過 Plan 編輯／提交與未斷言 `G2-SC4` 風險決議兩項 P2，r2 進一步抓出 Plan 引用 scenario 名稱而非 `@SC4` tag 的契約不一致，經兩輪 `flash` subagent 精準補強後 r3 通過；唯讀沙箱阻擋 Vitest／Playwright 快取寫入，完整動態測試與 SC4 Playwright 由整合者於 4.6／4.7 獨立重跑補齊。
