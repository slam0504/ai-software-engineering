本輪判定需修正：安全解壓、audit 雜湊鏈、native gate 與絕對期限仍有可繞過或未受約束的路徑。

- 階段：`b3b-l1-smoke-p1`，第 1 輪
- 基準 SHA：`a38f9d4b986d36a9c04d395b261c49b4165cb608`
- 受審 SHA：`8f0280a28ec92b4a8bcdee35b933335929e058fb`
- 依據：工作流草案 §4.4、指定規劃書、backlog L1-1～L1-7、指定交接紀錄。
- 本機 HEAD 與受審 SHA 相同，merge-base 等於基準 SHA；審查前後工作樹乾淨。未修改檔案或執行 git 寫入。
- 以下問題由原始碼與直接相依實作追蹤得出；新增反例未在本輪動態執行。

**問題清單**

1. **[P1] 未受雜湊鏈保護的 checkpoint 可以通過。**  
   [audit.go:36](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/audit.go:36) 只檢查 `Valid` 與非空紀錄，沒有拒絕 `LegacyLines`。既有 `audit.VerifyReader` 為相容舊格式，會將完全沒有 chain 欄位的 JSONL 判為有效。因此兩筆欄位正確、以換行結尾的普通 `startup`／`frontend_ready` JSON，就能通過；合法 chain 前面的未鏈結 checkpoint 也會被採用。全新 workspace 應要求所有紀錄均受鏈保護，至少必須確認兩個 checkpoint 都是已驗證的 chained record。補上 pure-legacy、legacy-prefix checkpoint 與破損鏈測試。

2. **[P1] `proc.Output` 的取消不是完成期限，仍可能在期限後追加清理時間。**  
   [cli_probe.go:255](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/cli_probe.go:255) 同步等待 `proc.Output`；node probe 也使用相同方式。讀過 `internal/proc` 後確認：context 到期才開始 TERM，之後另等 `TermGrace`，leader 退出後還可能執行固定一秒的 group cleanup；`Output` 持續等待讀取與 `Wait()` 完成。runner 的期限無法截斷這段同步等待，而設定驗證只要求 `TermGrace < TeardownReserve`，未涵蓋這一秒。因此短預算或不收斂的 probe 可以超過絕對期限。須將 probe 的執行、終止及回收一併納入剩餘預算；目前測試允許 `TotalTimeout + 1500ms`，也不足以驗證「絕不額外加時間」。

3. **[P1] audit 與證據 I/O 可阻塞整個 runner，繞過期限。**  
   [audit.go:25](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/audit.go:25) 直接 `os.ReadFile`，沒有 context、檔案型別或大小限制。受測 App 若將 audit 路徑建立為 FIFO，讀取可永久阻塞，無法進入 teardown；大量資料也可能耗盡記憶體。`finalizeResult` 的讀取、寫入及 `Sync` 同樣沒有期限約束。另有 CLI stdout 經 `proc.Output` 無上限收集的問題。須拒絕不允許的檔案型別、限制輸入／輸出大小，並讓阻塞操作受共同期限約束。

4. **[P1] native gate 尚未通過，就已執行 artifact 內的 CLI。**  
   [runner.go:137](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:137) 在 Step 3 執行 node、Claude 與 Codex probe，直到 Step 4 才檢查雙重 opt-in。即使 `FakeMode=false`、`AllowNative=false`，artifact 內的程式仍已執行。現有測試只檢查 App 的 snapshot 不存在，無法發現 CLI 已啟動。應在第一次執行受測程式前檢查 gate，並以有副作用標記的 fake CLI 驗證阻擋情境沒有執行任何 probe。

5. **[P1] dangling symlink 可藏住經多次解析後的逃逸路徑。**  
   [archive.go:594](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/archive.go:594) 只有 `os.Stat(p)` 成功時才檢查 canonical target；失敗則直接接受。反例是在 bundle 根目錄放置 `a -> .`、`b -> a/a/../../outside`：字面清理後仍位於 bundle 內，但實際依序解析兩次 `a` 後，兩個 `..` 會越過解壓根目錄。只要外部 `outside` 不存在，最終檢查就跳過。應解析完整 link chain，包含不存在的尾端，不能把 `Stat` 失敗視為安全。

6. **[P1] 解壓串流上限造成的 EOF 被誤認為 archive 正常結束。**  
   [archive.go:358](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/archive.go:358) 用 `io.LimitReader(MaxTotalBytes+1)` 包住 gzip，接著對任何 `tar.Next()==io.EOF` 都回傳成功。例如 `MaxTotalBytes=1023`，第一筆為一個一位元組、可執行的 App binary，header 加 padding 共 1024 bytes；reader 耗盡後，後續 traversal 或其他非法條目完全不會被檢查。已核對本機 Go tar reader：header 邊界讀到零 bytes EOF 是正常結束。須區分上限耗盡與真正結束，並驗證完整串流。

