<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type {
  Gate3PRInput,
  Gate3PRResult,
  Gate3Preview,
  Gate3SubmitInput,
  GateEntry,
  ImplementationEvidence,
  TaskRunCreateSpec,
  TaskRunStaleResult,
  TaskRunStartResult,
  TaskRunSummary,
} from '../types'
import { evidenceResultKeys, resolveState, taskRunStateKeys } from '../i18n/stateKeys'

const { t } = useI18n()

const props = defineProps<{
  entries: GateEntry[]
  startTaskRun: (spec: TaskRunCreateSpec) => Promise<TaskRunStartResult>
  resumeTaskRun: (wsid: string, prompt: string, recordCase: string) => Promise<TaskRunStartResult>
  listTaskRuns: () => Promise<TaskRunSummary[]>
  detectStale: () => Promise<TaskRunStaleResult[]>
  runImplEvidence: (taskRunID: string, headRef: string) => Promise<ImplementationEvidence>
  listImplEvidence: (taskRunID: string) => Promise<ImplementationEvidence[]>
  ensurePullRequest: (input: Gate3PRInput) => Promise<Gate3PRResult>
  getGate3Preview: (taskRunID: string, prNumber: number, owner: string, repo: string) => Promise<Gate3Preview>
  submitGate3: (input: Gate3SubmitInput) => Promise<string>
  refreshSeq?: number
}>()

const emit = defineEmits<{
  (e: 'session-changed'): void
  (e: 'gate-changed'): void
}>()

const activeGate1 = computed(() => props.entries.find(e => e.gate === 'gate1' && e.state === 'active'))
const activeGate2s = computed(() => props.entries.filter(e => e.gate === 'gate2' && e.state === 'active'))
const activeTCAs = computed(() => props.entries.filter(e => e.gate === 'test_contract_approval' && e.state === 'active'))

const selectedTcaId = ref('')
const planIdInput = ref('')
const taskIdInput = ref('')
const promptInput = ref('')
const startBusy = ref(false)
const startResult = ref<TaskRunStartResult | null>(null)
const startError = ref('')

function parseTcaSubject(subject?: string): { planId: string; taskId: string } | null {
  if (!subject || !subject.startsWith('task:')) return null
  const rest = subject.slice('task:'.length)
  const slash = rest.indexOf('/')
  if (slash <= 0 || slash === rest.length - 1) return null
  return { planId: rest.slice(0, slash), taskId: rest.slice(slash + 1) }
}

const selectedPlanId = computed(() => {
  const typed = planIdInput.value.trim()
  if (typed) return typed
  const tca = activeTCAs.value.find(e => e.approval_id === selectedTcaId.value)
  return parseTcaSubject(tca?.subject)?.planId ?? ''
})

const activeGate2 = computed(() => {
  const planId = selectedPlanId.value
  if (!planId) return undefined
  return activeGate2s.value.find(e => e.subject === `plan:${planId}`)
})

watch(activeTCAs, (list) => {
  if (list.length === 0) return
  if (!selectedTcaId.value || !list.some(e => e.approval_id === selectedTcaId.value)) {
    selectedTcaId.value = list[0].approval_id
  }
}, { immediate: true })

watch(selectedTcaId, (id) => {
  const tca = activeTCAs.value.find(e => e.approval_id === id)
  const parsed = parseTcaSubject(tca?.subject)
  if (parsed) {
    planIdInput.value = parsed.planId
    taskIdInput.value = parsed.taskId
  }
}, { immediate: true })

watch(activeGate2s, (list) => {
  if (!planIdInput.value) {
    const firstWithPlan = list.find(e => e.subject?.startsWith('plan:'))
    if (firstWithPlan?.subject) {
      planIdInput.value = firstWithPlan.subject.slice('plan:'.length)
    }
  }
}, { immediate: true })

const taskRuns = ref<TaskRunSummary[]>([])
const listError = ref('')
const selectedTaskRunId = ref('')
const staleBusy = ref(false)
const staleError = ref('')

const selectedTaskRun = computed(() =>
  taskRuns.value.find(tr => tr.task_run_id === selectedTaskRunId.value) ?? null,
)

const resumePrompt = reactive<Record<string, string>>({})
const resumeBusy = reactive<Record<string, boolean>>({})
const resumeError = reactive<Record<string, string>>({})

