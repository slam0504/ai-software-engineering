import { createPinia, setActivePinia } from 'pinia'
import { describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import type { VueWrapper } from '@vue/test-utils'

// App.vue smoke test（Task 28 review round 1）——reviewer 抓到的真缺口：
// SessionList（Task 27）與 DualPane（Task 28）是否真的掛進 App.vue 沒有任何
// 測試守門，之前完全靠人工走查。這裡只做 shallow 層級：兩個 wailsjs module 全
// mock（App.vue 的 onMounted 會直接呼叫 EventsOn／ListSessions／CLIInfo／
// GateList／SpecList，未 mock 會在 jsdom 撞 `window.go`/`window.runtime`
// undefined），子元件一律 shallow stub，只斷言「掛沒掛上去」，不驗內部行為
// （那是各元件自己的測試檔的事）。
const wailsAppMocks = vi.hoisted(() => ({
  CLIInfo: vi.fn(async () => ({})),
  GateDecide: vi.fn(), GateDecisionContext: vi.fn(),
  GateList: vi.fn(async () => [] as any[]),
  ListSessions: vi.fn(async () => []),
  SpecList: vi.fn(async () => []),
  StartSession: vi.fn(), SendMessage: vi.fn(), EndSession: vi.fn(), NewSession: vi.fn(),
  TerminateSession: vi.fn(), CreateSession: vi.fn(), RemoveSession: vi.fn(),
  RecoverCodexRecording: vi.fn(), LoadTurnsBefore: vi.fn(),
  // PaneLayout／SetPaneLayout：pane pins 持久化（owner review 修正 3）。
  // **少了它們這個檔仍會綠，但綠得沒有意義**——App.vue 的 onMounted 會撞
  // 「No "PaneLayout" export is defined on the mock」，被它自己的 catch 接住、
  // 塞一筆 notice，還原路徑在這個檔從沒被執行過。本檔沒有錯誤計數斷言，所以
  // 那條失敗分支是靜默的（失效形狀 (E)：測試環境本身量不出那個效果）。
  //
  // 通則：**任何 mock 這個 module 的測試檔，都有跟著 production binding 一起
  // 補的義務**；目前靠人工，沒有機制守（見 pane-pins-report.md §6 的流程缺口）。
  PaneLayout: vi.fn(async () => ({ pins: ['', ''], focused: '' })),
  SetPaneLayout: vi.fn(async () => undefined),
  RegisterMutation: vi.fn(), RunEvidence: vi.fn(), EvidenceGet: vi.fn(),
  SubmitTestContract: vi.fn(), ValidateTestCommit: vi.fn(), EvidenceCommitCandidates: vi.fn(),
  EscalationList: vi.fn(async () => [] as any[]), EscalationCreate: vi.fn(), EscalationAck: vi.fn(), EscalationResolve: vi.fn(),
  WorkspaceConfirmationStatus: vi.fn(async () => ({ required: false, confirmed: false, workspace: '/w', source: 'env', reasons: [] as string[] })),
  ConfirmWorkspace: vi.fn(async (_p: string) => {}),
  ReadyAck: vi.fn(async () => {}),
  // A2-1：Spec／Plan 送核與 Plan assist——App.vue 用 withEscalationReload 包裝
  // 這三個綁定，未 mock 時 props('submit')／props('assist') 呼叫會撞 window.go。
  SubmitForApproval: vi.fn(), SubmitPlanForApproval: vi.fn(), PlanAssist: vi.fn(),
  StartTaskRunSession: vi.fn(), ResumeTaskRunSession: vi.fn(),
  ListTaskRuns: vi.fn(async () => []), GetTaskRun: vi.fn(), DetectTaskRunStale: vi.fn(async () => []),
  RunImplementationEvidence: vi.fn(), ListImplementationEvidence: vi.fn(async () => []),
  EnsureTaskRunPullRequest: vi.fn(), GetGate3Preview: vi.fn(), SubmitGate3: vi.fn(),
  VerifyAuditLog: vi.fn(), AdmissionStatus: vi.fn(),
}))
vi.mock('../wailsjs/go/main/App', () => wailsAppMocks)
// A2-1：改成 hoisted 物件（原本直接 inline `{ EventsOn: vi.fn() }`）以便測試
// 用 mockImplementation 模擬 spec:changed／plan:changed handler 註冊。
const runtimeMocks = vi.hoisted(() => ({ EventsOn: vi.fn() }))
vi.mock('../wailsjs/runtime/runtime', () => runtimeMocks)

import App from './App.vue'
import DualPane from './components/DualPane.vue'
import SessionList from './components/SessionList.vue'
import SpecWorkspace from './components/SpecWorkspace.vue'
import PlanWorkspace from './components/PlanWorkspace.vue'
import TcaWorkspace from './components/TcaWorkspace.vue'
import TaskRunWorkspace from './components/TaskRunWorkspace.vue'
import GateConsole from './components/GateConsole.vue'
import PreviewPane from './components/PreviewPane.vue'
import FileTree from './components/FileTree.vue'
import { makeI18n } from './test/i18n'
import { useGate } from './stores/gate'
import { useEscalation } from './stores/escalation'
import { escalation } from '../wailsjs/go/models'

describe('App shell 接線（Task 28 review round 1：SessionList／DualPane 真的掛上去了嗎）', () => {
  it('左欄 .side-sessions 內有 SessionList，chat tab（預設）下有 DualPane', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const i18n = makeI18n()
    const w = shallowMount(App, { global: { plugins: [pinia, i18n] } })
    await flushPromises()
    expect(w.find('.side-sessions').findComponent(SessionList).exists()).toBe(true)
    expect(w.findComponent(DualPane).exists()).toBe(true)
  })

  // Task 2a rev2（矩陣 A 的啟動路徑那幾列）：registry 的 Open／Migrate／
  // BackfillResume 落盤失敗（含 dir-sync 失敗的 uncertain latch）發生在 UI 還沒
  // 開之前，**沒有任何 binding 呼叫端可以回錯**——唯一的使用者出口是
  // CLIInfo().startupError 渲染成的啟動列紅字。這條守它真的渲染得出來，不是
  // 只有 backend 把字串塞進 a.startupErr（失效形狀 (C)）。
  //
  // mutation：拿掉 App.vue `.meta` 裡的 `<span v-if="cliInfo.startupError">`
  // → 紅在「啟動失敗必須渲染」。
  it('startupError 渲染成啟動列紅字（registry 落盤失敗在啟動路徑的唯一出口）', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    wailsAppMocks.CLIInfo.mockResolvedValueOnce({
      startupError: 'session registry load failed: 檔案：/x/workspace-sessions.json 請先備份該檔',
    })
    const w = shallowMount(App, { global: { plugins: [pinia, makeI18n()] } })
    await flushPromises()
    const err = w.find('.meta .err')
    expect(err.exists(), '啟動失敗必須渲染').toBe(true)
    expect(err.text()).toContain('session registry load failed')
    expect(err.text()).toContain('/x/workspace-sessions.json')
  })
})

