import { describe, expect, it, vi } from 'vitest'

const h = vi.hoisted(() => ({
  StartSession: vi.fn(async (..._a: string[]) => {}),
  SendMessage: vi.fn(async (..._a: string[]) => {}),
  CreateSession: vi.fn(async () => 'wsid-1'),
  RemoveSession: vi.fn(async () => {}),
  EndSession: vi.fn(async () => {}),
  NewSession: vi.fn(async () => {}),
  TerminateSession: vi.fn(async () => {}),
  ListSessions: vi.fn(async () => []),
  RecoverCodexRecording: vi.fn(async () => {}),
  LoadTurnsBefore: vi.fn(async () => []),
  PaneLayout: vi.fn(async () => ({ pins: ['', ''], focused: '' })),
  SetPaneLayout: vi.fn(async () => {}),
  RegisterMutation: vi.fn(async () => 'mutation-id'),
  RunEvidence: vi.fn(async () => 'evidence-id'),
  EvidenceGet: vi.fn(async () => ({})),
  SubmitTestContract: vi.fn(async () => 'approval-id'),
  ValidateTestCommit: vi.fn(async () => {}),
  EvidenceCommitCandidates: vi.fn(async () => []),
  EscalationList: vi.fn(async () => []),
  EscalationCreate: vi.fn(async () => 'esc-id'),
  EscalationAck: vi.fn(async () => {}),
  EscalationResolve: vi.fn(async () => {}),
  WorkspaceConfirmationStatus: vi.fn(async () => ({ required: false, confirmed: false, workspace: '/w', source: 'env', reasons: [] })),
  ConfirmWorkspace: vi.fn(async (..._a: string[]) => {}),
  ReadyAck: vi.fn(async () => {}),
  StartTaskRunSession: vi.fn(async () => ({ task_run_id: 'TR-1', snapshot_digest: 'sha256:s', wsid: 'w1', plan_id: 'P1', task_id: 'T1' })),
  ResumeTaskRunSession: vi.fn(async () => ({ task_run_id: 'TR-1', snapshot_digest: 'sha256:s', wsid: 'w1', plan_id: 'P1', task_id: 'T1' })),
  ListTaskRuns: vi.fn(async () => []),
  GetTaskRun: vi.fn(async () => ({ task_run_id: 'TR-1', state: 'bound' })),
  DetectTaskRunStale: vi.fn(async () => []),
  RunImplementationEvidence: vi.fn(async () => ({ evidence_id: 'EV-1', result: 'passed' })),
  ListImplementationEvidence: vi.fn(async () => []),
  EnsureTaskRunPullRequest: vi.fn(async () => ({ owner: 'o', repo: 'r', pr_number: 1, head_oid: 'h', base_oid: 'b', state: 'open' })),
  GetGate3Preview: vi.fn(async () => ({ task_run_id: 'TR-1', pr_number: 1, ready: true })),
  SubmitGate3: vi.fn(async () => 'G3-1'),
  VerifyAuditLog: vi.fn(async () => ({ valid: true, total_lines: 0 })),
  AdmissionStatus: vi.fn(async () => ({ active_by_provider: {}, parked_by_provider: {}, active_evidence_slots: 0 })),
}))
vi.mock('../../wailsjs/go/main/App', () => h)

import { makeBindings } from './bindings'

