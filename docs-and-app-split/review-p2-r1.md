docs-and-app-split-p2 第 1 輪審查完成，未發現需要修正的問題；build、vet 與 race test 受唯讀限制，未能由本次審查重跑。

- 基準 SHA：`bc05596da0f6bfd68e702699a0eed594268a3186`
- 受審 SHA：`ab8cd63190da7303ac24bdb076f0adfbea223566`
- 依據：工作流草案 v0.9.1 第 4.4 節、`docs-and-app-split-plan-v1` 規劃書及指定的 `handoff-p2.md`。
- 版本核對：HEAD、本機遠端追蹤階段分支均等於受審 SHA；基準為受審版本的祖先，工作樹乾淨。

**審查結論與問題清單**

無需修正項目。

1. 變更限於 `app.go`、新增的 13 個 `app_*.go` 與 `docs/architecture/internals.md`，符合 p2 範圍；既有測試及 `frontend/wailsjs/**` 均未修改。
2. 以記憶體內的詞法比對檢查搬移前後程式碼：402 個非 import 頂層宣告的 token 內容全部一致，涵蓋函式內容、簽章、型別、常數、變數及錯誤字串；註解內容與數量一致，40 個 import 的聯集與別名一致。此為靜態比對，並非 Go AST 或編譯驗證。
3. 全部維持 `package main`。檢視套件變數初始化內容，未發現拆檔後初始化順序改變造成的相依問題。
4. `app.go` 從 9,371 行縮至 1,028 行，最大檔案為 `app_codex.go` 的 1,291 行。額外拆出生命週期與 session 還原檔案，符合規劃允許的內聚性調整。
5. 架構文件已同步列出拆分職責。既有 binding 結構測試的掃描器會讀取全部非測試 Go 檔，未因拆檔而排除新增檔案（`main_singleinstance_test.go:1330`）。

**驗證結果**

本次實際執行通過：

- `test -f frontend/dist/index.html`
- `test -z "$(gofmt -l .)"`
- `schemas/codex` 的 SHA-256 檢查
- `docs/architecture` 的 SHA-256 檢查
- 指定基準至受審 SHA 的 `git diff --check`

以下指令均已嘗試，但在建立 Go 工作目錄時遭沙盒拒絕，尚未進入編譯或測試：

- `go build ./...`
- `go vet ./...`
- `go test -race ./... -count=1`

交接紀錄回報上述三項在相同受審 SHA 通過；本次僅確認該紀錄內容，未獨立重現結果。

**未驗證項目**

- 編譯、vet、race test：受唯讀沙盒限制。
- Wails binding 重新產生及原生 GUI 操作：本次未執行；靜態比對未發現方法簽章變更。
- 與 p1 合併後的整合驗證：尚待整合者依 4.6／4.7 執行。
- 遠端即時分支狀態：未 fetch；本次核對的是本機遠端追蹤參照。

**試跑觀察**

- 本次未安裝套件或準備 worktree，無新增環境準備時間可回報；交接紀錄所載約 15 秒未重新量測。
- 唯讀環境亦阻擋 shell here-document 的暫存檔，已改以 `python3 -B -c` 在記憶體內完成比對。
- Git 顯示無法建立 `/tmp/xcrun_db-*` 快取的警告，但本次讀取與差異檢查仍成功回傳。
- 全程未修改 repo 檔案，未執行任何 git 寫入；未發現需調整草案的衝突。

審查結論：通過