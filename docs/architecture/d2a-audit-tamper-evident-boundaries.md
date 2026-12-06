# D2a Audit Tamper-Evident Mechanism & Claim Boundaries

> 對應票號：`docs/architecture/pre-m4-readiness-backlog.md` §軌道 D **`D2a`**（lines 429–433）
> 參考對照：`docs/architecture/external-references.md` §2.4（歷史追溯與防竄改屬兩個不同問題）
> 狀態：**工程實作完成（`internal/audit`）；宣稱邊界待 owner 確認**（`依賴／裁決：技術選型可工程判斷；宣稱邊界需 owner 確認`）

---

## 1. 背景與技術選型（Personal-Use Minimal Set）

既有的 workspace `audit.jsonl`（見 `app.go` 之 `a.audit`／`a.auditErr`）依賴應用程式的 `O_APPEND` 寫入規約，只能稱作「可追溯、可重建」，在檔案於 app 外被編輯、刪行或調換順序時無法自動偵測。

依 `D2a` 驗收條件與個人本機單人定位（決策 #1），本實作選擇「**無金鑰（unkeyed）SHA-256 逐行雜湊鏈 + 舊歷史前綴相容 + 可選外部 Checkpoint Manifest**」作為最小可行集合，實作於純 Go 標準函式庫套件 [`internal/audit/chain.go`](../../internal/audit/chain.go)：

1. **向後相容 JSONL Envelope**：
   - 每筆 chained 紀錄保留既有 top-level 欄位（`ts`、`kind`、`data` 或既有的 event JSON 物件欄位），僅在同一 JSON 物件加入四個 top-level 欄位：
     - `chain_v`: `1`
     - `chain_seq`: 由 `1` 起算的單調遞增序號（`uint64`）
     - `prev_hash`: 第 1 筆固定為 `"sha256:genesis"`；第 `N > 1` 筆為前一筆之 `entry_hash`
     - `entry_hash`: `"sha256:" + hex(sha256(canonical_json(object without entry_hash)))`
   - 既有的稽核讀取器與測試（例如解析 `ts`/`kind`/`data` 或比對 `"kind":"..."`）維持 100% 相容。
2. **Canonical 雜湊計算與嚴格解析**：
   - 使用 `json.NewDecoder` + `UseNumber()` 嚴格解析每一行 JSON 物件，拒絕重複 key、非物件 JSON、空白行、trailing bytes、過深巢狀與非整數 `chain_v`／`chain_seq`。
   - 移除 `entry_hash` 後以確定性鍵序（Go `encoding/json` map key lexicographical order）重新序列化並計算 SHA-256。
3. **舊檔前綴相容（Legacy Prefix Compatibility）**：
   - 允許現有 `audit.jsonl` 在檔案開頭保有 `N >= 0` 筆未啟鏈的 legacy JSONL 物件行；跨重啟使用 `ResumeChainFromFile` 時**不重寫既有歷史**，直接自最後狀態續接（若全為 legacy 行，則於下一筆以 `chain_seq = 1`、`prev_hash = "sha256:genesis"` 啟鏈）。
   - **一旦啟鏈後，鏈中或鏈尾不得再出現未帶完整 4 個 chain 欄位的紀錄**，否則驗證於該行立即 fail closed（`ErrUnchainedAfterChainStart`／`ErrInvalidChain`）。
4. **可選 Checkpoint Manifest（`Checkpoint`）**：
   - 結構體包含 `checkpoint_v`、`last_seq`、`last_hash`、`line_count`、`computed_at`（UTC `RFC3339Nano`）。
   - 提供精確尖端比對（`VerifyFileWithCheckpoint`／`VerifyAgainstCheckpoint`）與單調歷史錨點比對（`VerifyFileWithAnchor`／`VerifyReaderWithAnchor`），供使用者或外部工具將已驗證尖端錨定至獨立保存位置。

---

## 2. 宣稱邊界（Claim Boundaries — 須 Owner 確認）

### 2.1 本機制可偵測／保護的威脅面（What It Protects Against）

在 **chain 啟始（`chain_seq >= 1`）之後**：

1. **事後局部內容竄改（Post-Hoc Payload Edits）**：修改任何 chained 紀錄中的欄位值、增刪欄位或單一位元組變更，皆會導致 canonical `entry_hash` 不符並回報確切行號（1-based）。
2. **中段／首筆紀錄刪除（Mid-Chain / Head Deletion）**：刪除鏈中任一筆或首筆 chained 紀錄，會立即觸發 `chain_seq` 斷號與 `prev_hash` 斷鏈錯誤。
3. **紀錄順序調換（Line Reordering）**：交換任兩筆 chained 紀錄的位置，會導致 `chain_seq` 與 `prev_hash` 雙重驗證失敗。
4. **偽造或截斷雜湊值（Forged / Truncated Hashes）**：不符 `sha256:<64 lowercase hex>` 格式或與內容不符的 `entry_hash`／`prev_hash` 會被 fail closed 拒絕。
5. **啟鏈後注入未受保護紀錄（Post-Chain Un-Chained Injection）**：在 chain 已開始後於中段或尾端插入一般未啟鏈 JSONL 行、半套 chain 欄位（如刻意刪去 `entry_hash` 偽裝 legacy 行）、空白行或無效 JSON，皆會於確切行號失敗。
6. **搭配獨立保存的 `Checkpoint` 時的尾端截斷與歷史分叉（Tail Truncation / Fork with External Checkpoint）**：若將 `Checkpoint` 獨立保存於未與日誌同時被篡改的位置，`VerifyFileWithCheckpoint`（精確尖端）與 `VerifyFileWithAnchor`（允許後續合法追加）皆可偵測尾端遭截斷或從頭重算的歷史替換。