// P1 迴歸：adapter 必須逐參數轉發——單參數版本會把第一參數送成訊息內容
describe('production bindings adapter', () => {
  // M3b Task 26 原子切換：第一參數由 provider 改為 WSID。這條守的是「轉發的
  // 就是呼叫端給的那個 WSID」，並明確排除誤傳 provider 名稱。
  it('WSID 取代 provider 作為第一參數——不得誤傳 provider', async () => {
    const b = makeBindings()
    await b.SendMessage('01JWSIDABC', 'text')
    const [first] = vi.mocked(h.SendMessage).mock.calls.at(-1)!
    expect(first).toBe('01JWSIDABC')
    expect(['claude', 'codex']).not.toContain(first)
  })

  it('forwards both SendMessage arguments positionally', async () => {
    const b = makeBindings()
    await b.SendMessage('w1', 'the real message')
    expect(h.SendMessage).toHaveBeenCalledWith('w1', 'the real message')
    await b.SendMessage('w2', 'second round')
    expect(h.SendMessage).toHaveBeenCalledWith('w2', 'second round')
  })

  it('StartSession／EndSession 逐參數轉發且第一參數為 WSID', async () => {
    const b = makeBindings()
    await b.StartSession('w1', 'prompt', 'resume-id', 'case', 'label', 'untrusted')
    expect(h.StartSession).toHaveBeenCalledWith('w1', 'prompt', 'resume-id', 'case', 'label', 'untrusted')
    await b.EndSession('w1')
    expect(h.EndSession).toHaveBeenCalledWith('w1')
  })

  it('NewSession／TerminateSession 以 WSID 定址', async () => {
    const b = makeBindings()
    await b.NewSession('w1')
    expect(h.NewSession).toHaveBeenCalledWith('w1')
    await b.TerminateSession('w2')
    expect(h.TerminateSession).toHaveBeenCalledWith('w2')
  })

  it('ListSessions 轉發至 Go 綁定（前端 session 清單的唯一來源）', async () => {
    const b = makeBindings()
    await b.ListSessions()
    expect(h.ListSessions).toHaveBeenCalledWith()
  })

  // M3b Task 4：CreateSession 是純新增的多參數綁定，同一教訓套用。
  it('CreateSession 逐參數轉發', async () => {
    const b = makeBindings()
    await b.CreateSession('claude', 'my-task')
    expect(h.CreateSession).toHaveBeenCalledWith('claude', 'my-task')
  })

  // M3b Task 22：RemoveSession 逐參數轉發——purely additive binding。
  it('RemoveSession 逐參數轉發', async () => {
    const b = makeBindings()
    await b.RemoveSession('w1')
    expect(h.RemoveSession).toHaveBeenCalledWith('w1')
  })

  // M3b Task 13：RecoverCodexRecording 無參數，仍要鎖「adapter 真的打到 Go 綁定」
  // ——§3.4.6 的 latch 只有這條路徑能解除，adapter 接錯就是永久 degraded。
  it('RecoverCodexRecording 轉發至 Go 綁定', async () => {
    const b = makeBindings()
    await b.RecoverCodexRecording()
    expect(h.RecoverCodexRecording).toHaveBeenCalledWith()
  })

  // M3b Task 20：LoadTurnsBefore 是 §3.8 的視窗化載入／向上分頁，三個參數且
  // 順序（wsid, beforeEventID, n）不能互換——把 cursor 與 wsid 對調會安靜地
  // 回一個空頁，UI 只會看起來「沒有更舊的訊息」。
  it('LoadTurnsBefore 逐參數轉發', async () => {
    const b = makeBindings()
    await b.LoadTurnsBefore('w1', 'e100', 20)
    expect(h.LoadTurnsBefore).toHaveBeenCalledWith('w1', 'e100', 20)
    await b.LoadTurnsBefore('w2', '', 20)
    expect(h.LoadTurnsBefore).toHaveBeenCalledWith('w2', '', 20)
  })

  // owner review 修正 3（§3.2.1／§3.8）：pane pins 持久化的兩個綁定。
  // SetPaneLayout 的兩個參數順序不能互換——把 focused 與 pins 對調會讓 Go 端
  // 的「focused 必須在 pins 之中」直接回錯，釘選從此每次都持久化失敗；而讀取
  // 端接錯則是重啟後兩個 pane 恆空，正是本票要修的那個缺陷本身。
  it('PaneLayout／SetPaneLayout 逐參數轉發', async () => {
    const b = makeBindings()
    await b.PaneLayout()
    expect(h.PaneLayout).toHaveBeenCalledWith()
    await b.SetPaneLayout(['w1', 'w2'], 'w2')
    expect(h.SetPaneLayout).toHaveBeenCalledWith(['w1', 'w2'], 'w2')
    await b.SetPaneLayout(['w1', ''], 'w1')
    expect(h.SetPaneLayout).toHaveBeenCalledWith(['w1', ''], 'w1')
  })

  // Task 22：TCA workspace 六個新綁定，逐一鎖參數順序與名稱——Go 測試驗不到
  // TS adapter 的轉發正確性（app_evidence_test.go 只驗 Go 端本身）。
  it('forwards both RegisterMutation arguments positionally', async () => {
    const b = makeBindings()
    await b.RegisterMutation('P1/T1', 'diff --git a/x b/x')
    expect(h.RegisterMutation).toHaveBeenCalledWith('P1/T1', 'diff --git a/x b/x')
  })

  // M3a.1 T8（§3.3.2）：換版 CAS 加了第一個參數 expectedGate2ApprovalID——
  // 同一教訓，逐參數轉發、順序鎖死。
  it('forwards all six RunEvidence arguments positionally', async () => {
    const b = makeBindings()
    await b.RunEvidence('appr-1', 'P1', 'T1', 'deadbeef', 'expected_red', '')
    expect(h.RunEvidence).toHaveBeenCalledWith('appr-1', 'P1', 'T1', 'deadbeef', 'expected_red', '')
    await b.RunEvidence('appr-1', 'P1', 'T1', 'deadbeef', 'negative_control', 'mut-1')
    expect(h.RunEvidence).toHaveBeenCalledWith('appr-1', 'P1', 'T1', 'deadbeef', 'negative_control', 'mut-1')
  })

  it('forwards the single EvidenceGet argument', async () => {
    const b = makeBindings()
    await b.EvidenceGet('ev-1')
    expect(h.EvidenceGet).toHaveBeenCalledWith('ev-1')
  })

  it('forwards all six SubmitTestContract arguments positionally', async () => {
    const b = makeBindings()
    await b.SubmitTestContract('P1', 'T1', 'deadbeef', 'red-1', 'neg-1', 'mut-1')
    expect(h.SubmitTestContract).toHaveBeenCalledWith('P1', 'T1', 'deadbeef', 'red-1', 'neg-1', 'mut-1')
  })

  it('forwards all three ValidateTestCommit arguments positionally', async () => {
    const b = makeBindings()
    await b.ValidateTestCommit('P1', 'T1', 'deadbeef')
    expect(h.ValidateTestCommit).toHaveBeenCalledWith('P1', 'T1', 'deadbeef')
  })

  it('forwards the single EvidenceCommitCandidates argument', async () => {
    const b = makeBindings()
    await b.EvidenceCommitCandidates('P1')
    expect(h.EvidenceCommitCandidates).toHaveBeenCalledWith('P1')
  })

  // Task 25：escalation 收件匣四個新綁定，同一教訓套用。
  it('forwards zero EscalationList arguments', async () => {
    const b = makeBindings()
    await b.EscalationList()
    expect(h.EscalationList).toHaveBeenCalledWith()
  })

  it('forwards all three EscalationCreate arguments positionally', async () => {
    const b = makeBindings()
    await b.EscalationCreate('P1/T1', 'gate2:P1', 'summary text')
    expect(h.EscalationCreate).toHaveBeenCalledWith('P1/T1', 'gate2:P1', 'summary text')
  })

  it('forwards the single EscalationAck argument', async () => {
    const b = makeBindings()
    await b.EscalationAck('esc-1')
    expect(h.EscalationAck).toHaveBeenCalledWith('esc-1')
  })

  it('forwards all three EscalationResolve arguments positionally', async () => {
    const b = makeBindings()
    await b.EscalationResolve('esc-1', 'fixed', 'because reasons')
    expect(h.EscalationResolve).toHaveBeenCalledWith('esc-1', 'fixed', 'because reasons')
  })

  // B4：ConfirmWorkspace 的唯一參數是 status.workspace 的原始字串——原樣轉發，不得改寫。
  it('ConfirmWorkspace 原樣轉發 expectedPath（含空白與中文）', async () => {
    const b = makeBindings()
    await b.ConfirmWorkspace('/Users/測試 user/proj ')
    expect(h.ConfirmWorkspace).toHaveBeenCalledWith('/Users/測試 user/proj ')
  })

  it('WorkspaceConfirmationStatus 轉發至 Go 綁定（無參數）並回傳其結果', async () => {
    const b = makeBindings()
    const st = await b.WorkspaceConfirmationStatus()
    expect(h.WorkspaceConfirmationStatus).toHaveBeenCalledWith()
    expect(st.required).toBe(false)
  })

  it('ReadyAck 轉發至 Go 綁定（無參數）並透傳拒絕', async () => {
    const b = makeBindings()
    await b.ReadyAck()
    expect(h.ReadyAck).toHaveBeenCalledWith()

    h.ReadyAck.mockRejectedValueOnce(new Error('audit unavailable'))
    await expect(b.ReadyAck()).rejects.toThrow('audit unavailable')
  })

  // C1c：TaskRun／Implementation Evidence／Gate 3／Audit／Admission 綁定逐參數轉發與順序鎖定
  it('forwards TaskRun and Gate 3 bindings positionally', async () => {
    const b = makeBindings()
    const spec = { plan_id: 'P1', task_id: 'T1', prompt: 'implement it' }
    await b.StartTaskRunSession(spec)
    expect(h.StartTaskRunSession).toHaveBeenCalledWith(spec)

    await b.ResumeTaskRunSession('wsid-1', 'continue', 'case-1')
    expect(h.ResumeTaskRunSession).toHaveBeenCalledWith('wsid-1', 'continue', 'case-1')

    await b.ListTaskRuns()
    expect(h.ListTaskRuns).toHaveBeenCalledWith()

    await b.GetTaskRun('TR-1')
    expect(h.GetTaskRun).toHaveBeenCalledWith('TR-1')

    await b.DetectTaskRunStale()
    expect(h.DetectTaskRunStale).toHaveBeenCalledWith()

    await b.RunImplementationEvidence('TR-1', 'refs/heads/feat')
    expect(h.RunImplementationEvidence).toHaveBeenCalledWith('TR-1', 'refs/heads/feat')

    await b.ListImplementationEvidence('TR-1')
    expect(h.ListImplementationEvidence).toHaveBeenCalledWith('TR-1')

    const prInput = { task_run_id: 'TR-1', owner: 'octo', repo: 'demo', head_branch: 'feat', base_branch: 'main', title: 'PR' }
    await b.EnsureTaskRunPullRequest(prInput)
    expect(h.EnsureTaskRunPullRequest).toHaveBeenCalledWith(prInput)

    await b.GetGate3Preview('TR-1', 42, 'octo', 'demo')
    expect(h.GetGate3Preview).toHaveBeenCalledWith('TR-1', 42, 'octo', 'demo')

    const g3Input = { task_run_id: 'TR-1', pr_number: 42, owner: 'octo', repo: 'demo' }
    await b.SubmitGate3(g3Input)
    expect(h.SubmitGate3).toHaveBeenCalledWith(g3Input)

    await b.VerifyAuditLog()
    expect(h.VerifyAuditLog).toHaveBeenCalledWith()

    await b.AdmissionStatus()
    expect(h.AdmissionStatus).toHaveBeenCalledWith()
  })
})
