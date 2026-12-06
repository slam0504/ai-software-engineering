本輪需修正：r4 指出的兩條直接路徑已補上釋放確認與重試機制，但待清理目標仍可能被移除或覆寫，列為 2 項 P2；尚不能判定徹底修妥。

- 階段：`wave2-track-d-p3`，第 5 輪，D4 資源 admission control。
- 基準 SHA：`ffed3ad8fc2880cd55b5193c6048cec3be63b575`
- 受審 SHA：`39d060645923ce1aa275b9645f5f8ccb1c277629`
- 審查依據：`git-branch-workflow` 草案 4.4、backlog 第 454–460 行、指定 r4 審查紀錄與交接紀錄。
- 已確認 HEAD 等於受審 SHA、基準為其祖先，審查前後工作目錄皆無變更。全程唯讀，未修改檔案或執行 git 寫入。

**問題清單**

1. **[P2] 移除 session 會在殘留資源尚未確認清理時釋放名額，並刪除重試目標。**

   [app_sessions.go:1037](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_sessions.go:1037) 在 `ReleaseSession(w)` 後新增無條件 `clearPendingParkCleanup(w, nil)`，但移除流程沒有先確認殘留目標已清理。

   可達路徑是：idle teardown 失敗 → 背景 reaper 以 `CleanupIncomplete=true` 收尾，移除 host、保留 pending，Manager 轉為 idle → 使用者呼叫 `RemoveSession`。此時 `endSessionFlowForWSID` 使用 `hostFor(w)`，沒有讀取 pending；`EndSessionFlow` 遇到 `ErrNoSession` 直接成功返回。因此移除流程仍可釋放 admission 名額，並刪除唯一待重試目標，即使 process group 尚未確認消失。

   應在釋放名額及清除 pending 前確認殘留資源已釋放；無法確認時保留追蹤與重試能力。需補「背景收尾清理不完整 → RemoveSession → 確認前保留名額與 pending → 確認後可完成移除」回歸測試。

2. **[P2] 同一 WSID 換上新 host 後，新的不完整清理仍會覆寫舊待清理目標。**

   [app_admission.go:237](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_admission.go:237) 雖避免在外層直接覆寫不同 pending，但內層 [app_claude.go:351](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_claude.go:351) 與 [app_claude.go:369](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_claude.go:369) 仍無條件呼叫 `markPendingParkCleanup`；該方法在 [app_admission.go:141](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_admission.go:141) 直接替換 map 中的 host。

   可達路徑是：host A 背景收尾清理不完整，留下 pending A、Manager idle → 同一 WSID 再次 `StartSession` 建立 host B（目前沒有 pending 阻擋條件）→ B 的 idle teardown 或背景收尾也清理不完整。此時 pending A 被 B 覆寫；後續只需確認 B 已釋放，就能清除 pending 並 parking，A 的殘留資源不再被追蹤。

   應確保每個未確認釋放的 host 都持續可重試，或在舊資源確認釋放前阻止建立下一代 host。需補 A、B 清理狀態獨立控制的回歸測試，驗證僅確認 B 不會遺失 A 或提前釋放名額。

以上兩項均為靜態程式路徑判定，本輪未動態重現。

**r4 修正與 D4 五項驗收核對**

| 項目 | 本輪判定 |
|---|---|
| `CleanupIncomplete=true` 不代表資源已釋放 | 嚴格 idle teardown 已修正，要求 `err == nil && ex.Exited && !ex.CleanupIncomplete`；重試僅在確認 process group 消失後成功。 |
| 背景 reaper 保留 pending 並支援重試 | 單一 host 路徑已修正；移除及換代情境仍有上述 P2。 |
| 對應單元／整合測試 | 新增 proc 的未退出、ESRCH、EPERM、SIGKILL 後消失／仍存活測試，Session 包裝測試，以及嚴格 teardown、背景收尾後跨 sweep 重試兩組整合案例；未涵蓋上述兩項。 |
| 每 provider session 上限 | 建立、還原及喚醒機制保留；未確認清理時的名額可靠性仍受 P2 影響。 |
| Idle parking／suspend | 保留兩階段提交、失敗取消及重試；殘留目標完整性仍需修正。 |
| CPU／RSS 警示 | 採樣、警示與生命週期串接保留；self-process 用量維持 partial／unknown 標示。 |
| Context 長度與 log 體積上限 | 完整 context 檢查、三條 log 寫入前抑制及有界 terminal 收尾機制保留。 |
| Evidence runner 併行上限 | 兩個入口共用 admission slot，使用 `defer Release` 與冪等 token 釋放。 |

本輪相對 r4 的變更集中於清理確認、重試及測試，未發現無關功能擴張。Backlog 與基準完全一致，未修改。正式上限數值仍待 owner 裁決。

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
| `go test -race ./internal/appcore/... ./internal/proc/... ./internal/claude/... ./internal/wirelog/... ./internal/replayindex/... -count=1` | 未啟動：唯讀環境拒絕建立 Go 工作目錄 |

**未驗證項目**

本輪未完成 Go build／vet、Go 單元與 race 測試、App 層 D4／D3／D2a／restore 動態回歸、binding AST 測試、前端單元測試、Vite build、Playwright E2E、Wails 打包及真實 provider 試跑。新增清理重試機制尚未經本輪動態驗證，競態與死結亦未經動態驗證。

交接紀錄列有受審 SHA 的測試通過結果，但屬執行者回報；本輪未取得原始測試輸出，不視為獨立重驗或使用者驗收。

**試跑觀察**

依 skill 的唯讀規則，Go 測試受阻後列為未驗證，未擴權執行。Git 查詢出現 macOS `xcrun` 暫存快取建立遭拒訊息，但 SHA、祖先、差異及狀態查詢成功返回。交接註明尚未推送；本紀錄綁定指定的本機受審 SHA，未核對遠端頂端。

審查結論：需修正