// A1a-1 缺口 2 修正：onGoResubmit／FileTree select handler 原本直接改 tab／
// planFocusPath／selectedFile，沒有經過 workspaceBusy 檢查——SpecWorkspace／
// PlanWorkspace 儲存中若被切走，會把進行中的寫入連同元件一起卸載（v-if）。
// 這裡在 App.vue 層級證明：busy 時兩個入口都被攔截、且不留下部分狀態變更；
// 非 busy 時兩者仍正常運作（避免只證明「永遠拒絕」）。
describe('App 寫入安全攔截（A1a-1 缺口 2）', () => {
  it('workspaceBusy 時 go-resubmit 不改變 tab／planFocusPath；解除後正常導航', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const w = shallowMount(App, { global: { plugins: [pinia, makeI18n()] } })
    await flushPromises()

    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    expect(planTabBtn, '找不到 plan tab 按鈕').toBeTruthy()
    await planTabBtn!.trigger('click') // 切到 plan tab（此時非 busy，允許）
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)
    expect(w.findComponent(PlanWorkspace).props('path')).toBeUndefined() // planFocusPath 初始未設

    w.findComponent(PlanWorkspace).vm.$emit('busy', true) // 工作區回報 busy（例如儲存中）
    await flushPromises()

    w.findComponent(GateConsole).vm.$emit('go-resubmit', { gate: 'gate2', subject: 'plan:P9' })
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).props('path')).toBeUndefined() // planFocusPath 未被改動
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false) // tab 未被切走

    w.findComponent(GateConsole).vm.$emit('go-resubmit', { gate: 'gate1', subject: '' })
    await flushPromises()
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false) // busy 時 gate1 目標也不導航到 spec

    w.findComponent(PlanWorkspace).vm.$emit('busy', false) // 解除 busy
    await flushPromises()
    w.findComponent(GateConsole).vm.$emit('go-resubmit', { gate: 'gate2', subject: 'plan:P9' })
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).props('path')).toBe('plan/P9.yaml') // 非 busy 時正常導航
  })

  it('workspaceBusy 時 FileTree select 不改變 selectedFile／tab；解除後正常運作', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const w = shallowMount(App, { global: { plugins: [pinia, makeI18n()] } })
    await flushPromises()

    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    await planTabBtn!.trigger('click') // 切到 plan tab（非 busy，允許）
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)
    expect(w.findComponent(PreviewPane).props('path')).toBe('') // selectedFile 初始為空字串

    w.findComponent(PlanWorkspace).vm.$emit('busy', true) // 工作區回報 busy
    await flushPromises()

    w.findComponent(FileTree).vm.$emit('select', 'spec/a.feature')
    await flushPromises()
    expect(w.findComponent(PreviewPane).props('path')).toBe('') // selectedFile 未被改動
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true) // tab 未被切到 preview（PlanWorkspace 仍掛著）

    w.findComponent(PlanWorkspace).vm.$emit('busy', false) // 解除 busy
    await flushPromises()
    w.findComponent(FileTree).vm.$emit('select', 'spec/a.feature')
    await flushPromises()
    expect(w.findComponent(PreviewPane).props('path')).toBe('spec/a.feature') // 非 busy 時正常選檔
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false) // tab 已切到 preview
  })
})