### 2.2 本機制不宣稱／無法防止的威脅面（What It Does NOT Protect Against）

依 `pre-m4-readiness-backlog.md` §D2a 要求，明確列舉**不納入宣稱**的項目：

1. **無外部 Checkpoint 時的尾端截斷（Unanchored Tail Truncation）**：
   - 若攻擊者只從檔案尾端刪除最後 `K` 筆 chained 紀錄，剩餘的前綴本身仍是一條從 `sha256:genesis` 出發的合法 hash chain。
   - **對策邊界**：單靠本地 `audit.jsonl` 本身無法偵測純尾端截斷；必須依賴獨立保存的 `Checkpoint` 才能抓出截斷。
2. **取得整檔後的從頭重算（Full-File Rewrite + Recompute from Genesis）**：
   - 本機制為個人本機定位，刻意不引入本地私鑰管理、HSM 或外部公證服務（無金鑰 SHA-256）。
   - 任何具備本地檔案寫入權限且不需保留既有外部 checkpoint 的行為者，皆可修改第 `chain_seq = 1` 筆以後的內容並重算整條後續 hash chain。
3. **啟鏈前的 Legacy Un-Chained 前綴竄改（Pre-Chain Legacy Prefix Edits）**：
   - 為了在不重寫舊檔的前提下相容既有 `audit.jsonl`，位於第一筆 `chain_seq = 1` 之前的 legacy JSONL 行不在雜湊鏈涵蓋範圍內。
   - 只要 legacy 前綴維持合法 JSON 物件格式，事後改寫、刪除或重新排序 legacy 行不會被本 hash chain 偵測；啟鏈點本身（第一筆 chained 紀錄）由 `VerifyResult.LegacyLines` 與 `FirstChainedLine` 明示揭露，避免「全檔未保護卻誤以為受保護」的假象（`AllLegacy() == true` 時代表該檔 0 筆受保護）。
4. **單人本機 OS／Root 層級攻破或同時竄改本地 Checkpoint**：
   - 在本機個人信任邊界（#1／#7）下，若作業系統／root 帳號已被控制，且 `Checkpoint` 檔案與 `audit.jsonl` 位於同一受控磁碟目錄，攻擊者可同時改寫兩者。
5. **非 `D2a` 範圍之議題**：
   - **寫入前真實性**：hash chain 僅證明紀錄寫入 `audit.jsonl` 後未被局部破壞，無法驗證應用程式進程本身在寫入當下所觀察的事實是否正確。
   - **歷史追溯與保留／刪除政策**：歷史事實重現需求見 `external-references.md` §2.4；audit／wire log／prompt 的保存年限、遮蔽（redaction）、匯出與刪除屬於 **`D2b`**（`政策內容需 owner 裁決`），不在本機制範圍內。

---

## 3. `*App` 整合與公開 API 摘要

本機制已於 `app.go`、`app_lifecycle.go` 及 `app_taskrun.go` 完成接線整合（`openStateWriters` 啟動階段驗證既有 `audit.jsonl` 並初始化 `auditChain`、`a.audit`／`a.auditErr`／`auditWriter` 皆透過 `ChainWriter` 寫入並於寫入失敗或斷鏈時 fail closed、Wails binding `VerifyAuditLog` 供前端查詢驗證結果），使用的公開介面如下：

- `ResumeChainFromFile(path string) (*ChainWriter, VerifyResult, error)`：於 `openStateWriters` 啟動階段驗證既有 `audit.jsonl` 並取得可無縫續寫的 `ChainWriter`（檔案不存在或純 legacy 檔亦可安全初始化；若檔案已遭破壞則 fail closed）。
- `(*ChainWriter).AppendEvent(w io.Writer, kind string, data any) (EntryMeta, error)`：對應 `a.audit` / `a.auditErr`，在寫入成功後才推進序列與 tip hash。
- `(*ChainWriter).AppendJSON(w io.Writer, rawJSON []byte) (EntryMeta, error)`：供需要直接寫入既定 JSON 物件行的路徑使用（例如 broker audit line）。
- `AppendChainedJSONL(w io.Writer, prevSeq uint64, prevHash string, payload []byte) (EntryMeta, error)`：無狀態單行寫入輔助函式。
- `VerifyFile(path string) (VerifyResult, error)` / `VerifyReader(r io.Reader) (VerifyResult, error)`：完整驗證並回報 `LegacyLines`、`ChainedLines`、`LastSeq`、`LastHash` 及精確行號錯誤 `*VerifyError`。
- `NewCheckpoint` / `WriteCheckpointFile` / `ReadCheckpointFile` / `VerifyFileWithCheckpoint` / `VerifyFileWithAnchor`：可選尖端與歷史錨點驗證輔助。

---

## 4. Owner 確認檢核表（Owner Confirmation Sign-Off）

請 owner 確認以下 `D2a` 宣稱邊界是否核准作為專案正式對外／對內規格宣稱：

- [ ] 同意「**可稱局部防竄改（tamper-evident against post-chain local edits / deletions / reorderings / un-chained injections）**」，但**不得宣稱「絕對不可竄改（tamper-proof）」**。
- [ ] 同意個人定位下採**無金鑰 SHA-256 鏈 + 可選 Checkpoint Manifest**，接受「無外部 checkpoint 時無法偵測尾端截斷」與「具寫入權限者可從 genesis 重算整鏈」兩項邊界。
- [ ] 同意 **legacy un-chained 前綴不重寫歷史** 之相容策略，並接受 `FirstChainedLine` 之前的歷史行不在雜湊鏈保護範圍內（驗證輸出明確區分 `LegacyLines` 與 `ChainedLines`）。