const implEvidence = ref<ImplementationEvidence[]>([])
const implEvidenceError = ref('')
const headRefInput = ref('HEAD')
const runEvidenceBusy = ref(false)

const ownerInput = ref('')
const repoInput = ref('')
const headBranchInput = ref('')
const baseBranchInput = ref('main')
const prTitleInput = ref('')
const ensurePrBusy = ref(false)
const prResult = ref<Gate3PRResult | null>(null)
const prError = ref('')

const prNumberInput = ref<number | string>(0)
const previewBusy = ref(false)
const gate3Preview = ref<Gate3Preview | null>(null)
const previewError = ref('')
const submitBusy = ref(false)
const submitResult = ref('')
const submitError = ref('')

let implEvidenceReqSeq = 0
let gate3PreviewReqSeq = 0

function shortDigest(d: string): string {
  return d.length > 16 ? d.slice(0, 16) + '…' : d
}

async function refreshTaskRuns() {
  listError.value = ''
  try {
    taskRuns.value = (await props.listTaskRuns()) ?? []
    if (taskRuns.value.length > 0 && !taskRuns.value.some(tr => tr.task_run_id === selectedTaskRunId.value)) {
      selectedTaskRunId.value = taskRuns.value[0].task_run_id
    }
  } catch (e) {
    listError.value = String(e)
  }
}

async function refreshImplEvidence() {
  const seq = ++implEvidenceReqSeq
  const targetId = selectedTaskRunId.value
  implEvidenceError.value = ''
  if (!targetId) {
    implEvidence.value = []
    return
  }
  try {
    const rows = await props.listImplEvidence(targetId)
    if (seq !== implEvidenceReqSeq || selectedTaskRunId.value !== targetId) return
    implEvidence.value = rows ?? []
  } catch (e) {
    if (seq !== implEvidenceReqSeq || selectedTaskRunId.value !== targetId) return
    implEvidenceError.value = String(e)
  }
}

watch(selectedTaskRunId, () => {
  gate3PreviewReqSeq++
  previewBusy.value = false
  prResult.value = null
  prError.value = ''
  prNumberInput.value = 0
  gate3Preview.value = null
  previewError.value = ''
  submitResult.value = ''
  submitError.value = ''
  void refreshImplEvidence()
})

watch(() => props.refreshSeq, () => {
  void refreshTaskRuns()
})

onMounted(() => {
  void refreshTaskRuns()
})

async function onStartTaskRun() {
  startError.value = ''
  startResult.value = null
  startBusy.value = true
  try {
    const res = await props.startTaskRun({
      plan_id: planIdInput.value.trim(),
      task_id: taskIdInput.value.trim(),
      gate1_approval_id: activeGate1.value?.approval_id,
      gate2_approval_id: activeGate2.value?.approval_id,
      tca_approval_id: selectedTcaId.value || activeTCAs.value[0]?.approval_id,
      prompt: promptInput.value,
    })
    startResult.value = res
    selectedTaskRunId.value = res.task_run_id
    await refreshTaskRuns()
    emit('session-changed')
  } catch (e) {
    startError.value = String(e)
  } finally {
    startBusy.value = false
  }
}

async function onDetectStale() {
  staleError.value = ''
  staleBusy.value = true
  try {
    await props.detectStale()
    await refreshTaskRuns()
    emit('gate-changed')
  } catch (e) {
    staleError.value = String(e)
  } finally {
    staleBusy.value = false
  }
}

async function onResumeTaskRun(tr: TaskRunSummary) {
  if (!tr.wsid) return
  resumeError[tr.task_run_id] = ''
  resumeBusy[tr.task_run_id] = true
  try {
    await props.resumeTaskRun(tr.wsid, resumePrompt[tr.task_run_id] ?? '', '')
    await refreshTaskRuns()
    emit('session-changed')
  } catch (e) {
    resumeError[tr.task_run_id] = String(e)
  } finally {
    resumeBusy[tr.task_run_id] = false
  }
}

async function onRunImplEvidence() {
  if (!selectedTaskRunId.value) return
  implEvidenceError.value = ''
  runEvidenceBusy.value = true
  try {
    await props.runImplEvidence(selectedTaskRunId.value, headRefInput.value.trim())
    await refreshImplEvidence()
  } catch (e) {
    implEvidenceError.value = String(e)
  } finally {
    runEvidenceBusy.value = false
  }
}

