<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { EventsOn } from '../wailsjs/runtime/runtime'
import { CLIInfo, GateDecide, GateDecisionContext, GateList, ListSessions, PlanAssist, SpecList, SubmitForApproval, SubmitPlanForApproval } from '../wailsjs/go/main/App'
import { makeBindings } from './lib/bindings'
import { withEscalationReload } from './lib/escalationReload'
import { useSession } from './stores/session'
import { useGate } from './stores/gate'
import { useAssist } from './stores/assist'
import { usePlan } from './stores/plan'
import { useEvidence } from './stores/evidence'
import { useEscalation } from './stores/escalation'
import { useWorkspaceConfirmation } from './stores/workspaceConfirmation'
import { routeEnvelope } from './lib/gateRouting'
import { load, save } from './lib/persist'
import { escalationBadge } from './lib/escalationBadge'
import { resolveResubmitTarget } from './lib/staleNav'
import type { GateEntry, RiskSelection } from './types'
import SettingsBar from './components/SettingsBar.vue'
import DualPane from './components/DualPane.vue'
import SessionList from './components/SessionList.vue'
import Timeline from './components/Timeline.vue'
import StatusBar from './components/StatusBar.vue'
import WorkspaceConfirmBanner from './components/WorkspaceConfirmBanner.vue'
import FileTree from './components/FileTree.vue'
import PreviewPane from './components/PreviewPane.vue'
import ApprovalDialog from './components/ApprovalDialog.vue'
import GateConsole from './components/GateConsole.vue'
import EscalationInbox from './components/EscalationInbox.vue'
import SpecWorkspace from './components/SpecWorkspace.vue'
import PlanWorkspace from './components/PlanWorkspace.vue'
import TcaWorkspace from './components/TcaWorkspace.vue'
import TaskRunWorkspace from './components/TaskRunWorkspace.vue'
import EvidenceDetail from './components/EvidenceDetail.vue'
import DiagramPane from './components/DiagramPane.vue'
import DagPane from './components/DagPane.vue'

const { t } = useI18n()
const s = useSession()
const gate = useGate()
const assist = useAssist()
const plan = usePlan()
const evidence = useEvidence()
const escalation = useEscalation()
const wsc = useWorkspaceConfirmation()
const wailsBindings = makeBindings() // Task 22：TCA workspace 六個綁定＋Task 25：escalation 收件匣四個綁定的唯一 production 來源（見 bindings.test.ts）
const selectedEvidenceId = ref('')
const gateDegraded = ref(false) // GateList().journal_degraded（任一筆為 true）→ 停用核可／駁回（spec §3.2）
const gateError = ref('')
const taskRunRefreshSeq = ref(0)

async function refreshSessions() {
  try { s.hydrateSessions(await ListSessions()) } catch { /* dev 無綁定時忽略 */ }
}

// GateList 為權威重算（每次都 ReconcileGate1 後 project），refresh 後直接覆蓋 store
// projection——比等下一筆 workspace 事件更即時，也修正 decide 失敗後的畫面落後。
async function refreshGate() {
  try {
    const list = await GateList()
    gateDegraded.value = list.some(e => e.journal_degraded === true)
    const next: Record<string, GateEntry> = {}
    for (const e of list) {
      next[e.approval_id] = {
        approval_id: e.approval_id, state: e.state, gate: e.gate, subject: e.subject,
        bindings: e.bindings, base_commit: e.base_commit, terminal_cause: e.terminal_cause,
      }
    }
    gate.entries = next
  } catch { /* dev 無綁定時忽略 */ }
}

