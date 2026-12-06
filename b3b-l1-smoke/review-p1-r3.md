本輪需修正：r2 #1 尚未徹底解決，證據檔仍可能記錄逾時的 PASS，且證據 I/O 尚未全部受絕對期限約束。其餘四項經靜態核對已有對應修正；本輪未能重跑 Go 測試。

- 階段：`b3b-l1-smoke-p1`，第 3 輪。
- 基準 SHA：`a38f9d4b986d36a9c04d395b261c49b4165cb608`
- 受審 SHA：`879f62a4315fee31e9e80e14ef225b14ff2a8327`
- 審查依據：git-branch-workflow 草案 §4.4、指定規劃書、backlog L1-1～L1-7、r2 審查紀錄及交接紀錄。
- 本機 HEAD 等於受審 SHA，merge-base 等於基準 SHA；審查前後工作樹乾淨。未修改檔案或執行 git 寫入。

**問題清單**

1. **[P1，r2 #1 未結案] 回傳 FAIL 時，`result.json` 仍可能保留或稍後寫出 PASS。**

   [runner.go:949](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:949) 在寫入前已將 `res` 序列化成 bytes；正常步驟全部成功時，內容為 `overall=PASS`、`exit_code=0`。[runner.go:987](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:987) 遇到取消只停止等待，背景寫入仍持有這份 PASS bytes。[runner.go:839](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:839) 隨後僅修改記憶體中的結果，沒有使已寫出或仍在寫入的 PASS 證據失效。

   兩條反例路徑均可由程式碼直接追蹤：

   - `result.json` 寫入阻塞，deadline 到達後函式回傳 FAIL；阻塞解除後，背景 writer 繼續寫出原先的 PASS。
   - PASS 檔案寫完後立即取消 context，函式回傳 FAIL，但磁碟檔案仍為 PASS。

   現有 [runner_test.go:547](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner_test.go:547) 與 [runner_test.go:581](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner_test.go:581) 已建立這兩種時序，卻只檢查回傳物件，沒有檢查最終檔案內容或背景 writer 是否停止。本輪為靜態判定，未動態重現。

   須確保逾時結果不會留下可被採信的 PASS 證據，並加入「解除阻塞、等待 writer 結束後，再讀取磁碟結果」的回歸斷言。

2. **[P1，r2 #1 未結案] 證據 I/O 只限制部分等待，沒有完整限制實際操作與生命週期。**

   [runner.go:974](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:974) 啟動的 writer 沒有接收 context；逾時返回後，不會取消或等待它結束。因此 `Lstat/OpenFile/Write/Sync/Close` 仍可在期限後繼續執行，持續阻塞時也會留下 goroutine 與開啟的檔案。

   此外，[runner.go:890](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:890) 與 [runner.go:943](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:943) 的 `os.MkdirAll` 仍在呼叫端同步執行。若目錄建立或 metadata 操作阻塞，前後的 `ctx.Err()` 無法中止等待，整個 finalize 仍可能突破絕對期限。

   新增慢速寫入測試只攔截 `writeFileSyncedFn`，沒有涵蓋目錄操作，也沒有確認返回後 I/O 已停止；80ms deadline 另允許等待至 500ms，不能單憑此斷言證明嚴格期限成立。

   須涵蓋整段證據 I/O 的有界執行及收斂責任，補上目錄操作阻塞與返回後仍有寫入的反例。

**r2 五項核對**

下表「已修正」限於本輪原始碼及測試設計核對，不代表本輪成功重跑測試。

| r2 項目 | 判定 | 核對結果 |
|---|---|---|
| #1 證據寫入期限、逾時不得 PASS | 未結案 | 記憶體回傳結果已增加取消檢查，但磁碟結果與實際 I/O 生命週期仍有上述兩項問題 |
| #2 Probe 父 context 取消後回收 | 靜態核對已修正 | 取消後等待 `p.Done()`、`Wait()` 與 stdout reader，並傳遞清理／Terminate 錯誤；新增忽略 TERM、含孫行程的取消測試 |
| #3 leader 退出與 group cleanup 區分 | 靜態核對已修正 | `LeaderExited()` 使用 atomic 唯讀觀測；identity、audit、post-audit 及 teardown 前均檢查，另有延遲 Done 的回歸測試 |
| #4 node 清理／custody 失敗 | 靜態核對已修正 | 錯誤向上傳至 `VerifyBundledCLIs` 與 runner；新增 cleanup incomplete、timeout 與 overall FAIL 測試 |
| #5 完整 gzip 串流驗證 | 靜態核對已修正 | tar EOF 後沿用同一 context／大小限制讀至 gzip EOF，檢查 trailer，並拒絕剩餘 bytes／第二個 member；四類指定反例均有測試 |

本輪除證據輸出外，未發現其他可具體列出的新增阻擋問題；因未完成動態驗證，不宣稱不存在其他競態或死結。

**範圍與 BDD/TDD**

- 基準至受審 SHA 共變更 14 個檔案，集中於 `internal/packsmoke`、BDD feature／bindings，以及 `internal/proc` 的觀測方法與測試。未修改既有產品流程或 `ci.yml`，未見移入 p2／p3 工作。
- 已核對 L1-1～L1-7 的核心路徑；L1-5 的證據與期限要求仍未滿足。
- 八個 BDD scenario ID 與對應測試均存在；對應完整不代表反例斷言充分。
- commit 紀錄及交接摘要不足以獨立證明 TDD「先失敗、後通過」歷程；本輪未取得該歷程的原始輸出。

**驗證結果**

| 檢查 | 本輪結果 |
|---|---|
| Go 1.27.4 `gofmt -l .` | 通過，無輸出 |
| Go 1.26.5 `gofmt -l .` | 通過，無輸出 |
| 指定基準／受審 SHA 的 `git diff --check` | 通過 |
| `check-bdd-trace.mjs` | 通過：9 features、79/79 active scenarios、172 mappings |
| `check-bdd-trace.selftest.mjs` | 3 passed、5 failed；五項均因 `mkdtemp` 被唯讀環境拒絕 |
| `go test -race ./internal/proc/... ./internal/packsmoke/... -count=1` | 未執行至測試：建立 Go work directory 遭拒絕 |
| `go build ./...`、`go vet ./...` | 未執行完成：建立 Go work directory 遭拒絕 |

交接紀錄宣稱受審 SHA 的上述 Go 檢查及八項 BDD selftest 通過；本輪未取得完整原始輸出，也未成功重跑，僅列為交接證據。

依 [git-branch-workflow SKILL.md](/Users/eason/playground/workflow/git-branch-workflow/skill/SKILL.md) 的「需要跑測試但被唯讀限制擋下時，列為未驗證項目並說明原因」，本輪未提升權限。

**未驗證項目**

- 上述問題的動態反例，以及新增 Go 測試的執行結果。
- race detector 下的程序回收、reader 收斂與證據寫入行為。
- 真實 native `.app`、GitHub artifact API／下載及 macOS CI；屬後續階段。
- 全 repo race tests、frontend tests 與整合 Gate 1。
- 視窗、pane、CSS、像素渲染及使用者驗收；不屬本輪主張範圍。

**試跑觀察**

- 交接紀錄仍標示最新 SHA「未 push」；尚未符合 skill 的階段交付條件，本輪結論綁定本機指定 SHA。
- Git 出現 xcrun 暫存快取寫入警告，但 SHA、merge-base、diff 與 status 查詢均取得結果。
- 唯讀環境下無法建立測試工作目錄；未進行額外環境安裝或準備。

審查結論：需修正