async function loadGate3Preview() {
  const targetId = selectedTaskRunId.value
  const num = Number(prNumberInput.value)
  if (!targetId || !(num > 0)) return
  const seq = ++gate3PreviewReqSeq
  previewError.value = ''
  previewBusy.value = true
  try {
    const preview = await props.getGate3Preview(
      targetId,
      num,
      ownerInput.value.trim(),
      repoInput.value.trim(),
    )
    if (seq !== gate3PreviewReqSeq || selectedTaskRunId.value !== targetId) return
    gate3Preview.value = preview
  } catch (e) {
    if (seq !== gate3PreviewReqSeq || selectedTaskRunId.value !== targetId) return
    previewError.value = String(e)
  } finally {
    if (seq === gate3PreviewReqSeq && selectedTaskRunId.value === targetId) {
      previewBusy.value = false
    }
  }
}

async function onEnsurePullRequest() {
  const targetId = selectedTaskRunId.value
  if (!targetId) return
  prError.value = ''
  ensurePrBusy.value = true
  try {
    const res = await props.ensurePullRequest({
      task_run_id: targetId,
      owner: ownerInput.value.trim() || undefined,
      repo: repoInput.value.trim() || undefined,
      head_branch: headBranchInput.value.trim(),
      base_branch: baseBranchInput.value.trim(),
      title: prTitleInput.value.trim() || undefined,
    })
    if (selectedTaskRunId.value !== targetId) return
    prResult.value = res
    prNumberInput.value = res.pr_number
    if (!ownerInput.value && res.owner) ownerInput.value = res.owner
    if (!repoInput.value && res.repo) repoInput.value = res.repo
    await loadGate3Preview()
  } catch (e) {
    if (selectedTaskRunId.value !== targetId) return
    prError.value = String(e)
  } finally {
    ensurePrBusy.value = false
  }
}

const submitDisabled = computed(() => {
  const num = Number(prNumberInput.value)
  if (submitBusy.value || !selectedTaskRunId.value || !(num > 0)) return true
  if (gate3Preview.value !== null && !gate3Preview.value.ready) return true
  return false
})

async function onSubmitGate3() {
  const num = Number(prNumberInput.value)
  if (!selectedTaskRunId.value || !(num > 0)) return
  submitError.value = ''
  submitResult.value = ''
  submitBusy.value = true
  try {
    const id = await props.submitGate3({
      task_run_id: selectedTaskRunId.value,
      pr_number: num,
      owner: ownerInput.value.trim() || undefined,
      repo: repoInput.value.trim() || undefined,
    })
    submitResult.value = id
    await refreshTaskRuns()
    emit('gate-changed')
  } catch (e) {
    submitError.value = String(e)
  } finally {
    submitBusy.value = false
  }
}
</script>