async function decideGate(id: string, decision: string, reason: string, riskSelections: RiskSelection[]) {
  gateError.value = ''
  try {
    await GateDecide(id, decision, reason, riskSelections)
  } catch (e) {
    gateError.value = String(e)
  }
  await refreshGate()
  await refreshEscalation() // A2-1：GateDecide 內 reconcile 可能補建／解除 blocker；失敗也可能已建立
  await refreshSessions()
  taskRunRefreshSeq.value++
}
// Task 25：escalation 收件匣——沒有專屬事件 lane（brief 明講不加），沿用
// refreshGate 的重載慣例，operations after ack/resolve/create 由 EscalationInbox
// 自己呼叫 reload（見 wiring below），此處只是唯一的 EscalationList 呼叫點。
async function refreshEscalation() {
  await escalation.load(wailsBindings.EscalationList)
}
async function onTaskRunGateChanged() {
  await refreshGate()
  await refreshEscalation()
}
// A2-1：可能建立／解除 blocker 的操作一律由 App 包裝——完成（成功或失敗）後先
// 重載收件匣再回傳，原值與錯誤原樣透傳；呼叫端元件被 v-if 卸載也不影響重載
// （withEscalationReload 的 reload 綁在這裡，不靠元件自己通知）。
const refreshGateAndEscalation = async () => {
  await refreshGate()
  await refreshEscalation()
}
const submitSpecAndReload = withEscalationReload(SubmitForApproval, refreshGateAndEscalation)
const submitPlanAndReload = withEscalationReload(SubmitPlanForApproval, refreshGateAndEscalation)
const planAssistAndReload = withEscalationReload(PlanAssist, refreshEscalation)
const runEvidenceAndReload = withEscalationReload(wailsBindings.RunEvidence, refreshEscalation)
const submitTestContractAndReload = withEscalationReload(wailsBindings.SubmitTestContract, refreshGateAndEscalation)
const submitGate3AndReload = withEscalationReload(wailsBindings.SubmitGate3, async () => {
  await refreshGate()
  await refreshEscalation()
  await refreshSessions()
  taskRunRefreshSeq.value++
})
const sidePanel = ref<'gate' | 'escalation'>('gate') // 右側欄 Gate／Escalation 並列 tab（§6）
// escalatePrefill：review fix（spec §3.8 回填）——PlanWorkspace／GateConsole／
// EvidenceDetail 的「建立升級項目」按鈕 emit 的 payload，轉發給
// EscalationInbox 的建立表單，並切到 escalation side panel 讓使用者立刻
// 看到已預填的表單（不做 inline dialog，重用既有表單）。
const escalatePrefill = ref<{ sourceRef: string; blockScope: string } | null>(null)
function onEscalate(payload: { sourceRef: string; blockScope: string }) {
  escalatePrefill.value = payload
  sidePanel.value = 'escalation'
}
// escalationBadgeState：委給 lib/escalationBadge.ts 的純函式（見該檔說明），
// 這裡只是把 store 的兩個欄位接進去——邏輯本身直接單元測試，不靠 App.vue
// mount。
const escalationBadgeState = computed(() => escalationBadge(escalation.unavailable, escalation.unresolvedCount))
const tab = ref<'chat' | 'preview' | 'spec' | 'plan' | 'diagram' | 'dag' | 'tca' | 'taskrun'>('chat')
// A1a-1：SpecWorkspace／PlanWorkspace 在 busyReason 變化時 emit('busy', ...)——
// 寫入（save）／bump 進行中時不切換分頁，避免 v-if 把工作區元件連同進行中的寫入
// 一起卸載。只加這個攔截點，不重構分頁 v-if 結構。
const workspaceBusy = ref(false)
// A1a-2：跨分頁導覽的未儲存守衛。三個入口（分頁按鈕、FileTree 選檔、重新送核
// 導向）一律經 guardedNav，**先檢查再改任何狀態**；順序固定為 busy（A1a-1 的
// 硬性拒絕）→ dirty（A1a-2 的保留／捨棄確認）→ 執行導覽。工作區內部清單切檔
// 由各元件自己的守衛處理，兩條路徑互斥，同一次導覽不會出現兩次確認。
const workspaceDirty = ref(false)
const pendingNav = ref<null | (() => void)>(null)
function guardedNav(action: () => void, isNoop?: () => boolean) {
  if (workspaceBusy.value) return // A1a-1 優先：寫入／bump 期間直接拒絕，不跳確認
  if (isNoop?.()) { action(); return } // 不會改變目標的導覽不設守衛（點目前分頁／選同一個檔）
  if (workspaceDirty.value) { pendingNav.value = action; return }
  action()
}
function unsavedKeep() { pendingNav.value = null }
function unsavedDiscard() {
  // 確認框開啟**之後**才開始的寫入也要擋：確認框不阻止使用者按儲存，因此
  // 「未儲存 → 觸發導覽確認 → 開始儲存 → 點捨棄」這個順序可達。執行前重新
  // 檢查 busy，且在確定要離開之前不改路徑、不清 dirty；pendingNav 保留，
  // 寫入結束後使用者可再按一次捨棄。
  if (workspaceBusy.value) return
  const a = pendingNav.value
  pendingNav.value = null
  a?.()
}
// workspaceDirty 不在捨棄時自行清除——捨棄不必然導致工作區卸載（例如目標就是
// 目前分頁）。改由「離開工作區分頁」與工作區自己的 dirty 事件維持：切到非
// spec／plan 分頁時沒有工作區掛載，dirty 必為 false；切到另一個工作區時，新
// 元件的 immediate emit 會覆寫成它自己的狀態。
watch(tab, t => { if (t !== 'spec' && t !== 'plan') workspaceDirty.value = false })
function switchTab(next: typeof tab.value) {
  guardedNav(() => { tab.value = next }, () => next === tab.value)
}
// Task 15：DagPane 的 select-task → 找出目前 pending 的 gate2 卡片中，
// GateDecisionContext 實際含這個 task_id 的那一筆，於 GateConsole 高亮（gate 面板
// 本身是常駐側欄，不是分頁，故「導航」在此語意上就是高亮＋不動 tab）。查不到對應
// 卡片就保留現狀，不拋錯（M3a 單一 active plan 假設下最多命中一筆）。
const highlightedApprovalId = ref('')
async function onSelectTask(taskId: string) {
  for (const e of gate.list) {
    if (e.gate !== 'gate2' || e.state !== 'pending') continue
    try {
      const ctx = await GateDecisionContext(e.approval_id)
      if (ctx.tasks.some(t => t.task_id === taskId)) {
        highlightedApprovalId.value = e.approval_id
        return
      }
    } catch { /* 該卡片載入失敗就跳過，繼續找下一筆，不炸 */ }
  }
}