// A1a-2 expected-red 階段（App 層級切檔守衛）：SpecWorkspace／PlanWorkspace 目前
// 只把 busy（寫入中）往上 emit（見上面 @busy="workspaceBusy = $event"），沒有
// 「dirty（未儲存變更）」訊號；App.vue 的三個導航入口（tab 按鈕 switchTab／
// FileTree @select selectPreviewFile／GateConsole·EscalationInbox @go-resubmit
// onGoResubmit）也都還沒有任何 dirty 感知——外部 dirty 時導航會直接生效，不會
// 出現 keep／discard 選擇。
//
// 假設接口（不是已確認的 production 設計，只是「測試怎麼寫」的假設，供未來
// A1a-2 實作者參考／推翻）：假設 SpecWorkspace／PlanWorkspace 會新增一個
// `@dirty="workspaceDirty = $event"` emit（對稱於既有的 `@busy`），且 App.vue
// 會在自己的模板內（不是被 shallow stub 掉的子元件內）渲染
// `[data-test=unsaved-guard]`／`[data-test=unsaved-keep]`／
// `[data-test=unsaved-discard]`。下面用 `.vm.$emit('dirty', true)` 模擬這個
// 尚未存在的訊號，真正的 A1a-2 實作出來後，這裡的模擬方式與 DOM 斷言都可能
// 需要跟著調整——不是紅燈本身的問題。
describe('App 切檔守衛（A1a-2，expected-red，App 層級）', () => {
  function mustFind(w: VueWrapper<any>, selector: string) {
    const el = w.find(selector)
    expect(el.exists(), `找不到 ${selector}——尚未實作（expected-red）`).toBe(true)
    return el
  }

  async function mountOnSpecDirty() {
    const pinia = createPinia()
    setActivePinia(pinia)
    const w = shallowMount(App, { global: { plugins: [pinia, makeI18n()] } })
    await flushPromises()
    const specTabBtn = w.findAll('nav button').find(b => b.text() === '規格')
    expect(specTabBtn, '找不到規格 tab 按鈕').toBeTruthy()
    await specTabBtn!.trigger('click')
    await flushPromises()
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true)
    w.findComponent(SpecWorkspace).vm.$emit('dirty', true) // 假設接口，見上方 describe 註解
    await flushPromises()
    return w
  }

  async function mountOnPlanDirty() {
    const pinia = createPinia()
    setActivePinia(pinia)
    const w = shallowMount(App, { global: { plugins: [pinia, makeI18n()] } })
    await flushPromises()
    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    expect(planTabBtn, '找不到計畫 tab 按鈕').toBeTruthy()
    await planTabBtn!.trigger('click')
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)
    w.findComponent(PlanWorkspace).vm.$emit('dirty', true) // 假設接口，見上方 describe 註解
    await flushPromises()
    return w
  }

  it('G4-S-tab：Spec dirty 時點另一個 tab 按鈕→守衛出現、Spec 未被卸載、tab 未切走；keep 後維持原狀', async () => {
    const w = await mountOnSpecDirty()
    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    await planTabBtn!.trigger('click') // 嘗試切到 plan tab
    await flushPromises()

    mustFind(w, '[data-test=unsaved-guard]')
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true) // 未被 v-if 卸載（未儲存狀態不能隨 unmount 消失）
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false) // tab 未切走

    await mustFind(w, '[data-test=unsaved-keep]').trigger('click')
    await flushPromises()
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true)
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false)
  })

  it('G4-S-filetree：Spec dirty 時 FileTree 選檔→守衛出現、selectedFile／tab 未變；keep 後維持原狀', async () => {
    const w = await mountOnSpecDirty()
    w.findComponent(FileTree).vm.$emit('select', 'spec/other.feature')
    await flushPromises()

    mustFind(w, '[data-test=unsaved-guard]')
    expect(w.findComponent(PreviewPane).props('path')).toBe('') // selectedFile 未被改動
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true) // tab 未被切到 preview

    await mustFind(w, '[data-test=unsaved-keep]').trigger('click')
    await flushPromises()
    expect(w.findComponent(PreviewPane).props('path')).toBe('')
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true)
  })

  it('G4-S-goresubmit：Spec dirty 時 go-resubmit(gate2)→守衛出現、tab 未變（未切到 plan）；keep 後維持原狀', async () => {
    const w = await mountOnSpecDirty()
    w.findComponent(GateConsole).vm.$emit('go-resubmit', { gate: 'gate2', subject: 'plan:P9' })
    await flushPromises()

    mustFind(w, '[data-test=unsaved-guard]')
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true) // tab 仍在 spec
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false)

    await mustFind(w, '[data-test=unsaved-keep]').trigger('click')
    await flushPromises()
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true)
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false)
  })

  it('G4-P-tab：Plan dirty 時點另一個 tab 按鈕→守衛出現、Plan 未被卸載、tab 未切走；keep 後維持原狀', async () => {
    const w = await mountOnPlanDirty()
    const specTabBtn = w.findAll('nav button').find(b => b.text() === '規格')
    await specTabBtn!.trigger('click') // 嘗試切到 spec tab
    await flushPromises()

    mustFind(w, '[data-test=unsaved-guard]')
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false)

    await mustFind(w, '[data-test=unsaved-keep]').trigger('click')
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false)
  })

  it('G4-P-filetree：Plan dirty 時 FileTree 選檔→守衛出現、selectedFile／tab 未變；keep 後維持原狀', async () => {
    const w = await mountOnPlanDirty()
    w.findComponent(FileTree).vm.$emit('select', 'spec/other.feature')
    await flushPromises()

    mustFind(w, '[data-test=unsaved-guard]')
    expect(w.findComponent(PreviewPane).props('path')).toBe('')
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)

    await mustFind(w, '[data-test=unsaved-keep]').trigger('click')
    await flushPromises()
    expect(w.findComponent(PreviewPane).props('path')).toBe('')
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)
  })

  it('G4-P-goresubmit：Plan dirty 時 go-resubmit(gate1)→守衛出現、tab 未變（未切到 spec）；keep 後維持原狀', async () => {
    const w = await mountOnPlanDirty()
    w.findComponent(GateConsole).vm.$emit('go-resubmit', { gate: 'gate1', subject: '' })
    await flushPromises()

    mustFind(w, '[data-test=unsaved-guard]')
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true) // tab 仍在 plan
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false)

    await mustFind(w, '[data-test=unsaved-keep]').trigger('click')
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false)
  })

  it('G5-S-tab：G4-S-tab 情境下點 discard→導航真正完成，切到 plan tab', async () => {
    const w = await mountOnSpecDirty()
    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    await planTabBtn!.trigger('click')
    await flushPromises()

    await mustFind(w, '[data-test=unsaved-discard]').trigger('click')
    await flushPromises()

    expect(w.findComponent(PlanWorkspace).exists()).toBe(true) // 導航完成：切到 plan tab
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false)
  })

  it('G5-S-filetree：G4-S-filetree 情境下點 discard→導航真正完成，selectedFile 設定且切到 preview', async () => {
    const w = await mountOnSpecDirty()
    w.findComponent(FileTree).vm.$emit('select', 'spec/other.feature')
    await flushPromises()

    await mustFind(w, '[data-test=unsaved-discard]').trigger('click')
    await flushPromises()

    expect(w.findComponent(PreviewPane).props('path')).toBe('spec/other.feature')
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false) // tab 已切到 preview
  })

  it('G5-S-goresubmit：G4-S-goresubmit 情境下點 discard→導航真正完成，切到 plan tab 且 planFocusPath 設定', async () => {
    const w = await mountOnSpecDirty()
    w.findComponent(GateConsole).vm.$emit('go-resubmit', { gate: 'gate2', subject: 'plan:P9' })
    await flushPromises()

    await mustFind(w, '[data-test=unsaved-discard]').trigger('click')
    await flushPromises()

    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)
    expect(w.findComponent(PlanWorkspace).props('path')).toBe('plan/P9.yaml') // planFocusPath 已設定
  })

  it('G5-P-tab：G4-P-tab 情境下點 discard→導航真正完成，切到 spec tab', async () => {
    const w = await mountOnPlanDirty()
    const specTabBtn = w.findAll('nav button').find(b => b.text() === '規格')
    await specTabBtn!.trigger('click')
    await flushPromises()

    await mustFind(w, '[data-test=unsaved-discard]').trigger('click')
    await flushPromises()

    expect(w.findComponent(SpecWorkspace).exists()).toBe(true)
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false)
  })

  it('G5-P-filetree：G4-P-filetree 情境下點 discard→導航真正完成，selectedFile 設定且切到 preview', async () => {
    const w = await mountOnPlanDirty()
    w.findComponent(FileTree).vm.$emit('select', 'spec/other.feature')
    await flushPromises()

    await mustFind(w, '[data-test=unsaved-discard]').trigger('click')
    await flushPromises()

    expect(w.findComponent(PreviewPane).props('path')).toBe('spec/other.feature')
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false)
  })

  it('G5-P-goresubmit：G4-P-goresubmit 情境下點 discard→導航真正完成，切到 spec tab', async () => {
    const w = await mountOnPlanDirty()
    w.findComponent(GateConsole).vm.$emit('go-resubmit', { gate: 'gate1', subject: '' })
    await flushPromises()

    await mustFind(w, '[data-test=unsaved-discard]').trigger('click')
    await flushPromises()

    expect(w.findComponent(SpecWorkspace).exists()).toBe(true)
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false)
  })

  // G6-*-switchtab：owner 裁定（round 2）——G6 在 App 層也要驗「切分頁」入口，
  // 確認 A1a-1 既有的 workspaceBusy 攔截（switchTab 內 `if (workspaceBusy.value)
  // return`）不會被新的 dirty-guard 流程繞過。沿用既有的
  // `.vm.$emit('busy', true)` 模擬手法（A1a-1 既有機制，不是為本次新發明的
  // 介面）——不模擬 dirty，因為 G6 要證明的正是「busy 直接擋下，dirty-guard
  // 流程完全不介入」。App 層的 workspaceBusy 是單一 boolean，不分辨底層
  // busyReason 是 save／accept／bump（那個區分只存在於各工作區元件內部）；
  // save／accept 兩條、save／bump 兩條在 App 層機制完全相同，這裡仍依 owner
  // 要求各自命名一條，對應到元件層測過的三種底層狀態。四條都預期綠：不是
  // 「守衛缺元素」的紅燈缺口，而是攔截已經先擋下，dirty-guard 邏輯根本沒機會
  // 執行——綠得有意義，不是誤判。
  it('G6-S-save-switchtab：App 層——SpecWorkspace 回報 busy（對應 save 等待）時嘗試切分頁，被 A1a-1 既有機制直接擋下（busy＋dirty 同時成立；precedence 已實作，本條預期綠）', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const w = shallowMount(App, { global: { plugins: [pinia, makeI18n()] } })
    await flushPromises()
    const specTabBtn = w.findAll('nav button').find(b => b.text() === '規格')
    await specTabBtn!.trigger('click')
    await flushPromises()
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true)

    // busy 與 dirty **同時**成立才能證明優先順序：若實作先看 dirty 再看 busy，
    // 沒有 dirty 訊號的版本一樣會通過，這條就證明不了 A1a-1 優先（owner 2026-09-07）。
    w.findComponent(SpecWorkspace).vm.$emit('dirty', true)
    w.findComponent(SpecWorkspace).vm.$emit('busy', true) // 對應 SpecWorkspace busyReason='save'
    await flushPromises()

    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    await planTabBtn!.trigger('click') // busy 時嘗試切分頁離開 spec
    await flushPromises()

    expect(w.find('[data-test=unsaved-guard]').exists()).toBe(false) // A1a-1 既有 workspaceBusy 攔截直接擋下
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true) // tab 未被切走
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false)
  })

  it('G6-S-accept-switchtab：App 層——SpecWorkspace 回報 busy（對應 accept 等待）時嘗試切分頁，被 A1a-1 既有機制直接擋下（busy＋dirty 同時成立；precedence 已實作，本條預期綠）', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const w = shallowMount(App, { global: { plugins: [pinia, makeI18n()] } })
    await flushPromises()
    const specTabBtn = w.findAll('nav button').find(b => b.text() === '規格')
    await specTabBtn!.trigger('click')
    await flushPromises()
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true)

    w.findComponent(SpecWorkspace).vm.$emit('dirty', true) // busy＋dirty 同時成立，才驗得出 A1a-1 優先於 A1a-2 守衛
    w.findComponent(SpecWorkspace).vm.$emit('busy', true) // 對應 SpecWorkspace busyReason='accept'（App 層機制與 save 案例相同，見上方 describe 註解）
    await flushPromises()

    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    await planTabBtn!.trigger('click')
    await flushPromises()

    expect(w.find('[data-test=unsaved-guard]').exists()).toBe(false)
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true)
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false)
  })

  it('G6-P-save-switchtab：App 層——PlanWorkspace 回報 busy（對應 save 等待）時嘗試切分頁，被 A1a-1 既有機制直接擋下（busy＋dirty 同時成立；precedence 已實作，本條預期綠）', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const w = shallowMount(App, { global: { plugins: [pinia, makeI18n()] } })
    await flushPromises()
    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    await planTabBtn!.trigger('click')
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)

    w.findComponent(PlanWorkspace).vm.$emit('dirty', true) // busy＋dirty 同時成立，才驗得出 A1a-1 優先於 A1a-2 守衛
    w.findComponent(PlanWorkspace).vm.$emit('busy', true) // 對應 PlanWorkspace busyReason='save'
    await flushPromises()

    const specTabBtn = w.findAll('nav button').find(b => b.text() === '規格')
    await specTabBtn!.trigger('click') // busy 時嘗試切分頁離開 plan
    await flushPromises()

    expect(w.find('[data-test=unsaved-guard]').exists()).toBe(false)
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true) // tab 未被切走
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false)
  })

  it('G6-P-bump-switchtab：App 層——PlanWorkspace 回報 busy（對應 bump 等待）時嘗試切分頁，被 A1a-1 既有機制直接擋下（busy＋dirty 同時成立；precedence 已實作，本條預期綠）', async () => {
    const pinia = createPinia()
    setActivePinia(pinia)
    const w = shallowMount(App, { global: { plugins: [pinia, makeI18n()] } })
    await flushPromises()
    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    await planTabBtn!.trigger('click')
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)

    w.findComponent(PlanWorkspace).vm.$emit('dirty', true) // busy＋dirty 同時成立，才驗得出 A1a-1 優先於 A1a-2 守衛
    w.findComponent(PlanWorkspace).vm.$emit('busy', true) // 對應 PlanWorkspace busyReason='bump'（App 層機制與 save 案例相同，見上方 describe 註解）
    await flushPromises()

    const specTabBtn = w.findAll('nav button').find(b => b.text() === '規格')
    await specTabBtn!.trigger('click')
    await flushPromises()

    expect(w.find('[data-test=unsaved-guard]').exists()).toBe(false)
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true)
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false)
  })
  it('G8-S：同一次導覽只出現一次確認——切分頁時守衛只有一個，捨棄後完成導覽且不再跳第二次', async () => {
    const w = await mountOnSpecDirty()
    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    await planTabBtn!.trigger('click')
    await flushPromises()
    expect(w.findAll('[data-test=unsaved-guard]').length).toBe(1) // App 層與元件層不得各跳一次

    await mustFind(w, '[data-test=unsaved-discard]').trigger('click')
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true) // 導覽完成
    expect(w.findAll('[data-test=unsaved-guard]').length).toBe(0) // 不再出現第二次確認
  })

  it('H2-S：確認框開啟後才開始寫入——此時點捨棄不得離開；寫入結束後才可離開', async () => {
    const w = await mountOnSpecDirty()
    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    await planTabBtn!.trigger('click')
    await flushPromises()
    mustFind(w, '[data-test=unsaved-guard]')

    w.findComponent(SpecWorkspace).vm.$emit('busy', true) // 確認框開著時使用者按了儲存
    await flushPromises()
    await mustFind(w, '[data-test=unsaved-discard]').trigger('click')
    await flushPromises()
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true) // 寫入中不得離開
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false)
    mustFind(w, '[data-test=unsaved-guard]') // 確認框保留，供寫入結束後再選

    w.findComponent(SpecWorkspace).vm.$emit('busy', false) // 寫入完成
    await flushPromises()
    await mustFind(w, '[data-test=unsaved-discard]').trigger('click')
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true) // 這時才可離開
  })

  it('H3-S：點目前分頁不設守衛，且不得清掉 dirty——之後真正離開仍受保護', async () => {
    const w = await mountOnSpecDirty()
    const specTabBtn = w.findAll('nav button').find(b => b.text() === '規格')
    await specTabBtn!.trigger('click') // 目標就是目前分頁：不會改變任何東西
    await flushPromises()
    expect(w.find('[data-test=unsaved-guard]').exists()).toBe(false) // 不對無效導覽設守衛

    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    await planTabBtn!.trigger('click')
    await flushPromises()
    mustFind(w, '[data-test=unsaved-guard]') // dirty 未被錯誤清除，離開仍受保護
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false)
  })

  it('H4-S：重新送核導向到目前分頁（無實際導覽）不設守衛，dirty 保留', async () => {
    const w = await mountOnSpecDirty()
    w.findComponent(GateConsole).vm.$emit('go-resubmit', { gate: 'gate1', subject: 'spec:demo' })
    await flushPromises()
    expect(w.find('[data-test=unsaved-guard]').exists()).toBe(false) // gate1 目標就是 spec，無實際導覽
    expect(w.findComponent(SpecWorkspace).exists()).toBe(true)

    const planTabBtn = w.findAll('nav button').find(b => b.text() === '計畫')
    await planTabBtn!.trigger('click')
    await flushPromises()
    mustFind(w, '[data-test=unsaved-guard]') // dirty 仍在
  })

  it('H5-P：Gate 2 重新送核在同一分頁換檔——捨棄後新檔載入失敗、元件 dirty 未變（不重新 emit），App 仍須保留保護', async () => {
    // 反例情境（owner 2026-09-07 指出）：gate2 導覽維持 tab='plan'、只改
    // planFocusPath，PlanWorkspace **不會重新掛載**；若新檔 PlanRead 失敗，
    // PlanWorkspace 的錯誤路徑保留原 buffer／saved，dirty 沒變化也就不會再
    // emit。此時若 App 在捨棄當下就把 workspaceDirty 清成 false，之後再離開
    // 就會略過確認——未儲存內容因此可能被靜默丟棄。
    const w = await mountOnPlanDirty()
    w.findComponent(GateConsole).vm.$emit('go-resubmit', { gate: 'gate2', subject: 'plan:P9' })
    await flushPromises()
    mustFind(w, '[data-test=unsaved-guard]')

    await mustFind(w, '[data-test=unsaved-discard]').trigger('click')
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).exists()).toBe(true) // 同一分頁換檔：元件未重新掛載
    expect(w.findComponent(PlanWorkspace).props('path')).toBe('plan/P9.yaml')
    // 刻意不發新的 dirty 事件——對應「新檔載入失敗、元件 dirty 未變」

    const specTabBtn = w.findAll('nav button').find(b => b.text() === '規格')
    await specTabBtn!.trigger('click')
    await flushPromises()
    mustFind(w, '[data-test=unsaved-guard]') // 再次離開仍須確認
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false) // 未被靜默切走
  })

})

