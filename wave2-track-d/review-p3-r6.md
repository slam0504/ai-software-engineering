本輪審查通過：r5 兩項 P2 在靜態程式路徑與新增測試設計上均已修正，未發現新增需修正問題或範圍漂移。Go 動態回歸受唯讀限制，未於本輪完成。

- 階段：`wave2-track-d-p3`，第 6 輪，D4 資源 admission control。
- 基準 SHA：`ffed3ad8fc2880cd55b5193c6048cec3be63b575`
- 受審 SHA：`04189f979d8e3d661f45527a818cdb1bcbce0fc5`
- 審查依據：`git-branch-workflow` 草案 4.4、backlog 第 454–460 行、r5 審查紀錄及交接紀錄。
- HEAD 等於受審 SHA，基準為其祖先；審查前後工作目錄乾淨。全程唯讀，未修改檔案或執行 git 寫入。

**問題清單與 r5 修正核對**

本輪無新增問題。

1. **r5 P2 #1：移除前確認殘留資源釋放——已修正。**

   [app_sessions.go:1001](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_sessions.go:1001) 在正常 teardown 成功後呼叫 `drainPendingParkCleanup`，早於 tombstone、Manager slot 移除及 admission 名額釋放。清理錯誤會進入既有錯誤返回路徑，保留 slot、名額與未確認目標；原本無條件清空 pending 的操作已刪除。

   因此，背景收尾已將 Manager 轉為 idle 時，即使 `EndSessionFlow` 冪等返回成功，也仍須通過殘留清理確認。[新增回歸測試](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_taskrun_test.go:3001) 涵蓋移除失敗時保留追蹤與名額，以及確認釋放後重試成功。

2. **r5 P2 #2：多代 host 不覆寫舊目標——已修正。**

   [app_admission.go:126](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_admission.go:126) 改以 per-WSID slice 儲存目標：讀取時複製、追加時依 host 指標去重、清除時僅移除指定 host，操作均受互斥鎖保護。

   [drainPendingParkCleanup](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_admission.go:259) 逐一重試所有目標，個別清除成功者、保留失敗者，並於結束前再次檢查 pending；只有全部確認後才允許後續 parking。[多代回歸測試](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_taskrun_test.go:2843) 分別控制 A、B 的清理結果，驗證僅確認 B 不會遺失 A 或提前釋放名額。

上述修正結論來自靜態追查與測試內容審查，並非本輪動態重現結果。

**D4 五項驗收核對**

| 驗收條件 | 審查結果 |
|---|---|
| 每 provider session 上限 | 建立、還原與喚醒保留 admission 檢查；本輪補齊移除時的殘留清理確認。 |
| Idle parking／suspend | 保留兩階段 parking；清理失敗取消 parking 並保留名額，多代待清理目標可持續重試。 |
| CPU／RSS 警示 | 採樣、門檻評估及生命週期串接保留；預設 self-process 採樣明確標示 partial／unknown，不代表完整子行程用量。 |
| Context 長度與 log 體積上限 | 完整 TaskRun context 檢查、三條 log 寫入前抑制及有界 terminal 收尾機制保留。 |
| Evidence runner 併行上限 | 兩個入口共用 admission slot，均以 `defer Release()` 收尾；token 維持冪等釋放。 |

相對 r5 僅修改 `app.go`、`app_admission.go`、`app_sessions.go`、`app_taskrun_test.go`，均直接對應兩項修正。Backlog 與基準完全一致，未修改。正式上限數值仍待 owner 裁決。

**本輪實際驗證結果**

| 檢查 | 結果 |
|---|---|
| HEAD、基準祖先關係、工作目錄狀態 | 通過 |
| 指定基準至受審 SHA 的 `git diff --check` | 通過 |
| 全部變更 Go 檔案的 `gofmt -l` | 通過，無輸出 |
| Backlog 與基準比較 | 通過，無差異 |
| `vue-tsc --noEmit -p frontend/tsconfig.json` | 通過 |
| `npm --prefix frontend run typecheck:e2e` | 通過 |
| BDD traceability | 通過：8 features、71/71 active scenarios、162 mappings |
| 兩組相關 App 回歸的 `go test -race` | 未啟動：唯讀環境拒絕建立 Go 工作目錄 |

**未驗證項目**

本輪未完成 Go build／vet、Go 單元與 race 測試、App 層動態回歸、前端單元測試、Vite build、Playwright E2E、Wails 打包及真實 provider 試跑。新增清理流程的競態、死結與實際資源釋放行為，未經本輪動態驗證。

交接紀錄列有受審 SHA 的 build、vet、相關 race 測試及前端測試通過結果；這些屬執行者回報，本輪未取得原始輸出，不視為獨立重驗或使用者驗收。

**試跑觀察**

Go 測試因無法建立工作目錄而停止；依唯讀審查規範未擴權執行。Git 查詢出現 macOS `xcrun` 暫存快取建立遭拒訊息，但 SHA、祖先、差異與狀態檢查皆成功返回。交接註明尚未推送，本紀錄綁定指定本機受審 SHA，未核對遠端頂端。

審查結論：通過