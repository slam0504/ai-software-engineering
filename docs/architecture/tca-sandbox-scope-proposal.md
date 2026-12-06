# D3 TCA Runner Sandbox Scope 提案

> **立項閘門（Owner Initiation Gate）**：依 `docs/architecture/pre-m4-readiness-backlog.md`（`D3`，第 441–445 行與已裁決事項 #7），**本提案本身需 owner 正式立項後方可啟動設計細化與實作（`提案本身需 owner 立項`）**。在 owner 立項並通過下列退出條件前，TCA runner 維持既有近期信任邊界，**明文拒絕一切信任邊界外目標**。

---

## 1. 近期信任邊界與現階段強制防護（已落地）

依 owner 2026-08-27 裁決 #7：
> 「TCA runner 近期信任邊界：本人、本機、自有 repo；外部不受信任程式另立 sandbox scope。」
> 「在此之前 TCA runner 明文拒絕信任邊界外的目標。」

現階段工程防護已於 `internal/gatepolicy/tca.go`（測試於 `internal/gatepolicy/tca_test.go`）實作並驗證：

- **型別與哨兵錯誤**：`ErrUntrustedTarget`（`gatepolicy: tca target outside trust boundary`）。
- **路徑與目標驗證（`ValidateTrustedTarget`、`ValidateTrustedRepo`）**：
  - 拒絕空路徑、NUL 位元組、遠端 URL（`http://`、`https://`、`ssh://`、`git://`、`file://` 等）、SCP 遠端目標（`user@host:...`）、以及 UNC／網路路徑（`\\server\share`、`//server/share`）。
  - 顯式拒絕任何 `..` 路徑穿越片段（含正反斜線混合形式）。
  - 將 repo root 與目標路徑透過 `filepath.Abs` + `filepath.EvalSymlinks` 正規化至 canonical root，拒絕 repo root 外部絕對路徑、前綴碰撞兄弟目錄（如 `/repo-evil` 對 `/repo`）、以及指向 repo root 外部的既有或懸空（dangling）symlink。
- **指令與 Gate 邊界強制（`ValidateTrustedCommand`、`TCAPolicy.ValidateRequest`、`TCAPolicy.BuildDecision`）**：
  - 驗證 `subject`（`task:<plan_id>/<task_id>`）與 `TestContract.Command`（`Executable` 與 `Argv` 及 `--flag=value` 形式），阻止未受信任目標、外部絕對路徑與 symlink 逃逸進入 TCA 決議。
  - 提供 `NewTCAPolicyWithRepoRoot`／`(*TCAPolicy).WithRepoRoot` 綁定 canonical repo root，同時維持既有的 `NewTCAPolicy` 五參數相容簽名。

*(附註：`internal/evidence/runner.go` 另有既有的 `envAllowlist` 環境變數過濾與獨立 process group 清理，但該層仍執行於本機宿主作業系統與本機權限下，不構成對不受信任外部程式碼的隔離沙箱。)*

---

## 2. 提案範圍（若經 owner 立項）

### 2.1 納入範圍（In Scope）

當未來需要對**非本人維護或來源不受信任之外部 repository** 執行 TCA／evidence runner 時，sandbox scope 涵蓋：

1. **檔案系統隔離**：執行期僅掛載單次 disposable snapshot／worktree 與必要工具鏈唯讀目錄；禁止存取 `$HOME`、其他本機 repo、系統憑證目錄及宿主機敏感設定。
2. **網路隔離**：預設完全斷網（default-deny outbound & inbound network），防止測試指令外洩程式碼、環境資訊或進行 SSRF／遠端 payload 下載。
3. **憑證與身分隔離**：完全不轉發宿主機任何憑證（Git credentials、SSH agent/keys、GitHub/provider tokens、macOS Keychain、雲端 CLI 設定）。
4. **行程與資源邊界**：搭配 D4 admission control 之併行上限、CPU/RSS/時間/輸出上限，並在結束或逾時後保證無殘留子行程。
5. **證據與契約一致性**：不破壞已凍結的 `TaskRunPayloadV1`、Gate 3 證據契約與 `EvidenceRun` digest／CAS 驗證模型。

### 2.2 明確排除（Out of Scope）

- 依 `external-references.md` §2.6：不納入多角色權限系統與多租戶技術棧；維持個人自用、macOS-first 定位（裁決 #1）。
- 不得為了執行外部程式而放寬本機 TCA runner 對宿主機路徑的 `ErrUntrustedTarget` 拒絕規則。
- 本提案階段不預先鎖定外部專案數值或未經實測的效能承諾。

---

## 3. 隔離技術選型權衡（macOS-first 視角）

依 `external-references.md` §0 規範，以下僅列結構性技術權衡與平台限制，不對未實測成本作「低成本」或「便宜」等無依據宣稱。