// A2-1：重載責任從各元件收回，改由 App.vue 用 withEscalationReload 包裝五個
// 綁定（Spec 送核、Plan 送核、Plan assist、TCA runEvidence／submitTestContract）
// ＋ decideGate 後補重載＋監聽既有 spec:changed／plan:changed 事件。這裡只證
// 明「重載真的被觸發、清單與 badge 反映重載結果」，不重驗各操作本身的行為
// （那是元件層測試的事）。
const openEntry = (id: string, state = 'open') => escalation.Entry.createFrom({
  Item: { _type: 'escalation_item', escalation_id: id, condition_key: 'missing-binding:gate1:workspace',
    occurrence: 1, source: 'system', source_ref: 'workspace', block_scope: 'workspace', hard: true,
    summary: 's', created_at: '2026-01-01T00:00:00Z' }, State: state,
})
const badgeText = (w: VueWrapper<any>) => w.find('[data-test=escalation-badge]').exists() ? w.find('[data-test=escalation-badge]').text() : ''

describe('A2-1：重載由 App 持有——工作區操作（含等待中切走）與 watcher 事件後，清單與 badge 同步', () => {
  async function mountAt(tab: '規格' | '計畫' | '測試契約核可') { // 文字依 i18n zh-TW（app.tab.*）
    const pinia = createPinia(); setActivePinia(pinia)
    const w = shallowMount(App, { global: { plugins: [pinia, makeI18n()] } })
    await flushPromises()
    await w.findAll('nav button').find(b => b.text() === tab)!.trigger('click')
    await flushPromises()
    return w
  }

  it('Plan 送核等待中切到對話分頁（PlanWorkspace 卸載）→ 失敗完成 → 清單出現 blocker、badge=1', async () => {
    const w = await mountAt('計畫')
    let rejectSubmit!: (e: unknown) => void
    wailsAppMocks.SubmitPlanForApproval.mockImplementationOnce(() => new Promise((_, rej) => { rejectSubmit = rej }))
    const submit = w.findComponent(PlanWorkspace).props('submit') as (id: string) => Promise<string>
    const p = submit('P1').catch(e => e)
    await w.findAll('nav button').find(b => b.text() === '對話')!.trigger('click')
    await flushPromises()
    expect(w.findComponent(PlanWorkspace).exists()).toBe(false)
    wailsAppMocks.EscalationList.mockResolvedValueOnce([openEntry('E1')])
    rejectSubmit(new Error('缺必要 binding'))
    await p; await flushPromises()
    expect(useEscalation().entries.map(e => e.Item.escalation_id)).toEqual(['E1'])
    expect(badgeText(w)).toBe('1')
  })

  it('Spec 送核等待中切走 → 成功完成 → 既有 blocker 轉 resolved、未解除項目清空、badge 消失', async () => {
    const w = await mountAt('規格')
    useEscalation().entries = [openEntry('E1')]
    await flushPromises()
    expect(badgeText(w)).toBe('1')
    let resolveSubmit!: (v: string) => void
    wailsAppMocks.SubmitForApproval.mockImplementationOnce(() => new Promise(r => { resolveSubmit = r }))
    const submit = w.findComponent(SpecWorkspace).props('submit') as () => Promise<string>
    const p = submit()
    await w.findAll('nav button').find(b => b.text() === '對話')!.trigger('click'); await flushPromises()
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false)
    wailsAppMocks.EscalationList.mockResolvedValueOnce([openEntry('E1', 'resolved')])
    resolveSubmit('approval-1')
    await expect(p).resolves.toBe('approval-1'); await flushPromises()
    expect(useEscalation().entries).toHaveLength(1) // resolved entry 仍在清單
    expect(useEscalation().entries[0].State).toBe('resolved')
    expect(useEscalation().unresolvedCount).toBe(0)
    expect(badgeText(w)).toBe('')
  })

  it('Plan assist 完成（失敗／成功）後都重載，清單反映 planner 項的建立與解除', async () => {
    const w = await mountAt('計畫')
    const assist = w.findComponent(PlanWorkspace).props('assist') as (p: string, q: string) => Promise<string>
    wailsAppMocks.PlanAssist.mockRejectedValueOnce(new Error('planner-enforcement-preflight'))
    wailsAppMocks.EscalationList.mockResolvedValueOnce([openEntry('PF1')])
    await assist('claude', 'x').catch(() => {}); await flushPromises()
    expect(useEscalation().entries.map(e => e.Item.escalation_id)).toEqual(['PF1'])
    expect(badgeText(w)).toBe('1')
    wailsAppMocks.PlanAssist.mockResolvedValueOnce('corr-1')
    wailsAppMocks.EscalationList.mockResolvedValueOnce([openEntry('PF1', 'resolved')])
    await assist('claude', 'x'); await flushPromises()
    expect(useEscalation().unresolvedCount).toBe(0)
    expect(badgeText(w)).toBe('')
    expect(w.findComponent(SpecWorkspace).exists()).toBe(false) // Spec 未掛載；SpecAssist 不包裝（D7）
  })

  it('TCA 的 run-evidence 與 submit-test-contract 包裝：成功回傳原值、失敗重拋原錯誤，兩者都重載', async () => {
    const w = await mountAt('測試契約核可')
    const base = wailsAppMocks.EscalationList.mock.calls.length
    const tca = w.findComponent(TcaWorkspace)
    wailsAppMocks.RunEvidence.mockResolvedValueOnce('EV1')
    await expect(tca.props('runEvidence')('A1', 'P1', 'T1', 'c0ffee', 'expected_red', '')).resolves.toBe('EV1')
    wailsAppMocks.SubmitTestContract.mockRejectedValueOnce(new Error('缺必要 binding'))
    await expect(tca.props('submitTestContract')('P1', 'T1', 'c0ffee', 'EV1', 'EV2', 'M1')).rejects.toThrow('缺必要 binding')
    expect(wailsAppMocks.EscalationList).toHaveBeenCalledTimes(base + 2)
  })

  it('decideGate 成功／失敗後都重載；失敗時 gateError 仍顯示', async () => {
    const w = await mountAt('計畫')
    const base = wailsAppMocks.EscalationList.mock.calls.length
    const decide = w.findComponent(GateConsole).props('decide')
    wailsAppMocks.GateDecide.mockResolvedValueOnce(undefined)
    await decide('A1', 'approved', '', []); await flushPromises()
    wailsAppMocks.GateDecide.mockRejectedValueOnce(new Error('blocked by escalation'))
    await decide('A1', 'approved', '', []); await flushPromises()
    expect(wailsAppMocks.EscalationList).toHaveBeenCalledTimes(base + 2)
    expect(w.find('.gate-err').text()).toContain('blocked by escalation') // App.vue:423，sidePanel 預設 gate
  })

  it('spec:changed／plan:changed（reconcile 已返回後送出）觸發重載，清單反映 stale 項', async () => {
    const handlers: Record<string, (p?: unknown) => void> = {}
    runtimeMocks.EventsOn.mockImplementation((name: string, h: (p?: unknown) => void) => { handlers[name] = h; return () => {} })
    const w = await mountAt('規格')
    wailsAppMocks.EscalationList.mockResolvedValueOnce([openEntry('S1')])
    handlers['spec:changed']?.('spec/a.feature'); await flushPromises()
    expect(useEscalation().entries.map(e => e.Item.escalation_id)).toEqual(['S1'])
    wailsAppMocks.EscalationList.mockResolvedValueOnce([])
    handlers['plan:changed']?.('plan/P1.yaml'); await flushPromises()
    expect(useEscalation().entries).toHaveLength(0)
    expect(badgeText(w)).toBe('')
  })

  it('重載失敗 → badge warn；下一次成功 → 恢復計數（清單與 badge 同源）', async () => {
    const w = await mountAt('規格')
    wailsAppMocks.SubmitForApproval.mockResolvedValue('approval-1')
    wailsAppMocks.EscalationList.mockRejectedValueOnce(new Error('journal degraded'))
    await (w.findComponent(SpecWorkspace).props('submit') as () => Promise<string>)(); await flushPromises()
    expect(w.find('[data-test=escalation-badge-warn]').exists()).toBe(true)
    wailsAppMocks.EscalationList.mockResolvedValueOnce([openEntry('E1')])
    await (w.findComponent(SpecWorkspace).props('submit') as () => Promise<string>)(); await flushPromises()
    expect(w.find('[data-test=escalation-badge-warn]').exists()).toBe(false)
    expect(badgeText(w)).toBe('1')
  })
})

