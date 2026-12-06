本輪需修正：r1 的 10 項問題均已有對應修改，但 #2、#3、#6 尚未徹底處理，另發現程序存活與 node probe 清理狀態的漏判。

- 階段：`b3b-l1-smoke-p1`，第 2 輪
- 基準 SHA：`a38f9d4b986d36a9c04d395b261c49b4165cb608`
- 受審 SHA：`3121080381a1e244468f20da2e686316d630661c`
- 審查依據：git-branch-workflow 草案 §4.4、指定規劃書、backlog L1-1～L1-7、r1 審查紀錄與交接紀錄。
- 本機 HEAD 與受審 SHA 相同，merge-base 等於基準 SHA；審查前後工作樹乾淨。未修改檔案或執行 git 寫入。
- 以下問題均由原始碼與直接相依實作追蹤得出；反例未在本輪動態重現。

**問題清單**

1. **[P1，r1 #3 未結案] 證據寫入仍可突破絕對期限，甚至逾時後回傳 PASS。**  
   [runner.go:824](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:824) 的 `writeFileSynced` 沒有 context，`Write`、`Sync` 與 `Close` 都是同步等待；`O_NONBLOCK` 不會讓 regular-file I/O 具有完成期限。[runner.go:738](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:738) 更在 context 已過期時仍無條件寫 `result.json`，且成功返回後沒有重查期限。若最後一次寫入或 Sync 跨過 deadline，先前計算的 PASS 仍會返回。  
   新增測試只驗證「進入 finalize 前 context 已取消」，沒有涵蓋寫入途中逾時。須補慢速／阻塞 I/O 的可控制反例，驗證整個 finalize 有界，且逾時不得 PASS。

2. **[P1，r1 #2 部分修正] Probe 在父 context 取消時直接返回，沒有完成回收。**  
   [cli_probe.go:341](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/cli_probe.go:341) 的取消分支呼叫 `p.Terminate()` 後立即返回；依已讀的 `internal/proc` 實作，Terminate 只送 TERM 並排程後續 KILL，不會等待退出與清理完成。此路徑也沒有等待 stdout reader 結束，或把尚未回收的 probe 交給 runner 的共同 teardown。  
   反例是 probe 忽略 TERM，啟動後提早取消父 context：呼叫端可先返回，probe 與清理 goroutine 仍在執行。新增測試涵蓋固定 deadline 與預算不足拒絕啟動，沒有涵蓋這條取消路徑。須驗證取消後的程序回收、群組殘留及 reader 收斂。

3. **[P1，新增] 「清理尚未完成」被當成 App 仍存活。**  
   [runner.go:552](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:552) 與 audit observation 都以 `p.Done()` 判斷提早退出。但 [proc.go:355](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/proc/proc.go:355) 顯示，leader 已經退出後，仍須完成 group cleanup 與 stderr reader 等待，才會關閉 Done。  
   因此，App 寫完合法 checkpoint 後崩潰，只要清理延遲跨過剩餘觀察時間，identity／post-audit window 就可能被判為通過；後續 teardown 若成功收斂，也沒有依「App 在 teardown 前已退出」拒絕 PASS。須區分 leader 存活與清理完成，補上「leader 已退出、清理仍在進行」的確定性回歸測試。

4. **[P1，新增] node probe 的清理失敗只被記成版本文字，整體仍可能通過。**  
   [cli_probe.go:180](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/cli_probe.go:180) 將 `CleanupIncomplete` 轉成 `"error: ..."` 字串；[cli_probe.go:111](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/cli_probe.go:111) 接著繼續驗證 Claude／Codex，沒有向上傳遞清理失敗。兩個 CLI 與 App 成功時，仍可得到 PASS。  
   「node 不要求精確 pin」不能免除 runner 自己啟動之程序的清理責任。須將 node 的 custody／清理失敗與版本觀測結果分開處理，並加入 node probe 清理失敗不得 PASS 的測試。

5. **[P2，r1 #6 部分修正] tar EOF 後仍未驗證完整 gzip 串流。**  
   [archive.go:374](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/archive.go:374) 遇到 `tar.Next()==io.EOF` 就結束並回傳成功。新增 `limitErrorReader` 修正了原先的上限邊界反例，但 tar 的兩個零區塊即可產生 EOF，不代表 gzip 已讀完。  
   已核對本機 Go 標準函式庫：gzip 必須讀到自身 EOF 才完成 checksum 驗證，`Close()` 不會代做。因此合法 tar 後追加的 gzip member／超限尾端，或尚未被讀取的損壞 trailer，仍可能未經驗證就被接受。須在 tar 結束後以同一期限及大小上限驗證剩餘串流，補上損壞 trailer、截斷及追加 member 的反例。

**r1 全部 10 項核對**

下表「已修正」指本輪靜態核對結果；不代表本輪成功重跑 Go 測試。

| r1 項目 | 本輪判定 | 修正與回歸測試核對 |
|---|---|---|
| P1 #1 未鏈結 checkpoint | 已修正 | 強制所有紀錄均為 chained；有 pure-legacy、legacy-prefix、tampered chain 測試，runner 也實際使用 `corrupt_chain` 情境 |
| P1 #2 Probe 完成期限 | 部分修正 | 已預扣 TERM 與 cleanup 預算、限制 stdout；父 context 取消後回收仍缺漏，見問題 2 |
| P1 #3 Audit／證據 I/O 阻塞 | 部分修正 | 有 regular-file、FIFO／symlink 拒絕、大小限制與 stdout 上限測試；證據寫入期限仍缺漏，見問題 1 |
| P1 #4 Native gate 太晚 | 已修正 | gate 移至所有 probe 前；四種阻擋組合均檢查 CLI 副作用 marker 未建立 |
| P1 #5 Dangling symlink 逃逸 | 已修正 | 改為逐段解析；包含原始 `a -> .`、`b -> a/a/../../outside` 反例及 cycle 測試 |
| P1 #6 上限 EOF 誤判 | 部分修正 | 原始 1023-byte 邊界反例已補；完整 gzip 串流尚未驗證，見問題 5 |
| P2 #7 ZIP provenance 缺漏 | 已修正 | ZIP 強制 actual／expected 身分欄位非空並精確比較；有缺漏與不符測試 |
| P2 #8 ExtraChildEnv 覆寫 | 已修正 | 拒絕所有受保護名稱，並在尾端固定清除值；有衝突測試 |
| P2 #9 Audit 證據消失 | 已修正 | 保存同一份已驗證 bytes；有 TERM 刪除來源後仍驗證保存證據，以及證據寫入失敗測試 |
| P2 #10 精確欄位／版本 | 已修正 | startup_error 精確比較；有兩類 checkpoint 空白字串、四段版本及多行版本輸出反例 |

BDD 八個 scenario ID 與 mappings 均存在。不過，對應完整不等於上述取消、I/O、存活與清理失敗反例已覆蓋。現有 commit 與交接摘要也不足以獨立證明 TDD 的先失敗、後通過歷程。

**驗證結果**

| 項目 | 本輪結果 |
|---|---|
| Go 1.27.4 `gofmt -l .` | 通過，無輸出 |
| Go 1.26.5 `gofmt -l .` | 通過，無輸出 |
| 指定基準／受審 SHA 的 `git diff --check` | 通過 |
| `check-bdd-trace.mjs` | 通過：9 features、79/79 active scenarios、172 mappings |
| `check-bdd-trace.selftest.mjs` | 3 passed、5 failed；五項均因 mkdtemp 遭唯讀環境拒絕 |
| `go test -race ./internal/packsmoke/... -count=1` | 未能執行：建立 Go work directory 遭拒絕 |
| `go build ./...`、`go vet ./...` | 未能執行：同樣受暫存目錄寫入限制阻擋 |

交接紀錄宣稱上述 Go 檢查及八項 BDD selftest 通過；本輪未取得其完整原始執行輸出，也未成功重跑，因此僅列為交接證據。

**未驗證項目**

- 本輪問題清單中的動態反例，以及修正後的回歸結果。
- 真實 native `.app`、GitHub artifact API／下載與 macOS CI 實跑；屬後續階段。
- 全 repo race tests、frontend tests 與整合 Gate 1。
- 不主張視窗、pane、CSS 或像素渲染正確，符合 L1-7 邊界。
- 無法據本輪靜態審查宣稱不存在其他競態或死結。

**試跑觀察**

- 基準至受審 SHA 共新增 12 個檔案，範圍限於 `internal/packsmoke`、BDD feature 與 bindings；未修改既有產品碼或 `ci.yml`。
- 交接紀錄仍註記受審 commit「未 push」，尚未符合 skill 的階段交付條件；本輪結論綁定本機指定 SHA。
- 依 skill 的唯讀審查規則，受阻測試列為未驗證，未提升權限。
- Git 輸出 xcrun 暫存快取寫入警告，但 SHA、merge-base、diff 與 status 查詢均取得結果。

審查結論：需修正