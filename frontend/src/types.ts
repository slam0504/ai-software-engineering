import type { evidence, escalation, main } from '../wailsjs/go/models'

// Envelope v1（M1 凍結契約）：欄位名對齊 Go contract.Envelope 的 json tag。
export interface Usage { input_tokens: number; output_tokens: number; cached_input_tokens?: number }
export interface ApprovalBinding { kind: string; role?: string; ref: string; digest: string }
export interface Envelope {
  event_id: string; ts: string; provider: string; session_id?: string; role?: string
  task_id?: string; kind: string; text?: string; thinking?: string; is_error?: boolean
  cost_usd?: number; usage?: Usage; usage_semantics?: string; state?: string
  error?: string; raw?: unknown
  // M2 Stage A：scope/purpose 分流用（§3.4c）＋ gate/assist payload 欄位
  scope?: string; bindings?: ApprovalBinding[]; payload?: unknown
  correlation_id?: string; purpose?: string
  // M3b §3.1.5：conversation lane 的 host-side session identity。session store
  // 依它路由到 per-WSID lane（workspace lane 的事件維持空值）。
  workspace_session_id?: string
}
// gate.ts 的 projection entry（Task 14 console 消費）
export interface GateEntry {
  approval_id: string; state: string; gate?: string; subject?: string
  bindings?: ApprovalBinding[]; base_commit?: string; terminal_cause?: string
}
// GateDecisionContext 回傳的單一 task risk 列（Task 15，committed plan，唯讀）
export interface GateDecisionTask {
  task_id: string; title: string; minimum_risk_tier: string; planner_risk_tier: string
}
// GateDecide 第四參數的元素形狀——逐字鏡射 wailsjs gate.RiskSelection（PascalCase，
// 無 json tag 的 Go struct 直出，非 snake_case）
export interface RiskSelection {
  TaskID: string; SelectedRiskTier: string; OverrideReason: string
}
export interface ChatItem { role: 'user' | 'assistant'; text: string; thinking: string; streaming: boolean }
export interface TimelineItem { env: Envelope; group?: number }
// EvidenceCommitCandidates 回傳的單一候選（Task 22，main.CommitInfo 的
// snake_case-free 手動鏡射——CommitInfo 本身只有 oid/subject 兩個欄位，
// 不像 EvidenceRun 有 19 個欄位，值得直接手鏡射而非 import wailsjs 型別）。
export interface CommitCandidate { oid: string; subject: string }
// Bindings：session store（stores/session.ts）唯一消費的形狀——只有
// StartSession／SendMessage，維持原樣不擴大（session.test.ts 的 mock 只給這兩
// 個欄位，見 EvidenceBindings 的分離理由）。
//
// M3b Task 26 原子切換：第一參數由 provider 改為 **WSID**。型別同為 string，
// 編譯器擋不住傳錯，守門因此在 bindings.test.ts（轉發順序）與 Go 端的
// TestExportedBindingsAddressByWSID（provider 名稱一律 ErrSessionNotFound）。
export interface Bindings {
  StartSession(wsid: string, prompt: string, resume: string, recordCase: string,
    taskLabel: string, approvalPolicy: string): Promise<void>
  SendMessage(wsid: string, prompt: string): Promise<void>
  // EndSession：Task 28 新增，**optional**——store 自己的 actions 仍只消費上面兩個
  // （不擴大既有「唯一消費」的宣稱）。DualPane 的 focused-pane End 控制項需要走
  // 同一個 s.setBindings() 注入路徑（測試才能只 mock s.bindings、不必另開一份
  // wailsjs module mock），因此掛在這裡；optional 讓既有 okBindings() 等字面量
  // 不必補欄位。
  EndSession?(wsid: string): Promise<void>
  // LoadTurnsBefore：Task 29 新增，**optional**（同 EndSession 的理由）——
  // session store 的 pin()／loadOlder() 是本 task 起唯一真正呼叫它的地方
  // （§3.8 lazy load／向上分頁）。optional 讓既有大量沒帶這個欄位的 bindings
  // 字面量（okBindings()／mockBindings() 等）不必補；store 端一律用
  // `this.bindings?.LoadTurnsBefore` 呼叫，沒提供時退回 Task 26 之前的行為
  // （空殼 view，不拋錯）。簽章逐字鏡射 TurnWindowBindings。
  LoadTurnsBefore?(wsid: string, beforeEventID: string, n: number): Promise<Envelope[]>
  // SetPaneLayout：pane pins／focused pane 的 durable 寫入（§3.2.1 白名單）。
  // **optional**（同 EndSession／LoadTurnsBefore 的理由）——session store 的
  // persistLayout() 是唯一呼叫端，沒提供時（dev 未 setBindings、既有測試的
  // bindings 字面量）靜默跳過持久化、其餘釘選行為完全不變。
  SetPaneLayout?(pins: string[], focused: string): Promise<void>
}
// PaneLayoutInfo：PaneLayout() 的結果（逐字鏡射 Go 的 main.PaneLayout json
// tag）。pins 固定兩格、空字串＝該 pane 沒有釘選；focused 是 pins 其中一個
// WSID，或空字串＝focused pane 目前是空的。Go 端已濾掉 tombstone／不存在的
// WSID（見 App.PaneLayout doc），前端不必再判斷 registry 語意。
export interface PaneLayoutInfo { pins: string[]; focused: string }
// PaneLayoutBindings：§3.2.1／§3.8 的 pane 釘選持久化——讀（啟動重建兩個釘選
// pane 的唯一輸入）與寫（使用者釘選／切焦點）。獨立成一個介面，理由同
// WorkspaceSessionBindings：session store 只從 Bindings 取用 SetPaneLayout，
// 讀取端在 App.vue 的 onMounted。
export interface PaneLayoutBindings {
  PaneLayout(): Promise<PaneLayoutInfo>
  SetPaneLayout(pins: string[], focused: string): Promise<void>
}
// SessionLifecycleBindings：以 WSID 定址的其餘 lifecycle 入口（Task 26 一併
// 切換）。與 Bindings 分開的理由同 EvidenceBindings：session store 的 mock 只
// 需要 StartSession／SendMessage 兩個欄位。
export interface SessionLifecycleBindings {
  EndSession(wsid: string): Promise<void>
  NewSession(wsid: string): Promise<void>
  TerminateSession(wsid: string): Promise<void>
}
// SessionInfo：ListSessions 的單筆結果（逐字鏡射 Go 的 main.SessionInfo json
// tag）。registry 是「有哪些 session」的權威，available 反映 Manager 是否真的
// 能定址它——false 時 UI 顯示為不可操作，而不是把它藏起來。
export interface SessionInfo {
  wsid: string; provider: string; task_label: string
  resume_session_id: string; created_at: string
  available: boolean
  // state：reducer 的 SessionState（idle／waiting／streaming／tool_running／
  // awaiting_approval／retrying／done／failed），與 conversation lane 的
  // state_change envelope **同一個 reducer、同一個值域**——不是 Manager 內部的
  // slot phase（starting／active／ending，沒有對外出口）。同源是 store 可以直接
  // 覆寫 SessionMeta.state 的理由。
  state: string
  task_run_id?: string
  snapshot_digest?: string
}
// WorkspaceSessionBindings：M3b Task 4 純新增的 CreateSession——回傳新 session
// 的 WSID。獨立於 Bindings（session store 用）之外，理由同 EvidenceBindings：
// session store 目前只消費 StartSession／SendMessage，其 test mock 也只給這兩個
// 欄位；WSID 化的 store 切換是 Task 26 的原子改動，這裡不提前擴大 Bindings。
export interface WorkspaceSessionBindings {
  CreateSession(provider: string, taskLabel: string): Promise<string>
  // ListSessions：M3b Task 26——前端 session 清單的唯一來源（registry live
  // entries ＋ slot 可解析性）。
  ListSessions(): Promise<SessionInfo[]>
  // RemoveSession：M3b Task 22 純新增——使用者明確移除（tombstone，§3.6.1），
  // 與 CreateSession 同一群組。
  RemoveSession(wsid: string): Promise<void>
}
// CodexRecordingBindings：M3b Task 13 純新增的 RecoverCodexRecording——§3.4.6
// recorder error latch 的 in-process 復原入口（latch 期間新 Codex session 被拒，
// 這是唯一的解除路徑）。獨立成一個介面，理由同 WorkspaceSessionBindings：
// session store 不消費它，UI 接線是後續 task 的事，這裡不提前擴大 Bindings。
export interface CodexRecordingBindings {
  RecoverCodexRecording(): Promise<void>
}
// TurnWindowBindings：M3b Task 20 純新增的 LoadTurnsBefore——§3.8 的視窗化載入
// 與向上分頁。beforeEventID 為空＝尾端視窗（最近 n 個完整 turn ＋未結束的目前
// turn）；帶 cursor＝該 turn 之前的 n 個完整 turn。回傳 Envelope[]，但 pane 的
// lazy load 接線是 Task 29 的事，這裡同樣不提前擴大 Bindings。
export interface TurnWindowBindings {
  LoadTurnsBefore(wsid: string, beforeEventID: string, n: number): Promise<Envelope[]>
}
// EvidenceBindings：Task 22 TCA workspace 六個多參數 Go 綁定——同 SendMessage
// 的既定教訓（M1.5 review P1-1），每個 adapter 都逐參數轉發，順序鎖在
// bindings.test.ts。獨立於 Bindings（session store 用）之外，makeBindings()
// 回傳的物件同時滿足兩者，但 App.vue 把這六個方法個別當 prop 傳給
// TcaWorkspace／GateConsole／EvidenceDetail，不整包依賴 session 的
// Bindings 形狀。
export interface EvidenceBindings {
  RegisterMutation(taskRef: string, patch: string): Promise<string>
  RunEvidence(expectedGate2ApprovalID: string, planID: string, taskID: string,
    testCommit: string, kind: string, mutationID: string): Promise<string>
  EvidenceGet(evidenceID: string): Promise<evidence.EvidenceRun>
  SubmitTestContract(planID: string, taskID: string, testCommit: string,
    expectedRedID: string, negativeControlID: string, mutationID: string): Promise<string>
  ValidateTestCommit(planID: string, taskID: string, testCommit: string): Promise<void>
  EvidenceCommitCandidates(planID: string): Promise<CommitCandidate[]>
}
// EscalationBindings：Task 25 EscalationInbox 四個綁定——同 EvidenceBindings
// 的既定教訓，逐參數轉發、順序鎖在 bindings.test.ts。
export interface EscalationBindings {
  EscalationList(): Promise<escalation.Entry[]>
  EscalationCreate(sourceRef: string, blockScope: string, summary: string): Promise<string>
  EscalationAck(id: string): Promise<void>
  EscalationResolve(id: string, resolution: string, reason: string): Promise<void>
}
// WorkspaceConfirmationBindings：B4 的兩個綁定。ConfirmWorkspace 的唯一參數必須是
// WorkspaceConfirmationStatus 回傳的 workspace 原始字串（逐參數轉發鎖在 bindings.test.ts）。
export interface WorkspaceConfirmationBindings {
  WorkspaceConfirmationStatus(): Promise<main.WorkspaceConfirmationInfo>
  ConfirmWorkspace(expectedPath: string): Promise<void>
}
// ReadyBindings：B3b-ready 的前端就緒確認綁定（不進 startupSafeBindings）。
export interface ReadyBindings {
  ReadyAck(): Promise<void>
}
// C1c：TaskRun／Implementation Evidence／Gate 3／Audit／Admission DTO 與綁定（鏡射 app_taskrun.go）
export interface TaskRunCreateSpec {
  plan_id: string
  task_id: string
  gate1_approval_id?: string
  gate2_approval_id?: string
  tca_approval_id?: string
  selected_risk_tier?: string
  permission_manifest_digest?: string
  expected_red_id?: string
  expected_red_digest?: string
  negative_control_id?: string
  negative_control_digest?: string
  oracle_surface_digest?: string
  test_commit?: string
  prompt?: string
  record_case?: string
}
export interface TaskRunStartResult {
  task_run_id: string
  snapshot_digest: string
  wsid: string
  plan_id: string
  task_id: string
}
export interface TaskRunSummary {
  task_run_id: string
  state: string
  plan_id: string
  task_id: string
  wsid?: string
  snapshot_digest: string
  selected_risk_tier: string
  permission_manifest_digest: string
  oracle_surface_digest: string
  test_commit: string
  implementation_base_commit: string
  gate1_approval_id: string
  gate2_approval_id: string
  tca_approval_id: string
  gate3_approval_id?: string
  created_at: string
  bound_at?: string
  terminal_at?: string
  terminal_reason?: string
  stale_cause?: string
  latched?: boolean
  pending_completed?: boolean
}
export interface TaskRunStaleResult {
  task_run_id: string
  wsid?: string
  cause: string
  owner: string
  runtime_frozen: boolean
  gate_reconciled: boolean
  task_run_appended: boolean
}
export interface ImplementationEvidence {
  schema_version: number
  evidence_id: string
  task_run_id: string
  kind: string
  plan_commit: string
  base_commit: string
  head_commit: string
  executable: string
  argv: string[]
  cwd: string
  exit_code: number
  stdout_digest: string
  stderr_digest: string
  started_at: string
  finished_at: string
  result: string
}
export interface Gate3PRInput {
  task_run_id: string
  owner?: string
  repo?: string
  head_branch: string
  base_branch: string
  title?: string
  body?: string
}
export interface Gate3PRResult {
  owner: string
  repo: string
  pr_number: number
  head_oid: string
  base_oid: string
  state: string
}
export interface Gate3CheckItem {
  context: string
  run_name?: string
  run_id?: number
  head_sha?: string
  status: string
  conclusion?: string
}
export interface Gate3ReviewItem {
  reviewer_login: string
  permission: string
  review_id: number
  state: string
  reviewed_head_sha: string
  submitted_at: string
}
export interface Gate3Preview {
  task_run_id: string
  owner: string
  repo: string
  pr_number: number
  pr_state: string
  promotion_head: string
  main_base: string
  oracle_surface_digest: string
  required_check_digest?: string
  provenance_digest?: string
  ready: boolean
  issues?: string[]
  checks?: Gate3CheckItem[]
  reviews?: Gate3ReviewItem[]
  evidence?: ImplementationEvidence[]
  required_check_manifest_err?: string
  provenance_err?: string
}
export interface Gate3SubmitInput {
  task_run_id: string
  pr_number: number
  owner?: string
  repo?: string
}
export interface AuditVerifyResult {
  valid: boolean
  total_lines: number
  legacy_lines: number
  chained_lines: number
  first_chained_line: number
  last_seq: number
  last_hash: string
  error?: string
}
export interface AdmissionUsageWarning {
  metric: string
  status: string
  current: number
  threshold: number
  message: string
}
export interface AdmissionUsage {
  cpu_percent: number
  cpu_status: string
  rss_bytes: number
  rss_status: string
  source?: string
  warnings?: AdmissionUsageWarning[]
  unknown_metrics?: string[]
  partial_metrics?: string[]
  evaluated_at?: string
}
export interface AdmissionSnapshot {
  active_by_provider: Record<string, number>
  parked_by_provider: Record<string, number>
  active_evidence_slots: number
  last_usage?: AdmissionUsage
}
export interface TaskRunBindings {
  StartTaskRunSession(spec: TaskRunCreateSpec): Promise<TaskRunStartResult>
  ResumeTaskRunSession(wsid: string, prompt: string, recordCase: string): Promise<TaskRunStartResult>
  ListTaskRuns(): Promise<TaskRunSummary[]>
  GetTaskRun(taskRunID: string): Promise<TaskRunSummary>
  DetectTaskRunStale(): Promise<TaskRunStaleResult[]>
  RunImplementationEvidence(taskRunID: string, headRef: string): Promise<ImplementationEvidence>
  ListImplementationEvidence(taskRunID: string): Promise<ImplementationEvidence[]>
  EnsureTaskRunPullRequest(input: Gate3PRInput): Promise<Gate3PRResult>
  GetGate3Preview(taskRunID: string, prNumber: number, owner: string, repo: string): Promise<Gate3Preview>
  SubmitGate3(input: Gate3SubmitInput): Promise<string>
  VerifyAuditLog(): Promise<AuditVerifyResult>
  AdmissionStatus(): Promise<AdmissionSnapshot>
}