describe('B3b-ready：App shell 的 ReadyAck 接線與失敗不中斷', () => {
  it('CLIInfo 回 ready=true 時呼叫 ReadyAck；ready!=true 或失敗時不呼叫；ReadyAck 失敗不中斷掛載', async () => {
    wailsAppMocks.ReadyAck.mockClear()
    wailsAppMocks.CLIInfo.mockResolvedValueOnce({ ready: 'false' })
    const pinia1 = createPinia(); setActivePinia(pinia1)
    shallowMount(App, { global: { plugins: [pinia1, makeI18n()] } })
    await flushPromises()
    expect(wailsAppMocks.ReadyAck).not.toHaveBeenCalled()

    wailsAppMocks.CLIInfo.mockRejectedValueOnce(new Error('offline'))
    const pinia2 = createPinia(); setActivePinia(pinia2)
    shallowMount(App, { global: { plugins: [pinia2, makeI18n()] } })
    await flushPromises()
    expect(wailsAppMocks.ReadyAck).not.toHaveBeenCalled()

    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    try {
      wailsAppMocks.CLIInfo.mockResolvedValueOnce({ ready: 'true', workspace: '/w', workspaceSource: 'env' })
      wailsAppMocks.ReadyAck.mockRejectedValueOnce(new Error('audit failed'))
      const pinia3 = createPinia(); setActivePinia(pinia3)
      const w3 = shallowMount(App, { global: { plugins: [pinia3, makeI18n()] } })
      await flushPromises()
      expect(wailsAppMocks.ReadyAck).toHaveBeenCalledTimes(1)
      expect(w3.find('.meta').text()).toContain('ws: env @ /w')
      expect(warn).toHaveBeenCalledTimes(1)
    } finally {
      warn.mockRestore()
    }
  })
})

