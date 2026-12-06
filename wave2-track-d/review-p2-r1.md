wave2-track-d-p2 第 1 輪審查發現兩項需修正問題，均涉及雜湊鏈寫入邊界。

- 基準 SHA：`6efa3171d79992db3ef3bbb2cc9bdf358200c20f`
- 受審 SHA：`05275669a935ebd9d73602efa15c40fc9c0ac248`
- 交接紀錄：[handoff-p2.md](/Users/eason/playground/project/ai-software-engineering-records/wave2-track-d/handoff-p2.md)
- 依據：`git-branch-workflow` 草案 4.4，唯讀審查。
- 本機 HEAD 等於受審 SHA；merge-base 等於基準 SHA；審查前後工作樹乾淨。未修改檔案或執行 git 寫入。

**問題清單**

1. **[P2] 續寫初始化接受沒有結尾換行的紀錄，下一筆追加會破壞日誌。**  
   位置：[chain.go:377](/Users/eason/playground/project/ai-software-engineering-wave2-s2/internal/audit/chain.go:377)、[chain.go:600](/Users/eason/playground/project/ai-software-engineering-wave2-s2/internal/audit/chain.go:600)、[chain.go:725](/Users/eason/playground/project/ai-software-engineering-wave2-s2/internal/audit/chain.go:725)。

   `verifyReader` 接受 EOF 前完整但沒有 `\n` 的 JSON 物件，`ResumeChainFromReader` 因而回傳可續寫的 writer；追加函式只在新紀錄尾端加換行。

   例如既有檔案內容是 `{"kind":"legacy"}`，且沒有結尾換行，啟動驗證會成功；下一筆追加後會形成 `{"kind":"legacy"}{...}\n`。寫入回報成功、sequence 前進，但後續驗證會因同一行包含兩個 JSON 物件而失敗。既有 chained 尾行缺少換行也有相同問題。

   續寫初始化應拒絕此檔案狀態，或明確、安全地處理分隔符號。需補上 legacy 與 chained 尾行缺少換行的續寫測試，確認不會在成功寫入後產生無法驗證的日誌。

2. **[P2] `auditWriter` 吞掉 `AppendJSON` 的 I/O 錯誤，繼續追加 fallback 紀錄。**  
   位置：[app.go:1108](/Users/eason/playground/project/ai-software-engineering-wave2-s2/app.go:1108)。

   `AppendJSON` 的任何錯誤都會進入 `AppendEventAt(..., "cli-stream", ...)`，沒有區分輸入驗證錯誤與底層寫入錯誤。

   若第一次寫入已留下部分資料才失敗，fallback 會接在破損片段後面；若第二次寫入成功，函式甚至回傳 `(len(p), nil)` 並推進鏈狀態，掩蓋前一次失敗。即使第一次完全沒有寫入，fallback 成功也會把原本結構化事件改成 `cli-stream`，使原始欄位移入 `data.raw`。

   應在寫入前判定是否需要 fallback；一旦底層寫入失敗，就應回傳錯誤，並確保部分寫入不會被後續追加掩蓋。需補上第一次 partial write、第二次可成功的測試，驗證不會誤報成功或繼續破壞鏈。

以上兩項由程式路徑確認；本輪未能執行 Go 反例測試。

**指定重點核對**

- **B3b-ready rollback：靜態核對符合。** `hookAuditErrWrite`、`hookAuditErrSync` 均保留；寫入／Sync 失敗仍執行 Truncate＋Seek，rollback 錯誤透過 `errors.Join` 回傳。包括 rollback 本身失敗的路徑，writer 都回傳錯誤，因此 `ChainWriter.AppendJSON` 不會推進 sequence 或 tip hash。新增測試涵蓋成功 rollback 後重試，但沒有涵蓋 Truncate／Seek 本身失敗。
- **啟動驗證失敗：靜態核對符合 fail-closed（異常時預設拒絕）。** `openStateWriters` 關閉剛開啟的 audit handle、記錄 startup blocker 並回傳 false；不發布 ready writer，也不開啟後續 registry／event sink／manager。問題 1 則是目前未被判為失敗的檔案邊界。
- **雜湊鏈與 checkpoint：** 已核對序號、前一筆雜湊、內容雜湊、重複 key 拒絕、legacy 前綴、啟鏈後未受保護紀錄拒絕、精確 checkpoint 與歷史 anchor 比對。除問題 1 外，本輪未發現其他阻擋問題。無外部 checkpoint 的尾端截斷、整鏈重算與 legacy 前綴未受保護，文件均有揭露。
- **前端 binding：** Go DTO、Wails JS／宣告、generated model、前端 interface、adapter 與 mock 名稱及欄位一致；兩項型別檢查通過。
- **範圍：** 19 個變更檔案均在 p2 允許清單內；diff 未帶入 D3／D4 實作，也未修改 backlog。

**本輪驗證結果**

| 檢查 | 結果 |
|---|---|
| `gofmt -l .` | 通過，無輸出 |
| `git diff --check <基準 SHA> <受審 SHA>` | 通過，exit 0 |
| `npm --prefix frontend run typecheck:e2e` | 通過 |
| `frontend/node_modules/.bin/vue-tsc --noEmit -p frontend/tsconfig.json` | 通過 |
| `node .github/scripts/check-bdd-trace.mjs` | 通過：8 features、71/71 active scenarios、162 mappings |
| `go test -race ./internal/audit/... -count=1` | 未能執行；Go 建立工作目錄時被唯讀限制拒絕 |

**未驗證項目**

本輪未執行 Go build／vet、其餘 Go 測試、前端 Vitest／Vite build、真實瀏覽器 E2E 或 Wails 打包。編譯與測試所需的寫入受唯讀環境限制，因此未繼續執行會產生檔案的流程。

交接紀錄宣稱上述多項檢查已通過，並稱全量 Go 測試所測 tree 與受審 commit 一致；本輪僅讀取該紀錄，未取得原始輸出獨立重驗，也不將其視為本輪測試結果。Owner 宣稱邊界檢核表仍未勾選，亦不視為已取得使用者驗收。

**試跑觀察**

Go 測試在執行測試案例前即遭環境阻擋。Git 唯讀指令反覆出現無法建立 `/tmp/xcrun_db-*` 快取的訊息，但 SHA、diff 與狀態查詢仍完成，`diff --check` 回傳 0。本輪未繞過限制、未建立測試環境或暫存檔；環境準備時間不適用。

審查結論：需修正