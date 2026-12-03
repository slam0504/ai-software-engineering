import { flushPromises } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import TaskRunWorkspace from './TaskRunWorkspace.vue'
import { mountWithI18n } from '../test/i18n'
import type { GateEntry, Gate3Preview, ImplementationEvidence, TaskRunSummary } from '../types'

const gateEntries = (): GateEntry[] => [
  { approval_id: 'G1-1', state: 'active', gate: 'gate1', subject: 'workspace' },
  { approval_id: 'G2-1', state: 'active', gate: 'gate2', subject: 'plan:P1' },
  { approval_id: 'TCA-1', state: 'active', gate: 'test_contract_approval', subject: 'task:P1/T1' },
]

const sampleSummary = (over: Partial<TaskRunSummary> = {}): TaskRunSummary => ({
  task_run_id: '01JTR000000000000000000001',
  state: 'bound',
  plan_id: 'P1',
  task_id: 'T1',
  wsid: 'wsid-1',
  snapshot_digest: 'sha256:' + 'a'.repeat(64),
  selected_risk_tier: 'medium',
  permission_manifest_digest: 'sha256:' + 'b'.repeat(64),
  oracle_surface_digest: 'sha256:' + 'c'.repeat(64),
  test_commit: 'd'.repeat(40),
  implementation_base_commit: 'd'.repeat(40),
  gate1_approval_id: 'G1-1',
  gate2_approval_id: 'G2-1',
  tca_approval_id: 'TCA-1',
  created_at: '2026-12-01T00:00:00Z',
  ...over,
})

const sampleEvidence = (over: Partial<ImplementationEvidence> = {}): ImplementationEvidence => ({
  schema_version: 1,
  evidence_id: 'EV-IMPL-1',
  task_run_id: '01JTR000000000000000000001',
  kind: 'test_run',
  plan_commit: 'a'.repeat(40),
  base_commit: 'b'.repeat(40),
  head_commit: 'c'.repeat(40),
  executable: 'go',
  argv: ['test', './...'],
  cwd: '/tmp/wt',
  exit_code: 0,
  stdout_digest: 'sha256:' + '1'.repeat(64),
  stderr_digest: 'sha256:' + '2'.repeat(64),
  started_at: '2026-12-01T00:00:00Z',
  finished_at: '2026-12-01T00:00:01Z',
  result: 'passed',
  ...over,
})

const samplePreview = (over: Partial<Gate3Preview> = {}): Gate3Preview => ({
  task_run_id: '01JTR000000000000000000001',
  owner: 'octo',
  repo: 'demo',
  pr_number: 42,
  pr_state: 'open',
  promotion_head: 'c'.repeat(40),
  main_base: 'b'.repeat(40),
  oracle_surface_digest: 'sha256:' + 'c'.repeat(64),
  required_check_digest: 'sha256:' + 'd'.repeat(64),
  provenance_digest: 'sha256:' + 'e'.repeat(64),
  ready: true,
  checks: [{ context: 'ci/test', status: 'completed', conclusion: 'success' }],
  reviews: [{ reviewer_login: 'alice', permission: 'write', review_id: 7, state: 'APPROVED', reviewed_head_sha: 'c'.repeat(40), submitted_at: '2026-12-01T00:00:00Z' }],
  evidence: [sampleEvidence()],
  ...over,
})

function makeProps(over: Record<string, unknown> = {}) {
  return {
    entries: gateEntries(),
    startTaskRun: vi.fn(async () => ({
      task_run_id: '01JTR000000000000000000001',
      snapshot_digest: 'sha256:' + 'a'.repeat(64),
      wsid: 'wsid-1',
      plan_id: 'P1',
      task_id: 'T1',
    })),
    resumeTaskRun: vi.fn(async () => ({
      task_run_id: '01JTR000000000000000000001',
      snapshot_digest: 'sha256:' + 'a'.repeat(64),
      wsid: 'wsid-1',
      plan_id: 'P1',
      task_id: 'T1',
    })),
    listTaskRuns: vi.fn(async () => [] as TaskRunSummary[]),
    detectStale: vi.fn(async () => [] as TaskRunSummary[]),
    runImplEvidence: vi.fn(async () => sampleEvidence()),
    listImplEvidence: vi.fn(async () => [] as ImplementationEvidence[]),
    ensurePullRequest: vi.fn(async () => ({
      owner: 'octo', repo: 'demo', pr_number: 42,
      head_oid: 'c'.repeat(40), base_oid: 'b'.repeat(40), state: 'open',
    })),
    getGate3Preview: vi.fn(async () => samplePreview()),
    submitGate3: vi.fn(async () => 'G3-APPROVAL-1'),
    ...over,
  }
}