<template>
  <div class="taskrun-workspace">
    <section class="panel" data-test="taskrun-preconditions">
      <h3>{{ t('taskRun.preconditions.title') }}</h3>
      <div class="preconditions">
        <span data-test="precond-gate1">
          {{ t('taskRun.preconditions.gate1') }}: {{ activeGate1?.approval_id ?? t('taskRun.preconditions.missing') }}
        </span>
        <span data-test="precond-gate2">
          {{ t('taskRun.preconditions.gate2') }}: {{ activeGate2?.approval_id ?? t('taskRun.preconditions.missing') }}
        </span>
        <span data-test="precond-tca">
          {{ t('taskRun.preconditions.tca') }}: {{ activeTCAs.map(e => e.approval_id).join(', ') || t('taskRun.preconditions.missing') }}
        </span>
      </div>
    </section>

    <section class="panel" data-test="taskrun-create-section">
      <h3>{{ t('taskRun.create.title') }}</h3>
      <div class="row">
        <select v-if="activeTCAs.length > 0" v-model="selectedTcaId" data-test="taskrun-tca-select">
          <option value="">{{ t('taskRun.create.tcaSelect') }}</option>
          <option v-for="e in activeTCAs" :key="e.approval_id" :value="e.approval_id">
            {{ e.approval_id }} — {{ e.subject }}
          </option>
        </select>
        <input v-model="planIdInput" data-test="taskrun-plan-id" :placeholder="t('taskRun.create.planIdPlaceholder')" />
        <input v-model="taskIdInput" data-test="taskrun-task-id" :placeholder="t('taskRun.create.taskIdPlaceholder')" />
      </div>
      <div class="row">
        <input
          v-model="promptInput" class="wide" data-test="taskrun-prompt"
          :placeholder="t('taskRun.create.promptPlaceholder')"
        />
        <button
          type="button" data-test="taskrun-start"
          :disabled="startBusy || !planIdInput.trim() || !taskIdInput.trim()"
          @click="onStartTaskRun"
        >{{ t('taskRun.create.start') }}</button>
      </div>
      <p v-if="startResult" class="ok" data-test="taskrun-start-result">
        {{ t('taskRun.create.started', { id: startResult.task_run_id, wsid: startResult.wsid }) }}
      </p>
      <p v-if="startError" class="err" data-test="taskrun-start-error">{{ startError }}</p>
    </section>

    <section class="panel" data-test="taskrun-list-section">
      <div class="section-head">
        <h3>{{ t('taskRun.list.title') }}</h3>
        <button type="button" data-test="taskrun-detect-stale" :disabled="staleBusy" @click="onDetectStale">
          {{ t('taskRun.list.detectStale') }}
        </button>
      </div>
      <p v-if="listError" class="err" data-test="taskrun-list-error">{{ listError }}</p>
      <p v-if="staleError" class="err" data-test="taskrun-stale-error">{{ staleError }}</p>
      <p v-if="taskRuns.length === 0" class="empty" data-test="taskrun-empty">{{ t('taskRun.list.empty') }}</p>
      <div
        v-for="tr in taskRuns" :key="tr.task_run_id" class="tr-card"
        :class="{ selected: tr.task_run_id === selectedTaskRunId }"
        :data-test="'taskrun-card-' + tr.task_run_id"
      >
        <div class="row">
          <strong class="tr-id">{{ tr.task_run_id }}</strong>
          <span class="meta-text">{{ tr.plan_id }}/{{ tr.task_id }}</span>
          <span :class="['badge', 'badge-' + tr.state]" :data-test="'taskrun-state-' + tr.task_run_id">
            {{ resolveState(taskRunStateKeys, tr.state, t) }}
          </span>
          <button type="button" :data-test="'taskrun-select-' + tr.task_run_id" @click="selectedTaskRunId = tr.task_run_id">
            {{ t('taskRun.list.select') }}
          </button>
        </div>
        <div class="meta-row">
          <span v-if="tr.wsid" :data-test="'taskrun-wsid-' + tr.task_run_id">
            {{ t('taskRun.list.wsid', { wsid: tr.wsid }) }}
          </span>
          <span :data-test="'taskrun-digest-' + tr.task_run_id" :title="tr.snapshot_digest">
            {{ t('taskRun.list.snapshotDigest', { digest: shortDigest(tr.snapshot_digest) }) }}
          </span>
          <span v-if="tr.gate3_approval_id" :data-test="'taskrun-gate3-' + tr.task_run_id">
            {{ t('taskRun.list.gate3Approval', { id: tr.gate3_approval_id }) }}
          </span>
        </div>
        <p v-if="tr.stale_cause" class="err" :data-test="'taskrun-stale-cause-' + tr.task_run_id">
          {{ t('taskRun.list.staleCause', { cause: tr.stale_cause }) }}
        </p>
        <p v-if="tr.terminal_reason" class="meta-text" :data-test="'taskrun-terminal-reason-' + tr.task_run_id">
          {{ t('taskRun.list.terminalReason', { reason: tr.terminal_reason }) }}
        </p>
        <div v-if="tr.wsid && tr.state === 'bound'" class="row">
          <input
            v-model="resumePrompt[tr.task_run_id]" class="wide"
            :data-test="'taskrun-resume-prompt-' + tr.task_run_id"
            :placeholder="t('taskRun.list.resumePromptPlaceholder')"
          />
          <button
            type="button" :data-test="'taskrun-resume-' + tr.task_run_id"
            :disabled="resumeBusy[tr.task_run_id]"
            @click="onResumeTaskRun(tr)"
          >{{ t('taskRun.list.resume') }}</button>
        </div>
        <p v-if="resumeError[tr.task_run_id]" class="err" :data-test="'taskrun-resume-error-' + tr.task_run_id">
          {{ resumeError[tr.task_run_id] }}
        </p>
      </div>
    </section>

    <template v-if="selectedTaskRun">
      <section class="panel" data-test="impl-evidence-section">
        <div class="section-head">
          <h3>{{ t('taskRun.evidence.title') }}</h3>
          <button type="button" data-test="impl-refresh-evidence" @click="refreshImplEvidence">
            {{ t('taskRun.evidence.refresh') }}
          </button>
        </div>
        <div class="row">
          <input v-model="headRefInput" data-test="impl-head-ref" :placeholder="t('taskRun.evidence.headRefPlaceholder')" />
          <button
            type="button" data-test="impl-run-evidence"
            :disabled="runEvidenceBusy || !headRefInput.trim()"
            @click="onRunImplEvidence"
          >{{ t('taskRun.evidence.run') }}</button>
        </div>
        <p v-if="implEvidenceError" class="err" data-test="impl-evidence-error">{{ implEvidenceError }}</p>
        <p v-if="implEvidence.length === 0" class="empty" data-test="impl-evidence-empty">
          {{ t('taskRun.evidence.empty') }}
        </p>
        <div
          v-for="ev in implEvidence" :key="ev.evidence_id" class="ev-row"
          :data-test="'impl-ev-' + ev.evidence_id"
        >
          <span class="ev-id">{{ ev.evidence_id }}</span>
          <span :class="['badge', 'badge-' + ev.result]" :data-test="'impl-ev-result-' + ev.evidence_id">
            {{ resolveState(evidenceResultKeys, ev.result, t) }}
          </span>
          <span class="meta-text">{{ t('taskRun.evidence.headCommit', { oid: shortDigest(ev.head_commit) }) }}</span>
        </div>
      </section>

      <section class="panel" data-test="gate3-section">
        <h3>{{ t('taskRun.gate3.title') }}</h3>
        <div class="row">
          <input v-model="ownerInput" data-test="gate3-owner" :placeholder="t('taskRun.gate3.ownerPlaceholder')" />
          <input v-model="repoInput" data-test="gate3-repo" :placeholder="t('taskRun.gate3.repoPlaceholder')" />
          <input v-model="headBranchInput" data-test="gate3-head-branch" :placeholder="t('taskRun.gate3.headBranchPlaceholder')" />
          <input v-model="baseBranchInput" data-test="gate3-base-branch" :placeholder="t('taskRun.gate3.baseBranchPlaceholder')" />
        </div>
        <div class="row">
          <input v-model="prTitleInput" class="wide" data-test="gate3-pr-title" :placeholder="t('taskRun.gate3.prTitlePlaceholder')" />
          <button
            type="button" data-test="gate3-ensure-pr"
            :disabled="ensurePrBusy || !headBranchInput.trim() || !baseBranchInput.trim()"
            @click="onEnsurePullRequest"
          >{{ t('taskRun.gate3.ensurePR') }}</button>
        </div>
        <p v-if="prResult" class="ok" data-test="gate3-pr-summary">
          {{ t('taskRun.gate3.prSummary', { number: prResult.pr_number, owner: prResult.owner, repo: prResult.repo, state: prResult.state }) }}
        </p>
        <p v-if="prError" class="err" data-test="gate3-pr-error">{{ prError }}</p>

        <div class="row">
          <input v-model="prNumberInput" data-test="gate3-pr-number" :placeholder="t('taskRun.gate3.prNumberPlaceholder')" />
          <button
            type="button" data-test="gate3-load-preview"
            :disabled="previewBusy || !(Number(prNumberInput) > 0)"
            @click="loadGate3Preview"
          >{{ t('taskRun.gate3.loadPreview') }}</button>
          <button
            type="button" data-test="gate3-submit"
            :disabled="submitDisabled"
            @click="onSubmitGate3"
          >{{ t('taskRun.gate3.submit') }}</button>
        </div>
        <p v-if="previewError" class="err" data-test="gate3-preview-error">{{ previewError }}</p>
        <p v-if="submitResult" class="ok" data-test="gate3-submit-result">
          {{ t('taskRun.gate3.submittedApprovalId', { id: submitResult }) }}
        </p>
        <p v-if="submitError" class="err" data-test="gate3-submit-error">{{ submitError }}</p>

        <div v-if="gate3Preview" class="preview-card" data-test="gate3-preview">
          <div class="row">
            <strong>PR #{{ gate3Preview.pr_number }} ({{ gate3Preview.pr_state }})</strong>
            <span
              :class="['badge', gate3Preview.ready ? 'badge-passed' : 'badge-failed']"
              data-test="gate3-preview-ready"
            >{{ gate3Preview.ready ? t('taskRun.gate3.ready') : t('taskRun.gate3.notReady') }}</span>
          </div>
          <div class="meta-row">
            <span>{{ gate3Preview.owner }}/{{ gate3Preview.repo }}</span>
            <span>head: {{ shortDigest(gate3Preview.promotion_head) }}</span>
            <span>base: {{ shortDigest(gate3Preview.main_base) }}</span>
          </div>
          <ul v-if="gate3Preview.issues && gate3Preview.issues.length" class="err-list" data-test="gate3-preview-issues">
            <li v-for="(issue, idx) in gate3Preview.issues" :key="idx">{{ issue }}</li>
          </ul>
          <p v-if="gate3Preview.required_check_manifest_err" class="err" data-test="gate3-checks-err">
            {{ gate3Preview.required_check_manifest_err }}
          </p>
          <p v-if="gate3Preview.provenance_err" class="err" data-test="gate3-provenance-err">
            {{ gate3Preview.provenance_err }}
          </p>
          <div v-if="gate3Preview.checks && gate3Preview.checks.length" data-test="gate3-preview-checks">
            <strong>{{ t('taskRun.gate3.checks') }}</strong>
            <div v-for="c in gate3Preview.checks" :key="c.context + (c.run_id ?? '')" class="sub-item">
              {{ c.context }}: {{ c.status }}<template v-if="c.conclusion"> ({{ c.conclusion }})</template>
            </div>
          </div>
          <div v-if="gate3Preview.reviews && gate3Preview.reviews.length" data-test="gate3-preview-reviews">
            <strong>{{ t('taskRun.gate3.reviews') }}</strong>
            <div v-for="r in gate3Preview.reviews" :key="r.review_id" class="sub-item">
              {{ r.reviewer_login }} [{{ r.permission }}]: {{ r.state }}
            </div>
          </div>
          <div v-if="gate3Preview.evidence && gate3Preview.evidence.length" data-test="gate3-preview-evidence">
            <strong>{{ t('taskRun.gate3.evidenceList') }}</strong>
            <div v-for="ev in gate3Preview.evidence" :key="ev.evidence_id" class="sub-item">
              {{ ev.evidence_id }}: {{ ev.result }}
            </div>
          </div>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.taskrun-workspace { display: flex; flex-direction: column; gap: 10px; padding: 8px; text-align: left; height: 100%; overflow-y: auto; }