// onGoResubmit（M3a.1 Task 11，spec §3.5）：STALE 重核引導——GateConsole 的
// stale 卡片與 EscalationInbox 的系統 stale 項按下「前往重新送核」時觸發，
// payload 已是結構化 (gate, subject)（GateConsole 直接給、EscalationInbox 已
// 用 parseStaleTarget 切過 condition_key）。這裡只做二次解析（subject 形狀是
// 否符合該 gate 的期待格式）＋純 view 導航（切 tab／選 plan 檔／聚焦 tca task
// 列），完全不呼叫任何寫入 binding——不核可、不建立、不解除，只是把操作者帶到
// 「該去哪裡重新送核」，實際動作仍要操作者在對應工作區自行完成。解析失敗（理論
// 上不該發生——GateConsole／EscalationInbox 各自已經擋過一層，這裡是第二層
// fail-safe）一律顯示錯誤、不導航，不猜一個目標出來。
const planFocusPath = ref<string | undefined>(undefined)
const tcaFocusTaskId = ref('')
const goResubmitError = ref('')
function onGoResubmit(payload: { gate: string; subject: string }) {
  // 忙碌攔截（A1a-1 缺口 2 修正）與未儲存守衛（A1a-2）都在 guardedNav 內，早於
  // goResubmitError 的清空與所有賦值——拒絕或等待確認時整個函式不留下任何部分
  // 狀態變更，避免繞過寫入互斥或靜默丟棄未儲存內容。
  // 重新送核導向也可能不會實際導覽（目標分頁就是目前分頁且不改焦點），該情形
  // 不設守衛，避免捨棄一個不存在的離開動作。
  guardedNav(() => doGoResubmit(payload), () => isGoResubmitNoop(payload))
}
function isGoResubmitNoop(payload: { gate: string; subject: string }): boolean {
  const target = resolveResubmitTarget(payload.gate, payload.subject)
  if (!target) return true // 解析失敗只會顯示錯誤、不導覽
  if (target.kind === 'gate1') return tab.value === 'spec'
  if (target.kind === 'gate2') return tab.value === 'plan' && planFocusPath.value === `plan/${target.planId}.yaml`
  return tab.value === 'tca' && tcaFocusTaskId.value === target.taskId
}
function doGoResubmit(payload: { gate: string; subject: string }) {
  goResubmitError.value = ''
  const target = resolveResubmitTarget(payload.gate, payload.subject)
  if (!target) {
    goResubmitError.value = t('app.goResubmit.integrityError')
    return
  }
  if (target.kind === 'gate1') {
    tab.value = 'spec'
  } else if (target.kind === 'gate2') {
    tab.value = 'plan'
    planFocusPath.value = `plan/${target.planId}.yaml`
  } else {
    tab.value = 'tca'
    tcaFocusTaskId.value = target.taskId
  }
}
// Task 16：表示圖層——spec/context-map/*.mmd 的瀏覽／監看／重渲染 view（M2 非圖形編輯器）
const diagramFiles = ref<string[]>([])
const diagramPath = ref('')
async function refreshDiagramFiles() {
  try {
    const files = (await SpecList()) ?? []
    diagramFiles.value = files
      .map(f => f.path)
      .filter(p => p.startsWith('spec/context-map/') && p.endsWith('.mmd'))
    if (!diagramPath.value && diagramFiles.value.length) diagramPath.value = diagramFiles.value[0]
  } catch { /* dev 無綁定時忽略 */ }
}
watch(tab, t => { if (t === 'diagram') void refreshDiagramFiles() }) // 切到表示圖 tab 時重新掃 spec/context-map/*.mmd，避免新增檔案要重啟才看得到
const timelineOpen = ref(load('wb.tl.open', true)) // VS Code panel 慣例：可摺疊＋記憶
const timelineHeight = ref(load('wb.tl.height', 180)) // 拖高＋記憶（M1.5 T5）
const gateWidth = ref(load('wb.gate.width', 280)) // gate 面板拖寬＋記憶（同 timeline 拖高 pattern）
const selectedFile = ref('')
// selectPreviewFile（A1a-1 缺口 2 修正）：FileTree 的 @select handler 原本先設
// selectedFile 才呼叫 switchTab（switchTab 內才擋 busy），忙碌時被拒絕仍會留下
// 「selectedFile 已換但 tab 沒切」的部分狀態。改為先檢查再改任何狀態，busy 時
// 整個函式不做事——與 switchTab／onGoResubmit 的攔截順序一致。
function selectPreviewFile(p: string) {
  guardedNav(() => { selectedFile.value = p; tab.value = 'preview' },
    () => tab.value === 'preview' && selectedFile.value === p)
}
const cliInfo = ref<Record<string, string>>({})
watch(timelineOpen, v => save('wb.tl.open', v))
watch(timelineHeight, v => save('wb.tl.height', v))
watch(gateWidth, v => save('wb.gate.width', v))