describe('C1c：TaskRunWorkspace 接線與 GateEntry.terminal_cause / Gate 3 同步', () => {
  it('refreshGate 保留 terminal_cause，且切換到 taskrun 分頁掛載 TaskRunWorkspace、送核 Gate 3 重載 Gate／Escalation／Session', async () => {
    wailsAppMocks.GateList.mockResolvedValueOnce([
      { approval_id: 'G3-1', state: 'expired', gate: 'gate3_promotion', subject: 'taskrun:TR-1', terminal_cause: 'PR head mismatch' } as any,
    ])
    const pinia = createPinia(); setActivePinia(pinia)
    const w = shallowMount(App, { global: { plugins: [pinia, makeI18n()] } })
    await flushPromises()

    expect(useGate().entries['G3-1'].terminal_cause).toBe('PR head mismatch')

    await w.find('[data-test=tab-taskrun]').trigger('click')
    await flushPromises()
    const tr = w.findComponent(TaskRunWorkspace)
    expect(tr.exists()).toBe(true)

    const baseGate = wailsAppMocks.GateList.mock.calls.length
    const baseEsc = wailsAppMocks.EscalationList.mock.calls.length
    const baseSess = wailsAppMocks.ListSessions.mock.calls.length
    wailsAppMocks.SubmitGate3.mockResolvedValueOnce('G3-NEW')
    await expect((tr.props('submitGate3') as (input: any) => Promise<string>)({ task_run_id: 'TR-1', pr_number: 42 })).resolves.toBe('G3-NEW')
    await flushPromises()

    expect(wailsAppMocks.GateList).toHaveBeenCalledTimes(baseGate + 1)
    expect(wailsAppMocks.EscalationList).toHaveBeenCalledTimes(baseEsc + 1)
    expect(wailsAppMocks.ListSessions).toHaveBeenCalledTimes(baseSess + 1)
  })
})
