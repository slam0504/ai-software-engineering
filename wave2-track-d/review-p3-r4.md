本輪需修正：r3 的 terminal 收尾遺失問題已靜態確認修妥；清理失敗後保留名額的修正仍漏掉 `CleanupIncomplete` 路徑，列為 1 項 P2。

- 階段：`wave2-track-d-p3`，第 4 輪，D4 資源 admission control。
- 基準 SHA：`ffed3ad8fc2880cd55b5193c6048cec3be63b575`
- 受審 SHA：`98d40c174a5912a412b8b122a6a083ba0c47ce79`
- 審查依據：`git-branch-workflow` 草案 4.4、backlog 第 454–460 行、指定 r3 審查紀錄及交接紀錄。
- 已確認 HEAD 等於受審 SHA、基準為其祖先，審查前後工作目錄皆無變更。全程未修改檔案或執行 git 寫入。

**問題清單**

1. **[P2] `CleanupIncomplete=true` 仍被當成資源已釋放，且背景收尾可能清除待重試狀態。**

   [app_claude.go:324](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_claude.go:324) 的嚴格 idle teardown 僅檢查 `err != nil || !ex.Exited`，未檢查 `ex.CleanupIncomplete`。然而 [session.go:140](/Users/eason/playground/project/ai-software-engineering-wave2-s3/internal/claude/session.go:140) 將所有已回收主行程的結果映射為 `Exited:true`，同時保留 `CleanupIncomplete`；後者代表 supervisor 尚未確認整個 process group 消失，仍會強制關閉本端 pipe 並完成等待，見 [proc.go:361](/Users/eason/playground/project/ai-software-engineering-wave2-s3/internal/proc/proc.go:361)。

   因此，當 pump 已結束、`Wait()` 回傳 `Exited:true, CleanupIncomplete:true`，且 Close／Finalize 沒有額外錯誤時，idle teardown 仍回成功，移除 host、清除待重試目標，接著 `FinishEndSession` 與 `CommitPark` 釋放 active 名額。這不能證明資源已釋放。

   另一條相關路徑是：第一次 idle teardown 未完成並保留狀態後，pump 隨後結束，背景 reaper 仍經 [app_claude.go:277](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_claude.go:277) 呼叫非嚴格 teardown；該路徑會在 [app_claude.go:334](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_claude.go:334) 移除 host 並清除 pending cleanup。下一次 sweep 因 Manager idle 且無殘留目標，就可能提交 parking。

   應將「主行程已回收」與「資源清理已確認完成」分開判定，並讓背景收尾保留尚未確認釋放的清理狀態及名額。需補 `Exited:true, CleanupIncomplete:true`，以及「idle 失敗 → 背景收尾 → 再次 sweep」的回歸測試。本問題為靜態程式路徑判定，尚未動態重現。

**r3 修正與 D4 五項驗收核對**

| 項目 | 本輪判定 |
|---|---|
| r3 #1：真正 teardown 失敗／未 quiesce | 部分修妥。一般 teardown error 已透過 `CancelEndSession` 還原 Manager；host、pending cleanup 與 active 名額保留，`ErrNoSession` 有殘留目標時也會重試。但仍有上述 P2。 |
| r3 #2：超限後保留 terminal 收尾 | 靜態確認修妥。每個超限 WSID 至多額外保留一筆 `state_change=done|failed`，回傳真實 receipt，讓 Manager 更新 replayindex。新增測試涵蓋正常完成、Flush、重啟及索引刪除後重建；本輪未能執行。 |
| 每 provider session 上限 | 建立、喚醒與還原路徑均有 admission 檢查；清理未完成時的計數可靠性仍受 P2 影響。 |
| Idle parking／suspend | 送出保留與 parking 互斥、兩階段提交及失敗取消機制存在；資源釋放確認仍需修正。 |
| CPU／RSS 警示 | 採樣、警示及監控生命週期已接入；self-process 用量保留 partial／unknown 標示。 |
| Context 長度與 log 體積上限 | 檢查與三條 log 寫入前抑制機制保留；terminal 收尾例外有一次性限制。 |
| Evidence runner 併行上限 | 兩個入口共用 admission slot，並以 `defer Release` 與冪等 token 釋放。 |

Backlog 與基準完全一致。本輪新增差異直接服務前次修正，未發現無關功能擴張或明確新增的鎖順序循環；後者不等於已證明沒有競態或死結。正式上限數值仍待 owner 裁決。

**本次實際驗證結果**

| 檢查 | 結果 |
|---|---|
| HEAD、基準祖先關係、工作目錄狀態 | 通過 |
| 指定 SHA 差異的 `git diff --check` | 通過 |
| 變更 Go 檔案的 `gofmt -l` | 無輸出，通過 |
| Backlog 與基準比較 | 無差異 |
| `vue-tsc --noEmit -p frontend/tsconfig.json` | 通過 |
| `npm --prefix frontend run typecheck:e2e` | 通過 |
| BDD traceability | 通過：8 features、71/71 active scenarios、162 mappings |
| `go test -race ./internal/appcore/... ./internal/wirelog/... ./internal/replayindex/... -count=1` | 未啟動：唯讀環境拒絕建立 Go 工作目錄 |

**未驗證項目**

本次未完成 Go build／vet、Go 單元與 race 測試、App 層 D4／D3／D2a／restore 動態回歸、binding AST 測試、前端單元測試、Vite build、Playwright E2E、Wails 打包及真實 provider 試跑。資源洩漏、競態與死結未經動態驗證。

交接紀錄中的測試通過結果屬執行者回報，本輪未取得原始輸出，不視為獨立重驗或使用者驗收。

**試跑觀察**

依 skill 的唯讀規則，Go 測試受阻後列為未驗證，未擴權執行。Git 查詢出現 macOS `xcrun` 暫存快取建立遭拒訊息，但 SHA、祖先、差異與狀態查詢成功返回。交接註明尚未推送；本紀錄綁定指定的本機受審 SHA，未核對遠端頂端。

審查結論：需修正