// tlUnread：**timeline 收合期間**抵達的錯誤數（Task 2a rev2 review C2）。
//
// 為什麼需要：workspace 通知與 lifecycle 拒絕（registry uncertain latch、
// 建立／移除／開新對話失敗）唯一的使用者出口就是 Timeline，而 Timeline 掛在
// `v-show="timelineOpen"` 之下，`timelineOpen` 又被寫進 localStorage——使用者
// 收合過一次就**跨重啟保持收合**。沒有 badge 的話，那個狀態下這條出口的可見度
// 是零，後端 fail loud 得再大聲也沒用。
//
// 這不是第三條通知管道，是讓現有那一條在收合狀態下仍然可靠：只在 toggle 上
// 顯示一個計數，不搶焦點、不強制展開。展開即歸零（使用者已經看到內容了）。
// 來源是 store 的**單調** errorSeq，不是 `s.timeline` 的投影（rev3 review）：
// 那個 getter 只讀 focused view，非 focus pane 的錯誤不會被算到（漏報），而且
// 切 pane 會讓數字上下跳、把已讀的重新算成未讀（誤報）。
const tlUnread = ref(0)
watch(() => s.errorSeq, (now, prev) => {
  if (!timelineOpen.value) tlUnread.value += now - prev
})
watch(timelineOpen, v => { if (v) tlUnread.value = 0 })

// latchForcedOpen：registry uncertain latch 抵達時**強制展開一次**（one-shot）。
//
// 為什麼 badge 不夠：latch 的成本不對稱——它是「必須重啟、之後每個 lifecycle
// 操作都會被拒」的狀態，使用者晚一分鐘看到就是多按 N 次都失敗，跟一般
// stream_error 不是同一個等級。
//
// 這**不是**第三條通知管道：出口仍然是 Timeline 那一條，只是保證它在那一刻是
// 開的。one-shot flag 讓使用者之後可以自己收合，不會被反覆搶走畫面。
//
// **已知副作用**：`timelineOpen` 有一個 watcher 會 save 進 localStorage，所以
// 強制展開會**改寫使用者記憶的收合偏好**。判斷是可接受——latch 之後使用者本來
// 就該看 timeline，而他隨時可以再收合（收合同樣會被記住）。
const latchForcedOpen = ref(false)
watch(() => s.latchSeq, n => {
  if (n > 0 && !latchForcedOpen.value) {
    latchForcedOpen.value = true
    timelineOpen.value = true
  }
})

