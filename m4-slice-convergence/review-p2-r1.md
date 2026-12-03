本輪發現 2 項需修正問題：implementation evidence 的執行來源可能與紀錄的 commit 不一致，以及多份計畫並存時 UI 送出錯誤的 Gate 2 ID。軌道 D 剝離與 p1 保留檢查未發現問題。

**審查標的**

- 階段：`m4-slice-convergence-p2`，第 1 輪。
- 基準 SHA：`7847195c9da7c87c55cbb91917a4e544c83a21ec`
- 受審 SHA：`8a761b2473ad78799880bb66b799c26aeeea2846`
- 交接紀錄：[handoff-p2.md](/Users/eason/playground/project/ai-software-engineering-records/m4-slice-convergence/handoff-p2.md)
- 依據：工作流草案 4.4、階段規劃書及 B5 TaskRun／Gate 3／Forge 契約。
- 審查前後 HEAD 均與受審 SHA 相同，工作樹乾淨；基準為受審 commit 的祖先。未修改檔案或執行 git 寫入。

**問題清單**

1. **[P1] implementation evidence 允許從原工作樹執行測試，卻記錄為指定 head commit 的結果。**

   [impl_evidence.go:99](/Users/eason/playground/project/ai-software-engineering-m4-p2/internal/evidence/impl_evidence.go:99) 以原 repository root 驗證命令；[runner.go:651](/Users/eason/playground/project/ai-software-engineering-m4-p2/internal/evidence/runner.go:651) 允許位於該 root 內的絕對路徑。建立 detached worktree 後，[impl_evidence.go:116](/Users/eason/playground/project/ai-software-engineering-m4-p2/internal/evidence/impl_evidence.go:116) 仍將原命令直接交給 `runCommand`，只改變工作目錄，沒有改變絕對路徑的指向。

   例如 committed command 為 `sh /workspace/repo/run_test.sh`，指定 head 中的腳本失敗，但使用者工作樹同一路徑已改成成功：實際執行的是使用者工作樹的腳本，evidence 卻記錄指定的 `HeadCommit` 與 `green`。後續驗證只比對 command、OID、結果及 CAS，無法辨識此來源差異。

   這違反 B5 §5.1(6) 在指定 head 的 detached worktree 執行測試的契約。應拒絕這類指向原工作樹的命令路徑，或採明確的路徑轉換與驗證方式，並補上「原工作樹成功、指定 head 失敗」的回歸測試。此項為靜態呼叫路徑確認，尚未動態重現。

2. **[P2] 切換 TCA 至另一份計畫後，仍送出第一份計畫的 Gate 2 ID。**

   [TaskRunWorkspace.vue:40](/Users/eason/playground/project/ai-software-engineering-m4-p2/frontend/src/components/TaskRunWorkspace.vue:40) 將 `activeGate2` 固定為清單中第一筆 active Gate 2；[TaskRunWorkspace.vue:184](/Users/eason/playground/project/ai-software-engineering-m4-p2/frontend/src/components/TaskRunWorkspace.vue:184) 直接送出該 ID，未依選取的計畫或 TCA 更新。

   本次在記憶體編譯並掛載實際元件，提供 P1、P2 各自的 active Gate 2／TCA，選取 P2 的 TCA 後按下建立，實際捕捉到：

   ```json
   {
     "plan_id": "P2",
     "task_id": "T2",
     "gate2_approval_id": "G2-P1",
     "tca_approval_id": "TCA-P2"
   }
   ```

   後端會因 `plan:P1` 與 `plan:P2` 不符而拒絕，導致有效的 P2 TaskRun 無法由此 UI 建立。應依目前計畫解析 Gate 2，或省略 ID 交由後端依 subject 解析，並補上多計畫切換測試。

**指定重點核對**

- **軌道 D 剝離**：新增內容未出現 `ensureAdmission()`、`VerifyAuditLog`、`AdmissionStatus`、相關 DTO、`NewTCAPolicyWithRepoRoot`、D5 `@bdd-scenario:` 註解或指定的 Codex 修復符號。`internal/audit/`、admission 檔案、`tca.go` 均未變更。`runner.go` 保留規劃允許的 helper 新增，既有 `Run`／`runCommand` 內容未變。
- **p1 B3b-ready 保留**：逐段比較確認 `auditErr()`、`ReadyAck()`、`readyAck()` 與前端 `refreshCliInfo()` 區段未變；`app_cliinfo_ready_test.go`、B3b RC checklist 亦未變。
- **C1a／C1b／C1c 邊界**：已追查建立、恢復、STALE、repair、permission mapping、implementation evidence、Forge／Gate 3 決議與前端整合路徑；問題如上。C2 的 `planTemplates` 與前端 E2E 檔案未變，readiness backlog 未變。

**驗證結果**

| 本次執行項目 | 結果 |
|---|---|
| `test -z "$(gofmt -l .)"` | 通過 |
| `vue-tsc --noEmit -p frontend/tsconfig.json` | 通過 |
| 架構文件 SHA-256 核對 | 通過 |
| Codex schema SHA-256 核對 | 通過 |
| 指定基準至受審 SHA 的 `git diff --check` | 通過 |
| 多計畫 UI 定向重現 | 已重現問題 2 |
| `npm --prefix frontend run test` | 啟動受阻，無法寫入 `.vite-temp` |
| `go test -race ./... -count=1` | 啟動受阻，無法建立 Go build 工作目錄 |

**未驗證項目**

- 完整 Vitest、Go race suite 未能在唯讀沙箱重跑；交接紀錄所載 726 項前端測試及 Go suite 通過，屬執行者回報，並非本次獨立驗證結果。
- 未重跑 `npm ci`、完整前端 build、`go build`、`go vet`，其流程需要寫入依賴、產出或編譯暫存。
- 問題 1 的動態反例、真實 Claude CLI 與 GitHub API 整合未執行。
- SC4 Playwright 依規劃屬 p3，本輪未執行；遠端推送狀態未重新核對。

**試跑觀察**

唯讀限制確實阻擋 Go／Vitest 的暫存寫入；未嘗試繞過。UI 定向重現改以記憶體編譯實際 Vue 元件，使用替代 bindings 與翻譯函式捕捉送出參數，沒有呼叫後端；此結果僅證明問題 2，不代表完整前端 suite 或端到端驗收通過。Git 另有 `xcrun` 暫存警告，但 SHA、差異與格式檢查命令仍成功回傳。

審查結論：需修正