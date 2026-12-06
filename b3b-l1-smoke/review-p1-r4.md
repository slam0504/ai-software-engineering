本輪仍需修正：原子發布與取消檢查已補上，但 r3 的兩項 P1 尚未徹底結案。取消與 `Rename` 之間仍存在稍後發布 PASS 的時序；證據 I/O 的實際操作、失效處理與背景工作也未完整受絕對期限及生命週期管理約束。

- 階段：`b3b-l1-smoke-p1`，第 4 輪。
- 基準 SHA：`a38f9d4b986d36a9c04d395b261c49b4165cb608`
- 受審 SHA：`2c7e2d55f1ea28d771a6cfce025f8a2eac65f395`
- 審查依據：`git-branch-workflow` 草案 §4.4、指定規劃書、backlog L1-1～L1-7、r3 審查紀錄與交接紀錄。
- 本機 HEAD 等於受審 SHA，merge-base 等於基準 SHA；審查前後工作樹乾淨。未修改檔案或執行 git 寫入。

**問題清單**

1. **[P1，r3 #1 未結案] 取消與發布沒有同步，回傳 FAIL 後仍可能發布 PASS；刪除失敗也可能留下 PASS。**

   [runner.go:1226](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:1226) 的取消檢查與後面的 `os.Rename` 是兩個獨立動作；[runner.go:1032](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:1032) 的取消分支則直接返回，沒有等待或撤銷已進入發布階段的 writer。

   可由程式碼追蹤下列時序：

   - writer 通過最後一次 `ctx.Err()` 檢查，尚未完成 `Rename`。
   - context 取消；呼叫端停止等待，執行 `invalidateResultJSON`。此時正式檔案尚不存在，因此失效處理成功返回。
   - `finalizeResult` 回傳 FAIL。
   - writer 隨後完成 `Rename`，將原先序列化的 PASS 發布成 `result.json`。
   - writer 必須再執行取消檢查及刪除，才能讓這份 PASS 失效。

   因此，即使最終刪除成功，仍可能在回傳 FAIL 後短暫出現可讀取的 PASS；若後續刪除失敗，PASS 會持續存在。[runner.go:1239](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:1239) 與 [runner.go:837](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:837) 都忽略失效處理錯誤。

   現有 `before_rename` 測試把阻塞點放在最後一次取消檢查之前；解除阻塞後自然會被該檢查擋下，沒有涵蓋上述時序。Rename 後取消測試也只在 writer 結束後讀取磁碟，沒有驗證「回傳 FAIL 後不得再次出現 PASS」。

   須讓取消、發布與失效具有一致的完成順序，確保返回 FAIL 時沒有仍可發布 PASS 的工作；補上跨越最後一次檢查／Rename 的反例，以及失效操作失敗的處理與測試。此項為靜態判定，本輪未動態重現。

2. **[P1，r3 #2 未結案] context 只限制呼叫端等待，尚未完整限制實際 I/O；新增失效操作也可能突破期限。**

   [runner.go:1047](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:1047) 雖接收 context，實際仍呼叫不接收 context 的 `os.MkdirAll`。同樣地，`OpenFile`、`Write`、`Sync`、`Close`、`Rename` 執行期間的阻塞，不能由前後的 `ctx.Err()` 檢查中止。

   `runEvidenceIOCtx` 在取消後只呼叫 `ioCancel()` 並返回；底層操作若持續阻塞，goroutine、檔案與暫存檔仍可能持續存在。`evidenceIOWG.Wait()` 僅出現在測試，正式路徑沒有等待或其他收斂責任。阻塞中的 `MkdirAll` 也可能在返回後繼續建立目錄。

   此外，[runner.go:864](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:864) 在 context 已取消時，同步呼叫 `invalidateResultJSON`；其 [runner.go:881](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:881) 的 `Lstat`／`Remove` 沒有 context 或等待上限。若失效操作阻塞，`finalizeResult` 本身仍會超過絕對期限，抵銷前面限制等待時間的效果。

   新測試是在 `finalizeResult` 返回後，由測試主動解除阻塞，再等待 writer 結束。這證明阻塞解除後會檢查取消，不能證明正式執行的 I/O 已在期限內停止或完成收斂。

   須涵蓋實際阻塞操作及失效／清理路徑，明確管理返回後的工作；測試應包含失效操作阻塞，以及無外部解除阻塞時的生命週期責任。此項亦為靜態判定。

**修正核對、範圍與 BDD/TDD**

- 同目錄唯一暫存檔、`O_EXCL`／`O_NOFOLLOW`、分塊寫入、Sync／Close 後 Rename，以及多處取消檢查均已加入。
- 在阻塞發生於最後一次取消檢查之前、或 Rename 後取消且刪除成功的路徑，已有對應防護與磁碟斷言；上述兩項問題使其仍不足以滿足完整要求。
- r3 受審 SHA 至本輪只修改 `runner.go` 與 `runner_test.go`；基準至本輪共變更 14 個檔案。未見移入 p2 CLI／CI 或 p3 文件同步工作。
- 本輪未發現其他可具體列出的新增阻擋問題；前輪其餘修正未被本輪差異改動。L1-5 的期限與證據一致性要求仍未滿足。
- 八個 BDD scenario ID 與測試對應仍存在；對應完整不代表反例涵蓋充分。
- 未取得 TDD「先失敗、後通過」的原始執行輸出，無法獨立確認該歷程。

**驗證結果**

| 檢查 | 本輪結果 |
|---|---|
| Go 1.27.4 `gofmt -l .` | 通過，exit 0，無輸出 |
| Go 1.26.5 `gofmt -l .` | 通過，exit 0，無輸出 |
| 指定基準至受審 SHA 的 `git diff --check` | 通過 |
| `check-bdd-trace.mjs` | 通過：9 features、79/79 active scenarios、172 mappings |
| `check-bdd-trace.selftest.mjs` | 3 passed、5 failed；五項均因 `mkdtemp` 遭唯讀環境拒絕 |
| `go test -race ./internal/proc/... ./internal/packsmoke/... -count=1` | 未進入測試：建立 Go work directory 遭拒絕 |
| `go build ./...`、`go vet ./...` | 均未完成：建立 Go work directory 遭拒絕 |

交接紀錄記載受審 SHA 的 Go 檢查、race tests 與八項 BDD selftest 通過；本輪僅將其視為交接證據，未獨立重跑成功。

依使用者指定的 [SKILL.md](/Users/eason/playground/workflow/git-branch-workflow/skill/SKILL.md)：「需要跑測試但被唯讀限制擋下時，列為未驗證項目並說明原因。」本輪保留唯讀範圍，未提升權限。

**未驗證項目**

- 上述兩項問題的動態反例及新增 Go 回歸測試結果。
- race detector 下的取消／發布競態、I/O 與程序回收。
- 真實 native `.app`、GitHub artifact API／下載及 macOS CI。
- 全 repo race tests、frontend tests、整合 Gate 1 與使用者驗收。
- 視窗、pane、CSS 與像素渲染不屬本輪主張範圍。

**試跑觀察**

- 交接紀錄仍標示受審 SHA「未 push」；尚未符合 skill 的階段交付條件，本輪結論綁定指定本機 SHA。
- Git 出現 xcrun 暫存快取寫入警告，但 SHA、merge-base、diff 與 status 查詢均取得結果。
- 未安裝工具或進行寫入式環境準備；唯讀限制導致的驗證缺口如上。

審查結論：需修正