// Timeline 拖高：resize handle 垂直拖曳
let dragStartY = 0
let dragStartH = 0
function onResizeMove(e: MouseEvent) {
  timelineHeight.value = Math.min(600, Math.max(80, dragStartH + (dragStartY - e.clientY)))
}
function onResizeEnd() {
  window.removeEventListener('mousemove', onResizeMove)
  window.removeEventListener('mouseup', onResizeEnd)
}
function onResizeStart(e: MouseEvent) {
  dragStartY = e.clientY
  dragStartH = timelineHeight.value
  window.addEventListener('mousemove', onResizeMove)
  window.addEventListener('mouseup', onResizeEnd)
}

// Gate 面板拖寬：resize handle 水平拖曳（往左拖＝變寬，鏡射 timeline 拖高 pattern）
let dragStartX = 0
let dragStartW = 0
function onGateResizeMove(e: MouseEvent) {
  gateWidth.value = Math.min(600, Math.max(200, dragStartW + (dragStartX - e.clientX)))
}
function onGateResizeEnd() {
  window.removeEventListener('mousemove', onGateResizeMove)
  window.removeEventListener('mouseup', onGateResizeEnd)
}
function onGateResizeStart(e: MouseEvent) {
  dragStartX = e.clientX
  dragStartW = gateWidth.value
  window.addEventListener('mousemove', onGateResizeMove)
  window.addEventListener('mouseup', onGateResizeEnd)
}

// 快捷鍵：Cmd+1/2 切 pane 焦點、Cmd+K 聚焦輸入框（Esc 由 ApprovalDialog 處理）
// ——Task 26 之後 pane 綁 WSID，不再是 provider tab。
function onGlobalKeydown(e: KeyboardEvent) {
  if (!e.metaKey) return
  if (e.key === '1') { e.preventDefault(); s.setFocus(0) }
  else if (e.key === '2') { e.preventDefault(); s.setFocus(1) }
  else if (e.key === 'k') {
    e.preventDefault()
    document.querySelector<HTMLTextAreaElement>('.composer textarea')?.focus()
  }
}
// CLIInfo ready 契約（spec 2026-08-25-cliinfo-late-connect-design.md §3）：
// request sequencing——每次 refresh 取號，回覆完成時若其後已有更新的 request
// 發出就整筆丟棄（最新 request 優先）。ready=true 的回覆之間也可能不同
// （startupError 在 ready 後仍可能被 fail-loud 路徑追加），所以不能只看 ready。
let cliInfoReq = 0
async function refreshCliInfo() {
  const token = ++cliInfoReq
  try {
    const info = await CLIInfo()
    if (token === cliInfoReq) {
      cliInfo.value = info
      // B4（spec §5.6）：先等 CLIInfo ready，再查 workspace 確認狀態。未 ready 時後端的
      // WorkspaceConfirmationStatus 會被 lifecycle 拒絕，store 維持封鎖；cli-ready 事件
      // 到達時 refreshCliInfo 會再走一次。
      // B3b-ready：只在 CLIInfo 成功、token 最新且已寫入 cliInfo.value、ready === 'true' 時
      // 呼叫 ReadyAck；失敗時不中斷 mount／refresh，後續 refresh 仍可重試。
      if (info.ready === 'true') {
        try {
          await wailsBindings.ReadyAck()
        } catch (err) {
          console.warn('ReadyAck failed:', err)
        }
        await refreshWorkspaceConfirmation()
      }
    }
  } catch { /* dev 無綁定時忽略 */ }
}

// refreshWorkspaceConfirmation：store 自己做 request sequencing（晚到的舊回應整筆丟棄）、
// 失敗時維持封鎖（fail closed）。重新掛載只會重新查詢，不會自動確認。
async function refreshWorkspaceConfirmation() {
  await wsc.refresh(wailsBindings.WorkspaceConfirmationStatus)
}

// wailsDisposers：onMounted 註冊的 Wails listener 全部收在這裡，unmount 一併清
// ——不清的 handler 會在 HMR／重掛後對著舊的 store instance 繼續收事件。
// undefined guard：測試 mock 的 EventsOn 可能不回傳 disposer。
const wailsDisposers: Array<(() => void) | undefined> = []
onUnmounted(() => {
  window.removeEventListener('keydown', onGlobalKeydown)
  for (const dispose of wailsDisposers) dispose?.()
})