7. **[P2] ZIP provenance 的必要欄位與預期值可缺漏。**  
   [archive.go:59](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/archive.go:59) 對 ZIP 的 `head_sha` 仍傳入 `required=false`，所有 `Expected*` 也都可省略。有效 digest 加任意非空 run/id/name，即使沒有 head SHA、沒有任何預期身分，仍會通過。digest 相同比對本身成立，但不足以履行「指定 workflow run、精確 head SHA 與指定 artifact」契約。ZIP 模式應要求完整預期身分並比較；直接 TGZ 模式可另定規則。

8. **[P2] `ExtraChildEnv` 可以重新開啟已清除的 dev override。**  
   [runner.go:511](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:511) 先加入清除值，再加入 `extra`，最後只重新固定 workspace 與 tools。故 `ExtraChildEnv={"WORKBENCH_E2E_START_HIDDEN=1"}` 或 MCP override 會生效。應將所有受保護的環境變數放在 `extra` 之後，或拒絕 extra 覆寫這些名稱，並補上衝突測試。

9. **[P2] 必要 audit 證據消失時仍可能輸出 PASS。**  
   [runner.go:748](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/runner.go:748) 複製 audit 證據時忽略 `os.ErrNotExist`。App 若在 checkpoint 驗證後、TERM handler 中刪除 audit，teardown 可以成功，最終沒有 audit 證據卻仍為 PASS。已驗證的 audit 應保存同一份 bytes，或在必要來源消失時採 fail-closed（異常時判定失敗）。

10. **[P2] 精確欄位與版本要求被寬鬆解析放行。**  
    [audit.go:175](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/audit.go:175) 與 frontend_ready 驗證將純空白 `startup_error` 視為空字串，違反 `== ""`；兩筆也可帶不同空白而通過。[cli_probe.go:279](/Users/eason/playground/project/ai-software-engineering-b3b-p1/internal/packsmoke/cli_probe.go:279) 則從任意輸出擷取第一個 semver，例如 `0.146.1.999` 會被截為 `0.146.1`。應使用字串精確比較及符合各 CLI 格式、具有完整 token 邊界的版本解析。

**驗證結果**

| 項目 | 本輪結果 |
|---|---|
| Go 1.27.4 `gofmt -l .` | 通過，無輸出 |
| Go 1.26.5 `gofmt -l .` | 通過，無輸出 |
| `git diff --check`，指定兩個 SHA | 通過 |
| `check-bdd-trace.mjs` | 通過：9 features、79/79 active scenarios、172 mappings |
| `check-bdd-trace.selftest.mjs` | 3 passed、5 failed；五項均因 `mkdtemp` 遭唯讀環境拒絕 |
| `go test -race ./internal/packsmoke/... -count=1` | 未能執行，建立 Go work directory 遭拒絕 |
| `go build ./...`、`go vet ./...` | 未能執行，同樣受暫存目錄寫入限制阻擋 |

BDD 的八個 scenario ID 與 mapping 均存在，但 mapping 完整不代表負面行為已驗證。例如 helper 定義了 `corrupt_chain`，本輪檢查的測試沒有實際呼叫該 scenario。現有單一實作 commit 與交接摘要也不足以獨立證明 TDD 的先失敗、後通過歷程。

靜態檢查確認：App 使用單層 `internal/proc`；overall 有檢查必要步驟、重複名稱、status、rc 及 teardown 條件；已回傳的 result 寫入錯誤會強制失敗。這些正確路徑尚不足以抵銷上述缺口。

**未驗證項目**

- 本輪未成功重跑 Go build、vet、race tests；交接紀錄宣稱的成功結果僅列為交接證據，未視為本輪實測。
- 上述反例尚待修正時加入自動化測試並執行。
- 真實 `.app`、GitHub artifact API／下載與 CI macOS 實跑未執行，屬後續階段。
- 全 repo race tests、frontend tests 與整合 Gate 1 未執行。
- 不主張視窗、pane、CSS 或像素渲染正確，符合 L1-7 邊界。

**試跑觀察**

- diff 共 12 個檔案，僅涉及新增 `internal/packsmoke`、BDD feature 與 bindings；未修改既有產品碼或 `ci.yml`。
- 交接紀錄明載受審 commit「未 push」，尚未符合 skill 的階段交付條件；本輪結論只綁定本機指定 SHA。
- 唯讀環境阻擋測試暫存目錄。依指定 skill 的審查規則列為未驗證，未提升權限或修改環境。
- Git 曾輸出 xcrun 暫存快取寫入警告，但 SHA、diff、merge-base 與 status 查詢均取得結果。

審查結論：需修正