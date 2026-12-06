本輪需修正：admission 核心有互斥保護與冪等釋放，但 App 接線仍有額度錯算、檢查繞過與還原拒絕被忽略的問題，尚未滿足 D4 驗收要求。

- 階段：`wave2-track-d-p3`，第 1 輪。
- 基準 SHA：`ffed3ad8fc2880cd55b5193c6048cec3be63b575`
- 受審 SHA：`268cd55848a2633fb38d12683f78117926c4b129`
- 交接紀錄：[handoff-p3.md](/Users/eason/playground/project/ai-software-engineering-records/wave2-track-d/handoff-p3.md)
- 已核對目前 HEAD 等於受審 SHA，基準為其祖先，工作目錄無變更。本次未修改檔案或執行 git 寫入。

問題清單如下；以下重現條件依程式路徑判定，未宣稱已完成動態重現。

1. **[P2] 失敗的 prompt 送出仍永久消耗額度，且可能提前喚醒 parked session。**  
   [app_taskrun.go:346](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_taskrun.go:346) 先執行 `Touch` 與 `RecordSessionLogBytes`，呼叫端之後才取得 submit ownership、檢查 host 或啟動 provider。例如 [app_sessions.go:729](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_sessions.go:729) 後續可能因 busy、沒有 active host 或送出失敗而返回，但沒有撤銷計數。重試可在沒有成功送出訊息的情況下耗盡額度；log 檢查拒絕時，先前的 parked→active 轉移也已發生。新增測試甚至以「沒有 active host 的第一次失敗仍計數，第二次被拒絕」作為預期結果。應讓計數、喚醒與送出結果具有一致的提交／rollback 語意，並補失敗重試及併發送出測試。

2. **[P2] 通用 `StartSession` 可繞過 TaskRun 的完整 context 上限。**  
   [app_sessions.go:637](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_sessions.go:637) 只檢查 `len(prompt)`，之後才載入 `taskRunSettingsJSON` 並傳入 provider。相同 TaskRun 經 `ResumeTaskRunSession` 則會檢查 `SettingsJSON + prompt`。因此兩個入口對同一份 context 會得到不同 admission 結果。應在完整 context 組成後統一檢查，補上 prompt 單獨未超限、加上 settings 後超限的測試。

3. **[P2] 還原流程忽略 admission 拒絕，留下未受追蹤的可操作 session。**  
   [app_session_restore.go:181](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_session_restore.go:181) 丟棄 `AdmitSession` 錯誤。若 registry 有兩筆 session、設定 cap 為一筆，Manager 仍會還原兩筆，admission 只登記其中一筆；未登記者又會經 `admitPromptTurn` 的 `tracked == false` 分支直接放行。這會造成狀態低估並繞過喚醒與累計額度檢查。應在還原前驗證 admission 限額，或提供完整失敗補償，不能靜默忽略。

4. **[P2] TaskRun 建立 rollback 無條件釋放 admission，未確認 Manager 已釋放。**  
   [app_taskrun.go:665](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_taskrun.go:665) 忽略 `manager.RemoveSession` 的錯誤，隨即執行 `ReleaseSession`。Manager 在非 idle 等情況會拒絕移除，此時 session 仍存在，admission 卻已不再追蹤。應只在確認移除成功後釋放，失敗時保留一致狀態並回報錯誤；補移除失敗的測試。

5. **[P2] 目前限制的是 prompt 位元組，尚未落實 log 體積上限。**  
   [app_taskrun.go:355](/Users/eason/playground/project/ai-software-engineering-wave2-s3/app_taskrun.go:355) 的累計值來自呼叫端的 `len(prompt)`，未接入 provider 輸出或實際 log 寫入量。短 prompt 產生大量輸出仍不會觸及此限制；此外 `StartTaskRunSession` 首次啟動只有 context 檢查，沒有相同累計計數。應明確定義受限 log 的範圍，接入實際資料路徑，並以小 prompt／大量輸出驗證限制。

6. **[P2／驗收缺口] 本次指定的 prompt rate limit 尚未實作。**  
   [internal/appcore/admission.go:50](/Users/eason/playground/project/ai-software-engineering-wave2-s3/internal/appcore/admission.go:50) 沒有時間區間、prompt 次數或速率相關設定與狀態；context 上限及 session 累計位元組不能替代速率限制。既有 D4 文件也未定義此項。應補上本次要求的機制與決定性時鐘測試，並明列作用範圍及超限後恢復條件；數值仍依 owner 裁決。

7. **[P2／驗收缺口] Idle parking 與 CPU／RSS 警示只有核心 API，未接入正式執行路徑。**  
   全部 Go 呼叫點中，`ParkIdle`、`EvaluateUsage` 只有定義與測試，App 沒有驅動呼叫；預設 `OnPark` 也未接 suspend 行為。因此正式執行時不會因閒置進入 parked，也不會產生這套 CPU／RSS 水位警示。依 D4「定義並落地」的驗收文字，仍需補上具生命週期管理的呼叫來源、警示出口與整合測試；不要求核心自行建立背景 goroutine。

其餘核對結果：

- 核心 session、log 累計與 evidence 計數由同一 mutex 保護；evidence token 使用 `sync.Once` 防止重複扣減，snapshot 有複製可變資料。靜態審查未發現這些核心操作本身的未加鎖計數問題。
- `CreateSession` 的正常失敗補償有釋放 admission；既有雙重失敗 degraded 路徑保留名額。一般移除及 TaskRun repair 路徑均在 Manager 移除成功後釋放。兩種 evidence 入口均取得共用 slot 並立即安排 `defer Release`，涵蓋後續返回路徑。
- `AdmissionStatus()` 符合三敘述薄包裝形狀；DTO JSON 名稱、Wails JS／型別宣告、adapter 與新增 mocks 靜態一致，保留 `VerifyAuditLog`。
- 差異限於 D4 核心、App 接線、文件、binding 與測試；backlog 未修改。D3 核心檔案及 D2a audit 實作未修改，既有 `app_taskrun_test.go` 內容保留並追加測試。這只能支持差異範圍判定，不能代替回歸測試。

本次實際驗證結果：

| 檢查 | 結果 |
|---|---|
| `vue-tsc --noEmit` | 通過 |
| `npm --prefix frontend run typecheck:e2e` | 通過 |
| BDD traceability 檢查 | 通過：8 features、71/71 active scenarios、162 mappings |
| 變更 Go 檔案的 `gofmt -l` | 無輸出，通過 |
| 兩個指定 SHA 的 `git diff --check` | 通過 |
| `go test -race ./internal/appcore/... -count=1` | 未啟動測試：唯讀環境拒絕建立 Go 工作目錄 |

未驗證項目：本次未完成 Go build／vet、Go 單元與 race 測試、binding AST 測試、D3／D2a 動態回歸、前端單元測試、Vite build、Playwright E2E、Wails 打包及真實 provider 試跑。交接紀錄列出的通過結果屬執行者回報，本次未讀取原始測試輸出，未視為獨立重驗結果。

試跑觀察：依 skill 的唯讀審查規則，Go 測試遭阻擋後列為未驗證，未要求擴權。Git 讀取曾出現 macOS `xcrun` 暫存快取建立遭拒的訊息，但上述 SHA、差異與狀態查詢仍成功。交接紀錄註明階段尚未推送；本次結論僅綁定指定的本機受審 SHA，不代表已核對遠端頂端。

審查結論：需修正