onMounted(async () => {
  window.addEventListener('keydown', onGlobalKeydown)
  s.setBindings(wailsBindings)
  wailsDisposers.push(EventsOn('workbench:event', (e: any) => {
    const dst = routeEnvelope(e)
    if (dst === 'gate') gate.applyGateEvent(e)
    else if (dst === 'assist') assist.applyAssistEvent(e)
    else if (dst === 'plan') plan.applyAssistEvent(e)
    else if (dst === 'evidence') evidence.applyEvidenceEvent(e)
    // workspace scope 但非 gate／evidence 的事件（replay index degraded、codex
    // broadcast、dispatch fail loud）——此前全被丟進 gate store 靜默丟棄。
    else if (dst === 'notice') s.applyNotice(e)
    else s.apply(e)
  }))
  wailsDisposers.push(EventsOn('session:done', (d: any) => s.applyDone(d)))
  // 先訂閱後查詢（spec §3）：事件不可能落在「查完之後、訂閱之前」的縫裡。
  wailsDisposers.push(EventsOn('workbench:cli-ready', () => { void refreshCliInfo() }))
  // A2-1：後端在 reconcileGate1NotifyOnly() 已返回後才 emit（app.go:2633／2781）；
  // reconcile 可能失敗，這裡只是「該重讀一次」的訊號，權威仍是 EscalationList。
  wailsDisposers.push(EventsOn('spec:changed', () => { void refreshEscalation() }))
  wailsDisposers.push(EventsOn('plan:changed', () => { void refreshEscalation() }))
  // session 清單以 registry 為權威（ListSessions）；transcript 的視窗化載入是
  // Task 29 的 lazy load，這裡只 hydrate metadata。
  await refreshSessions()
  // §3.8「啟動只重建兩個釘選 pane」的**輸入**：registry 的 pane pins／focused
  // pane（§3.2.1 白名單）。必須排在 hydrateSessions 之後——restoreLayout 只釘
  // 已經有 metadata 的 WSID（見該 action 的說明）。失敗只記錄不擋啟動：拿不到
  // 排列的降級是「兩個 pane 是空的、使用者自己釘」，不該連 app 都開不起來。
  try {
    await s.restoreLayout(await wailsBindings.PaneLayout())
  } catch (e) {
    s.pushNotice(t('app.paneLayout.restoreFailed', { error: String(e) }))
  }
  await refreshCliInfo()
  await refreshGate() // 初始 hydrate：讓 restart 後既有的 pending/active/stale 項目立即可見
  await refreshEscalation()
  await refreshDiagramFiles()
})
</script>