describe('TaskRunWorkspace', () => {
  it('derives active Gate 1, Gate 2, and TCA preconditions and creates a TaskRun', async () => {
    const props = makeProps()
    props.listTaskRuns
      .mockResolvedValueOnce([])
      .mockResolvedValueOnce([sampleSummary()])

    const w = mountWithI18n(TaskRunWorkspace, { props })
    await flushPromises()

    expect(w.find('[data-test=precond-gate1]').text()).toContain('G1-1')
    expect(w.find('[data-test=precond-gate2]').text()).toContain('G2-1')
    expect(w.find('[data-test=precond-tca]').text()).toContain('TCA-1')
    expect((w.find('[data-test=taskrun-plan-id]').element as HTMLInputElement).value).toBe('P1')
    expect((w.find('[data-test=taskrun-task-id]').element as HTMLInputElement).value).toBe('T1')

    await w.find('[data-test=taskrun-prompt]').setValue('implement feature')
    await w.find('[data-test=taskrun-start]').trigger('click')
    await flushPromises()

    expect(props.startTaskRun).toHaveBeenCalledWith({
      plan_id: 'P1',
      task_id: 'T1',
      gate1_approval_id: 'G1-1',
      gate2_approval_id: 'G2-1',
      tca_approval_id: 'TCA-1',
      prompt: 'implement feature',
    })
    expect(w.find('[data-test=taskrun-start-result]').text()).toContain('01JTR000000000000000000001')
    expect(w.emitted('session-changed')).toHaveLength(1)
    expect(w.find('[data-test=taskrun-card-01JTR000000000000000000001]').exists()).toBe(true)
  })

  it('lists TaskRuns with state/WSID/digest/stale_cause, detects STALE, and resumes bound sessions', async () => {
    const trId = '01JTR000000000000000000001'
    const props = makeProps({
      listTaskRuns: vi.fn()
        .mockResolvedValueOnce([sampleSummary()])
        .mockResolvedValueOnce([sampleSummary()])
        .mockResolvedValueOnce([sampleSummary({ state: 'stale', stale_cause: 'gate2 superseded' })]),
    })
    const w = mountWithI18n(TaskRunWorkspace, { props })
    await flushPromises()

    expect(w.find(`[data-test=taskrun-state-${trId}]`).text()).toContain('已綁定')
    expect(w.find(`[data-test=taskrun-wsid-${trId}]`).text()).toContain('wsid-1')
    expect(w.find(`[data-test=taskrun-digest-${trId}]`).text()).toContain('sha256:aaaaaaaaa')

    await w.find(`[data-test=taskrun-resume-prompt-${trId}]`).setValue('finish tests')
    await w.find(`[data-test=taskrun-resume-${trId}]`).trigger('click')
    await flushPromises()
    expect(props.resumeTaskRun).toHaveBeenCalledWith('wsid-1', 'finish tests', '')
    expect(w.emitted('session-changed')).toHaveLength(1)

    await w.find('[data-test=taskrun-detect-stale]').trigger('click')
    await flushPromises()
    expect(props.detectStale).toHaveBeenCalledTimes(1)
    expect(w.emitted('gate-changed')).toHaveLength(1)
    expect(w.find(`[data-test=taskrun-state-${trId}]`).text()).toContain('已失效')
    expect(w.find(`[data-test=taskrun-stale-cause-${trId}]`).text()).toContain('gate2 superseded')
  })

  it('runs and lists implementation evidence, ensures PR, previews Gate 3, and submits Gate 3', async () => {
    const trId = '01JTR000000000000000000001'
    const props = makeProps({
      listTaskRuns: vi.fn(async () => [sampleSummary()]),
      listImplEvidence: vi.fn()
        .mockResolvedValueOnce([])
        .mockResolvedValueOnce([sampleEvidence()]),
    })
    const w = mountWithI18n(TaskRunWorkspace, { props })
    await flushPromises()

    await w.find('[data-test=impl-head-ref]').setValue('refs/heads/feat')
    await w.find('[data-test=impl-run-evidence]').trigger('click')
    await flushPromises()

    expect(props.runImplEvidence).toHaveBeenCalledWith(trId, 'refs/heads/feat')
    expect(w.find('[data-test=impl-ev-EV-IMPL-1]').exists()).toBe(true)
    expect(w.find('[data-test=impl-ev-result-EV-IMPL-1]').text()).toContain('通過')

    await w.find('[data-test=gate3-owner]').setValue('octo')
    await w.find('[data-test=gate3-repo]').setValue('demo')
    await w.find('[data-test=gate3-head-branch]').setValue('feat')
    await w.find('[data-test=gate3-base-branch]').setValue('main')
    await w.find('[data-test=gate3-ensure-pr]').trigger('click')
    await flushPromises()

    expect(props.ensurePullRequest).toHaveBeenCalledWith({
      task_run_id: trId,
      owner: 'octo',
      repo: 'demo',
      head_branch: 'feat',
      base_branch: 'main',
      title: undefined,
    })
    expect(w.find('[data-test=gate3-pr-summary]').text()).toContain('#42')
    expect(props.getGate3Preview).toHaveBeenCalledWith(trId, 42, 'octo', 'demo')
    expect(w.find('[data-test=gate3-preview-ready]').text()).toContain('符合 Gate 3 送核條件')
    expect(w.find('[data-test=gate3-preview-checks]').text()).toContain('ci/test')
    expect(w.find('[data-test=gate3-preview-reviews]').text()).toContain('alice')

    await w.find('[data-test=gate3-submit]').trigger('click')
    await flushPromises()

    expect(props.submitGate3).toHaveBeenCalledWith({
      task_run_id: trId,
      pr_number: 42,
      owner: 'octo',
      repo: 'demo',
    })
    expect(w.find('[data-test=gate3-submit-result]').text()).toContain('G3-APPROVAL-1')
    expect(w.emitted('gate-changed')).toHaveLength(1)
  })

  it('disables SubmitGate3 and displays issues when Gate 3 preview is not ready', async () => {
    const props = makeProps({
      listTaskRuns: vi.fn(async () => [sampleSummary()]),
      getGate3Preview: vi.fn(async () => samplePreview({
        ready: false,
        issues: ['reviews: changes requested by reviewer bob'],
      })),
    })
    const w = mountWithI18n(TaskRunWorkspace, { props })
    await flushPromises()

    await w.find('[data-test=gate3-pr-number]').setValue('42')
    await w.find('[data-test=gate3-load-preview]').trigger('click')
    await flushPromises()

    expect(w.find('[data-test=gate3-preview-ready]').text()).toContain('尚未符合 Gate 3 送核條件')
    expect(w.find('[data-test=gate3-preview-issues]').text()).toContain('changes requested by reviewer bob')
    expect(w.find('[data-test=gate3-submit]').attributes('disabled')).toBeDefined()
  })

  it('drops stale implEvidence / Gate3Preview responses and resets PR state when switching TaskRun', async () => {
    const tr1 = '01JTR000000000000000000001'
    const tr2 = '01JTR000000000000000000002'

    let resolveEv1!: (rows: ImplementationEvidence[]) => void
    let resolveEv2!: (rows: ImplementationEvidence[]) => void
    let resolvePrev1!: (p: Gate3Preview) => void
    let resolvePrev2!: (p: Gate3Preview) => void

    const listImplEvidence = vi.fn((id: string) => new Promise<ImplementationEvidence[]>(resolve => {
      if (id === tr1) resolveEv1 = resolve
      else resolveEv2 = resolve
    }))
    const getGate3Preview = vi.fn((id: string) => new Promise<Gate3Preview>(resolve => {
      if (id === tr1) resolvePrev1 = resolve
      else resolvePrev2 = resolve
    }))

    const props = makeProps({
      listTaskRuns: vi.fn(async () => [
        sampleSummary({ task_run_id: tr1 }),
        sampleSummary({ task_run_id: tr2, task_id: 'T2', wsid: 'wsid-2' }),
      ]),
      listImplEvidence,
      getGate3Preview,
    })

    const w = mountWithI18n(TaskRunWorkspace, { props })
    await flushPromises()

    // Ensure PR on TR-1 so prResult and prNumberInput are populated, then trigger slow Gate 3 preview
    await w.find('[data-test=gate3-head-branch]').setValue('feat/1')
    await w.find('[data-test=gate3-base-branch]').setValue('main')
    // Start ensurePR (which sets prResult & calls loadGate3Preview for TR-1)
    const ensurePromise = w.find('[data-test=gate3-ensure-pr]').trigger('click')
    await flushPromises()
    expect(w.find('[data-test=gate3-pr-summary]').exists()).toBe(true)
    expect((w.find('[data-test=gate3-pr-number]').element as HTMLInputElement).value).toBe('42')

    // Switch to TR-2 while TR-1 evidence and Gate 3 preview are still in flight
    await w.find(`[data-test=taskrun-select-${tr2}]`).trigger('click')
    await flushPromises()

    // PR state must be reset on TaskRun switch
    expect(w.find('[data-test=gate3-pr-summary]').exists()).toBe(false)
    expect((w.find('[data-test=gate3-pr-number]').element as HTMLInputElement).value).toBe('0')

    // Resolve TR-2 evidence first, then resolve stale TR-1 evidence late
    resolveEv2([sampleEvidence({ evidence_id: 'EV-TR2', task_run_id: tr2 })])
    await flushPromises()
    resolveEv1([sampleEvidence({ evidence_id: 'EV-TR1-STALE', task_run_id: tr1 })])
    await flushPromises()

    expect(w.find('[data-test=impl-ev-EV-TR2]').exists()).toBe(true)
    expect(w.find('[data-test=impl-ev-EV-TR1-STALE]').exists()).toBe(false)

    // Trigger Gate 3 preview for TR-2, resolve TR-2 first, then resolve stale TR-1 preview late
    await w.find('[data-test=gate3-pr-number]').setValue('99')
    await w.find('[data-test=gate3-load-preview]').trigger('click')
    await flushPromises()

    resolvePrev2(samplePreview({ task_run_id: tr2, pr_number: 99 }))
    await flushPromises()
    resolvePrev1(samplePreview({ task_run_id: tr1, pr_number: 42 }))
    await ensurePromise
    await flushPromises()

    expect(w.find('[data-test=gate3-preview]').text()).toContain('PR #99')
    expect(w.find('[data-test=gate3-preview]').text()).not.toContain('PR #42')
  })

  it('resolves Gate 2 approval ID for the selected plan/TCA when multiple plans are active', async () => {
    const entries: GateEntry[] = [
      { approval_id: 'G1-1', state: 'active', gate: 'gate1', subject: 'workspace' },
      { approval_id: 'G2-P1', state: 'active', gate: 'gate2', subject: 'plan:P1' },
      { approval_id: 'G2-P2', state: 'active', gate: 'gate2', subject: 'plan:P2' },
      { approval_id: 'TCA-P1', state: 'active', gate: 'test_contract_approval', subject: 'task:P1/T1' },
      { approval_id: 'TCA-P2', state: 'active', gate: 'test_contract_approval', subject: 'task:P2/T2' },
    ]
    const props = makeProps({
      entries,
      startTaskRun: vi.fn(async () => ({
        task_run_id: '01JTR000000000000000000002',
        snapshot_digest: 'sha256:' + 'a'.repeat(64),
        wsid: 'wsid-2',
        plan_id: 'P2',
        task_id: 'T2',
      })),
    })

    const w = mountWithI18n(TaskRunWorkspace, { props })
    await flushPromises()

    expect(w.find('[data-test=precond-gate2]').text()).toContain('G2-P1')

    await w.find('[data-test=taskrun-tca-select]').setValue('TCA-P2')
    await flushPromises()

    expect(w.find('[data-test=precond-gate2]').text()).toContain('G2-P2')
    expect((w.find('[data-test=taskrun-plan-id]').element as HTMLInputElement).value).toBe('P2')
    expect((w.find('[data-test=taskrun-task-id]').element as HTMLInputElement).value).toBe('T2')

    await w.find('[data-test=taskrun-prompt]').setValue('implement p2')
    await w.find('[data-test=taskrun-start]').trigger('click')
    await flushPromises()

    expect(props.startTaskRun).toHaveBeenCalledWith({
      plan_id: 'P2',
      task_id: 'T2',
      gate1_approval_id: 'G1-1',
      gate2_approval_id: 'G2-P2',
      tca_approval_id: 'TCA-P2',
      prompt: 'implement p2',
    })
  })

  it('does not send another plan Gate 2 approval ID when selected plan has no active Gate 2', async () => {
    const entries: GateEntry[] = [
      { approval_id: 'G1-1', state: 'active', gate: 'gate1', subject: 'workspace' },
      { approval_id: 'G2-P1', state: 'active', gate: 'gate2', subject: 'plan:P1' },
      { approval_id: 'TCA-P1', state: 'active', gate: 'test_contract_approval', subject: 'task:P1/T1' },
      { approval_id: 'TCA-P2', state: 'active', gate: 'test_contract_approval', subject: 'task:P2/T2' },
    ]
    const props = makeProps({ entries })

    const w = mountWithI18n(TaskRunWorkspace, { props })
    await flushPromises()

    await w.find('[data-test=taskrun-tca-select]').setValue('TCA-P2')
    await flushPromises()

    expect(w.find('[data-test=precond-gate2]').text()).not.toContain('G2-P1')

    await w.find('[data-test=taskrun-start]').trigger('click')
    await flushPromises()

    expect(props.startTaskRun).toHaveBeenCalledWith({
      plan_id: 'P2',
      task_id: 'T2',
      gate1_approval_id: 'G1-1',
      gate2_approval_id: undefined,
      tca_approval_id: 'TCA-P2',
      prompt: '',
    })
  })
})