| 候選方案 | 隔離機制 | 優勢 | 限制與風險（含 Intel / Apple Silicon 考量） |
|---|---|---|---|
| **A. macOS `sandbox-exec`（Seatbelt profile）** | 原生 macOS user-space profile，限制檔案讀寫白名單、禁止網路 socket、限制執行路徑 | 無須額外 VM daemon 或客體映像檔；可執行原生 macOS 工具鏈 | Apple 已將 `sandbox-exec` 標記為 deprecated；共用宿主核心（無法防禦核心層或 XNU 權限提升漏洞）；Seatbelt 語法屬私有且隨 macOS 版本變動；難以對記憶體／CPU 施加硬性 cgroup 等級配額 |
| **B. Container Runtime（OCI / Lima / Colima / Docker）** | Linux namespace + cgroup + `--network=none` + 唯讀／拋棄式掛載 | 生態成熟，網路／檔案系統／CPU／記憶體配額介面清楚，與宿主憑證天然隔離 | macOS 上執行 Linux container 實質依賴底層 Linux VM（daemon 生命週期與外部相依成本）；無法直接執行只支援 macOS 的原生建置／測試目標；引入 OS 跨平台行為差異風險 |
| **C. 輕量 MicroVM / Hypervisor（Virtualization.framework / VM）** | 硬體虛擬化邊界、獨立客體核心、獨立虛擬網路裝置（可完全斷網）與拋棄式磁碟映像 | 核心級、網路、憑證與資源隔離最強；可徹底避免宿主核心與 Keychain 暴露 | 映像檔製作、快取維護、啟動／回收與跨架構相容性工程複雜度最高；且 Apple `Virtualization.framework` 的 macOS guest 僅支援 Apple Silicon，而專案目前包含 Intel Mac（`macos-15-intel`）考量，若選 VM 需明確區分 Linux guest 與 macOS guest 之硬體條件 |

### 初步建議方向（供 owner 立項時裁決）

- 若未來外部 repo **以 cross-platform／Linux 工具鏈為主**，優先評估 **B（無網 OCI container + 最小掛載）** 或 **C（Linux microVM）**。
- 若必須執行 **macOS 原生測試目標** 且無法接受 Linux guest，則需在立項時明確比較 **A（`sandbox-exec` 作為縱深防禦、但不可宣稱為不受信任惡意程式完整沙箱）** 與 **C（Apple Silicon 上之 macOS VM）** 的可行邊界。

---

## 4. 網路與憑證隔離最低要求

無論選用何種隔離技術，對不受信任外部 repo 皆須滿足：

1. **預設零網路（Default-Deny Network）**：runner 執行期間停用一切對外 TCP/UDP/DNS 連線（含 loopback 連回宿主開發服務／Wails／local broker socket）。若未來需要依賴套件，須由預先填充且經雜湊驗證的離線快取唯讀掛載提供，不得在執行測試時連網下載。
2. **零憑證繼承（Zero Credential Exposure）**：
   - 不轉發 SSH agent socket（`SSH_AUTH_SOCK`）、`~/.ssh`、`~/.git-credentials`、`~/.netrc`、`~/.aws`、`~/.config/gh` 或任何 provider API token。
   - 不掛載 macOS Keychain 或宿主使用者 `$HOME`。
   - Git worktree／snapshot 匯入沙箱前，剝除遠端認證 URL（含 embedded credentials）與可能觸發宿主執行之 git hooks／filter／`core.fsmonitor`／`alias` 設定。
3. **單向唯讀輸入＋受控輸出**：沙箱只能讀取指定 commit snapshot，產出僅限限定大小之 stdout/stderr 與指定產物，且回到宿主後仍須經過既有 digest／CAS 驗證。

---

## 5. 退出條件（Exit Criteria）

只有下列全部條件成立，才可由「明文拒絕外部目標」進入「受控沙箱試點／啟用」：

1. **Owner 正式立項與技術核准**：owner 正式核准 `D3` sandbox 提案、目標平台範圍（Linux guest vs macOS 原生）與隔離技術選型。
2. **契約對齊審查**：確認是否需要修改 `EvidenceRun`／`RunnerVersion` 或新增沙箱 provenance 欄位；若有，須依 `external-references.md` §0 另案完成契約變更核准。
3. **負面控制與逃逸測試通過**：實作並通過自動化測試，明確驗證：
   - 外連網路請求失敗（TCP/DNS/HTTP 皆阻斷）；
   - 宿主憑證目錄、`SSH_AUTH_SOCK` 與環境變數不可讀；
   - Symlink 逃逸、路徑穿越與 git hook／config 注入遭阻擋；
   - 超時／超量後無殘留行程與殘留暫存掛載。
4. **D4 資源上限配合**：整合 D4 admission control 之併行度與資源配額（且上限數值已經 owner 裁決）。
5. **在未通過 1–4 前**：`internal/gatepolicy/tca.go` 之 `ErrUntrustedTarget` 拒絕機制與測試維持強制生效，不得停用或降級。