<template>
  <div class="shell">
    <SettingsBar />
    <div class="meta" :title="JSON.stringify(cliInfo)">
      ws: {{ cliInfo.workspaceSource }} @ {{ cliInfo.workspace }} | tools: {{ cliInfo.toolsSource }} | node {{ cliInfo.node }}
      <span v-if="cliInfo.startupError" class="err">{{ t('app.startupError', { error: cliInfo.startupError }) }}</span>
    </div>
    <WorkspaceConfirmBanner :confirm="wailsBindings.ConfirmWorkspace" :refresh="refreshWorkspaceConfirmation" />
    <div class="body">
      <aside class="side">
        <div class="side-sessions"><SessionList /></div>
        <div class="side-files"><FileTree @select="selectPreviewFile" /></div>
      </aside>
      <main>
        <div v-if="pendingNav" class="unsaved-guard" data-test="unsaved-guard">
          <p>{{ t('unsaved.message') }}</p>
          <button data-test="unsaved-keep" @click="unsavedKeep">{{ t('unsaved.action.keep') }}</button>
          <button data-test="unsaved-discard" @click="unsavedDiscard">{{ t('unsaved.action.discard') }}</button>
        </div>
        <nav>
          <button :class="{ active: tab === 'chat' }" @click="switchTab('chat')">{{ t('app.tab.chat') }}</button>
          <button :class="{ active: tab === 'preview' }" @click="switchTab('preview')">{{ t('app.tab.preview') }}</button>
          <button :class="{ active: tab === 'spec' }" data-test="tab-spec" @click="switchTab('spec')">{{ t('app.tab.spec') }}</button>
          <button :class="{ active: tab === 'plan' }" @click="switchTab('plan')">{{ t('app.tab.plan') }}</button>
          <button :class="{ active: tab === 'diagram' }" @click="switchTab('diagram')">{{ t('app.tab.diagram') }}</button>
          <button :class="{ active: tab === 'dag' }" @click="switchTab('dag')">{{ t('app.tab.dag') }}</button>
          <button :class="{ active: tab === 'tca' }" @click="switchTab('tca')">{{ t('app.tab.tca') }}</button>
          <button :class="{ active: tab === 'taskrun' }" data-test="tab-taskrun" @click="switchTab('taskrun')">{{ t('app.tab.taskrun') }}</button>
        </nav>
        <DualPane v-show="tab === 'chat'" />
        <PreviewPane v-show="tab === 'preview'" :path="selectedFile" />
        <SpecWorkspace v-if="tab === 'spec'" :submit="submitSpecAndReload" @busy="workspaceBusy = $event" @dirty="workspaceDirty = $event" />
        <PlanWorkspace v-if="tab === 'plan'" :path="planFocusPath" :submit="submitPlanAndReload" :assist="planAssistAndReload" @escalate="onEscalate" @busy="workspaceBusy = $event" @dirty="workspaceDirty = $event" />
        <TcaWorkspace
          v-if="tab === 'tca'" :entries="gate.list" :load-decision-context="GateDecisionContext"
          :list-candidates="wailsBindings.EvidenceCommitCandidates" :validate-test-commit="wailsBindings.ValidateTestCommit"
          :register-mutation="wailsBindings.RegisterMutation" :run-evidence="runEvidenceAndReload"
          :get-evidence="wailsBindings.EvidenceGet" :submit-test-contract="submitTestContractAndReload"
          :focus-task-id="tcaFocusTaskId"
        />
        <TaskRunWorkspace
          v-if="tab === 'taskrun'"
          :entries="gate.list"
          :start-task-run="wailsBindings.StartTaskRunSession"
          :resume-task-run="wailsBindings.ResumeTaskRunSession"
          :list-task-runs="wailsBindings.ListTaskRuns"
          :detect-stale="wailsBindings.DetectTaskRunStale"
          :run-impl-evidence="wailsBindings.RunImplementationEvidence"
          :list-impl-evidence="wailsBindings.ListImplementationEvidence"
          :ensure-pull-request="wailsBindings.EnsureTaskRunPullRequest"
          :get-gate3-preview="wailsBindings.GetGate3Preview"
          :submit-gate3="submitGate3AndReload"
          :refresh-seq="taskRunRefreshSeq"
          @session-changed="refreshSessions"
          @gate-changed="onTaskRunGateChanged"
        />
        <div v-show="tab === 'diagram'" class="diagram-tab">
          <div class="diagram-files">
            <button v-for="f in diagramFiles" :key="f" :class="{ active: f === diagramPath }"
              @click="diagramPath = f">{{ f }}</button>
          </div>
          <DiagramPane :path="diagramPath" />
        </div>
        <DagPane v-if="tab === 'dag'" @select-task="onSelectTask" />
      </main>
      <div class="gate-resize" :title="t('app.resize.width')" @mousedown.prevent="onGateResizeStart" />
      <aside class="gate-panel" :style="{ width: gateWidth + 'px' }">
        <nav class="side-nav">
          <button :class="{ active: sidePanel === 'gate' }" @click="sidePanel = 'gate'">{{ t('app.sideTab.gate') }}</button>
          <button :class="{ active: sidePanel === 'escalation' }" data-test="side-tab-escalation" @click="sidePanel = 'escalation'">
            {{ t('app.sideTab.escalation') }}
            <span v-if="escalationBadgeState?.kind === 'warn'" class="badge-count badge-warn" data-test="escalation-badge-warn">!</span>
            <span v-else-if="escalationBadgeState?.kind === 'count'" class="badge-count" data-test="escalation-badge">{{ escalationBadgeState.n }}</span>
          </button>
        </nav>
        <GateConsole
          v-show="sidePanel === 'gate'"
          :entries="gate.list" :decide="decideGate" :load-decision-context="GateDecisionContext"
          :get-evidence="wailsBindings.EvidenceGet" :degraded="gateDegraded" :highlight-id="highlightedApprovalId"
          @open-evidence="selectedEvidenceId = $event" @escalate="onEscalate" @go-resubmit="onGoResubmit"
        />
        <p v-if="gateError && sidePanel === 'gate'" class="gate-err">{{ gateError }}</p>
        <EscalationInbox
          v-show="sidePanel === 'escalation'"
          :entries="escalation.entries" :unavailable="escalation.unavailable" :prefill="escalatePrefill"
          :ack="wailsBindings.EscalationAck" :resolve="wailsBindings.EscalationResolve"
          :create="wailsBindings.EscalationCreate" :reload="refreshEscalation" @go-resubmit="onGoResubmit"
        />
        <p v-if="goResubmitError" class="gate-err" data-test="go-resubmit-error">{{ goResubmitError }}</p>
      </aside>
    </div>
    <div v-show="timelineOpen" class="tl-resize" :title="t('app.resize.height')" @mousedown.prevent="onResizeStart" />
    <div v-show="timelineOpen" class="tl" :style="{ height: timelineHeight + 'px' }"><Timeline /></div>
    <button class="tl-toggle" @click="timelineOpen = !timelineOpen">
      {{ (timelineOpen ? '▾ ' : '▸ ') + t('app.timeline.label') }}
      <span v-if="tlUnread > 0" class="tl-badge" data-test="tl-unread"
        :title="t('app.timeline.unreadTooltip')">{{ tlUnread }}</span>
    </button>
    <StatusBar />
    <ApprovalDialog />
    <EvidenceDetail
      :evidence-id="selectedEvidenceId" :get="wailsBindings.EvidenceGet"
      @close="selectedEvidenceId = ''" @escalate="onEscalate"
    />
  </div>