.panel { border: 1px solid var(--border); border-radius: var(--radius-s); padding: 8px; display: flex; flex-direction: column; gap: 6px; }
.panel h3 { margin: 0; font-size: var(--fs-m, 13px); }
.section-head { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.preconditions { display: flex; flex-wrap: wrap; gap: 10px; font-size: var(--fs-s); color: var(--text-muted); }
.row { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.row input.wide { flex: 1; min-width: 180px; }
.meta-row { display: flex; flex-wrap: wrap; gap: 10px; font-size: var(--fs-s); color: var(--text-faint); }
.meta-text { font-size: var(--fs-s); color: var(--text-muted); }
.tr-card { border: 1px solid var(--border); border-radius: var(--radius-s); padding: 6px; display: flex; flex-direction: column; gap: 4px; }
.tr-card.selected { border-color: var(--accent); box-shadow: 0 0 0 1px var(--accent); }
.tr-id { overflow-wrap: anywhere; }
.ev-row { display: flex; align-items: center; gap: 8px; font-size: var(--fs-s); }
.ev-id { font-weight: 600; }
.preview-card { border-top: 1px solid var(--border); padding-top: 6px; display: flex; flex-direction: column; gap: 4px; font-size: var(--fs-s); }
.err-list { margin: 0; padding-left: 18px; color: var(--err); }
.sub-item { color: var(--text-muted); }
.badge { padding: 1px 6px; border-radius: var(--radius-s); font-size: var(--fs-s); font-weight: 600; }
.badge-bound, .badge-completed, .badge-passed { background: var(--ok); color: #10201e; }
.badge-created { background: var(--warn); color: #2a2410; }
.badge-stale, .badge-aborted, .badge-abandoned, .badge-failed, .badge-error { background: var(--err); color: #2a0d0b; }
.empty { color: var(--text-faint); font-size: var(--fs-s); margin: 0; }
.err { color: var(--err); font-size: var(--fs-s); margin: 0; overflow-wrap: anywhere; }
.ok { color: var(--text-muted); font-size: var(--fs-s); margin: 0; }
</style>