</template>

<style>
html, body, #app { height: 100%; margin: 0; }
body { background: var(--bg-app); color: var(--text); font-family: ui-sans-serif, system-ui, sans-serif; }
</style>

<style scoped>
.shell { display: flex; flex-direction: column; height: 100vh; }
.meta { font-size: 11px; color: var(--text-faint); padding: 0 10px 4px; text-align: left; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.meta .err { color: var(--err); margin-left: 8px; }
.body { flex: 1; display: flex; min-height: 0; }
aside { width: 220px; border-right: 1px solid var(--border); overflow-y: auto; }
.side { display: flex; flex-direction: column; }
.side-sessions { flex: 0 1 45%; overflow-y: auto; border-bottom: 1px solid var(--border); }
.side-files { flex: 1; overflow-y: auto; min-height: 0; }
.gate-panel { border-left: 1px solid var(--border); overflow-y: auto; flex-shrink: 0; display: flex; flex-direction: column; }
.gate-panel .side-nav { display: flex; gap: 4px; padding: var(--space-1) var(--space-2); border-bottom: 1px solid var(--border); flex-shrink: 0; }
.gate-panel .side-nav button { border: none; background: transparent; color: var(--text-muted); display: flex; align-items: center; gap: 4px; }
.gate-panel .side-nav .active { background: var(--bg-bubble-user); color: #fff; }
.badge-count { background: var(--err); color: #2a0d0b; border-radius: 999px; padding: 0 5px; font-size: 10px; font-weight: 700; }
.badge-warn { padding: 0 6px; } /* 警示徽章沿用 badge-count 底色，僅加寬容納「!」 */
.gate-err { color: var(--err); font-size: 11px; padding: 0 8px 8px; }
.gate-resize { width: 5px; cursor: col-resize; background: transparent; flex-shrink: 0; }
.gate-resize:hover { background: var(--accent); }
main { flex: 1; display: flex; flex-direction: column; min-width: 0; }
nav { display: flex; gap: 4px; padding: var(--space-1) var(--space-2); border-bottom: 1px solid var(--border); }
nav button { border: none; background: transparent; color: var(--text-muted); }
nav .active { background: var(--bg-bubble-user); color: #fff; }
main > :not(nav) { flex: 1; min-height: 0; }
.diagram-tab { display: flex; flex-direction: column; min-height: 0; }
.diagram-files { display: flex; gap: 4px; flex-wrap: wrap; padding: var(--space-1) var(--space-2); }
.diagram-files button.active { background: var(--bg-bubble-user); color: #fff; }
.diagram-tab > :not(.diagram-files) { flex: 1; min-height: 0; }
.tl { border-top: 1px solid var(--border); overflow: hidden; }
.tl-resize { height: 4px; cursor: row-resize; background: transparent; }
.tl-resize:hover { background: var(--accent); }
.tl-toggle { align-self: flex-start; font-size: 11px; background: none; border: none; color: var(--text-faint); cursor: pointer; padding: 2px 10px; }
.tl-badge { margin-left: 6px; background: var(--err); color: var(--bg-app); border-radius: 8px; padding: 0 5px; font-weight: 600; }
</style>
