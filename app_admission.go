package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/appcore"
	"github.com/slam0504/sdlc-workbench/internal/contract"
)

const defaultAdmissionSweepInterval = 30 * time.Second

func (a *App) withDefaultAdmissionHooks(cfg appcore.AdmissionConfig) appcore.AdmissionConfig {
	return cfg
}

func (a *App) ensureAdmission() *appcore.AdmissionController {
	a.admissionMu.Lock()
	defer a.admissionMu.Unlock()
	if a.admission == nil {
		a.admission = appcore.NewAdmissionController(a.withDefaultAdmissionHooks(appcore.DefaultAdmissionConfig()))
	}
	if a.admissionLogWarned == nil {
		a.admissionLogWarned = map[appcore.WSID]bool{}
	}
	if a.admissionTerminalAfterExceed == nil {
		a.admissionTerminalAfterExceed = map[appcore.WSID]bool{}
	}
	if a.pendingParkCleanup == nil {
		a.pendingParkCleanup = map[appcore.WSID][]*sessionHost{}
	}
	return a.admission
}

func (a *App) configureAdmission(cfg appcore.AdmissionConfig) *appcore.AdmissionController {
	a.admissionMu.Lock()
	defer a.admissionMu.Unlock()
	a.admissionLastWarnSig = ""
	a.admissionLogWarned = map[appcore.WSID]bool{}
	a.admissionTerminalAfterExceed = map[appcore.WSID]bool{}
	a.pendingParkCleanup = map[appcore.WSID][]*sessionHost{}
	a.admission = appcore.NewAdmissionController(a.withDefaultAdmissionHooks(cfg))
	return a.admission
}

func (a *App) setUsageSampler(fn func() appcore.UsageReading) {
	a.admissionMu.Lock()
	defer a.admissionMu.Unlock()
	a.admissionSampler = fn
}

func (a *App) checkPromptTurn(w appcore.WSID, contextBytes int, logBytes int64) error {
	return a.ensureAdmission().CheckPromptTurn(w, contextBytes, logBytes)
}

func (a *App) beginPromptTurn(w appcore.WSID, contextBytes int, logBytes int64) (*appcore.PromptTurnTicket, error) {
	return a.ensureAdmission().BeginPromptTurn(w, contextBytes, logBytes)
}

// tryObserveSessionLogBytes checks whether writing predicted log bytes for
// wsid stays within MaxLogBytes before touching disk, without acquiring
// Manager.mu (safe from Sink.Write, recorder pump, and wirelog callbacks).
func (a *App) tryObserveSessionLogBytes(w appcore.WSID, predicted int64) bool {
	if w == "" || predicted <= 0 {
		return true
	}
	res, err := a.ensureAdmission().TryObserveSessionLogBytes(w, predicted)
	if res.Exceeded && res.FirstExceeded {
		a.admissionMu.Lock()
		if a.admissionLogWarned == nil {
			a.admissionLogWarned = map[appcore.WSID]bool{}
		}
		firstWarn := !a.admissionLogWarned[w]
		if firstWarn {
			a.admissionLogWarned[w] = true
		}
		a.admissionMu.Unlock()
		if firstWarn {
			errMsg := ""
			if err != nil {
				errMsg = err.Error()
			}
			a.audit("admission_log_limit_exceeded", map[string]any{
				"wsid":      string(w),
				"attempted": predicted,
				"total":     res.Total,
				"error":     errMsg,
			})
			a.emit("admission:log-limit-exceeded", map[string]any{
				"wsid":  string(w),
				"total": res.Total,
				"error": errMsg,
			})
		}
	}
	return res.Allowed
}

func isTerminalStateChangeEnvelope(env contract.Envelope) bool {
	if env.Kind != string(contract.KindStateChange) {
		return false
	}
	return env.State == string(contract.StateDone) || env.State == string(contract.StateFailed)
}

func (a *App) allowTerminalStateChangeAfterLogExceed(w appcore.WSID) bool {
	if w == "" {
		return false
	}
	a.admissionMu.Lock()
	defer a.admissionMu.Unlock()
	if a.admissionTerminalAfterExceed == nil {
		a.admissionTerminalAfterExceed = map[appcore.WSID]bool{}
	}
	if a.admissionTerminalAfterExceed[w] {
		return false
	}
	a.admissionTerminalAfterExceed[w] = true
	return true
}

func (a *App) pendingParkCleanupFor(w appcore.WSID) []*sessionHost {
	a.admissionMu.Lock()
	defer a.admissionMu.Unlock()
	if len(a.pendingParkCleanup[w]) == 0 {
		return nil
	}
	return slices.Clone(a.pendingParkCleanup[w])
}

func (a *App) markPendingParkCleanup(w appcore.WSID, h *sessionHost) {
	if w == "" || h == nil {
		return
	}
	a.admissionMu.Lock()
	defer a.admissionMu.Unlock()
	if a.pendingParkCleanup == nil {
		a.pendingParkCleanup = map[appcore.WSID][]*sessionHost{}
	}
	if !slices.Contains(a.pendingParkCleanup[w], h) {
		a.pendingParkCleanup[w] = append(a.pendingParkCleanup[w], h)
	}
}

func (a *App) clearPendingParkCleanup(w appcore.WSID, h *sessionHost) {
	if w == "" || h == nil {
		return
	}
	a.admissionMu.Lock()
	defer a.admissionMu.Unlock()
	if a.pendingParkCleanup == nil {
		return
	}
	list := a.pendingParkCleanup[w]
	if len(list) == 0 {
		return
	}
	filtered := slices.DeleteFunc(list, func(item *sessionHost) bool {
		return item == h
	})
	if len(filtered) == 0 {
		delete(a.pendingParkCleanup, w)
	} else {
		a.pendingParkCleanup[w] = filtered
	}
}

type admissionAuditSink struct {
	a     *App
	inner appcore.AuditSink
}

func (s *admissionAuditSink) Write(env contract.Envelope) (appcore.AppendReceipt, error) {
	if env.WorkspaceSessionID != "" {
		wsid := appcore.WSID(env.WorkspaceSessionID)
		if b, merr := json.Marshal(env); merr == nil {
			predicted := int64(len(b) + 1)
			if !s.a.tryObserveSessionLogBytes(wsid, predicted) {
				// Preserve the single terminal state_change boundary (done/failed) so
				// replayindex closes open turns cleanly and restarts do not misclassify
				// completed turns as interrupted, while suppressing all high-frequency
				// non-terminal events.
				if isTerminalStateChangeEnvelope(env) && s.a.allowTerminalStateChangeAfterLogExceed(wsid) {
					return s.inner.Write(env)
				}
				return appcore.AppendReceipt{}, nil
			}
		}
	}
	return s.inner.Write(env)
}

func (s *admissionAuditSink) Close() error {
	return s.inner.Close()
}

func (a *App) newAdmissionSink(inner appcore.AuditSink) appcore.AuditSink {
	if inner == nil {
		return nil
	}
	return &admissionAuditSink{a: a, inner: inner}
}

func isBenignIdleParkErr(err error) bool {
	return errors.Is(err, appcore.ErrProviderBusy) ||
		errors.Is(err, appcore.ErrSubmitActive) ||
		errors.Is(err, appcore.ErrStartInProgress) ||
		errors.Is(err, appcore.ErrEndInProgress) ||
		errors.Is(err, appcore.ErrResetInProgress) ||
		errors.Is(err, appcore.ErrSessionNotFound) ||
		errors.Is(err, appcore.ErrClosed)
}

func (a *App) strictHostTeardown(w appcore.WSID, fallbackProvider contract.Provider, host *sessionHost) (func() bool, func() error) {
	p := fallbackProvider
	if host != nil && host.provider != "" {
		p = host.provider
	}
	if p == contract.ProviderClaude {
		return nil, func() error {
			if host == nil {
				return errors.New("no active claude session")
			}
			return a.claudeIdleParkTeardown(host)
		}
	}
	busy := func() bool { return host != nil && host.runner != nil && host.runner.ActiveTurnID() != "" }
	tear := func() error {
		return a.codexTeardown(w, host)
	}
	return busy, tear
}

func (a *App) runTrackedHostTeardown(w appcore.WSID, fallbackProvider contract.Provider, host *sessionHost) error {
	if host != nil {
		a.markPendingParkCleanup(w, host)
	}
	if hook := a.hookIdleParkTeardown; hook != nil {
		if err := hook(w, host); err != nil {
			return err
		}
	}
	_, tear := a.strictHostTeardown(w, fallbackProvider, host)
	err := tear()
	if err == nil && host != nil {
		a.clearPendingParkCleanup(w, host)
	}
	return err
}

// drainPendingParkCleanup retries cleanup for every unconfirmed host tracked
// under w, clearing each host individually only after confirmed release.
// Unconfirmed hosts stay tracked so subsequent sweeps or RemoveSession retries
// never drop older residual targets or release admission capacity early.
func (a *App) drainPendingParkCleanup(w appcore.WSID, fallbackProvider contract.Provider) error {
	pending := a.pendingParkCleanupFor(w)
	if len(pending) == 0 {
		return nil
	}
	var errs []error
	for _, host := range pending {
		if host == nil {
			continue
		}
		if err := a.runTrackedHostTeardown(w, fallbackProvider, host); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if rem := a.pendingParkCleanupFor(w); len(rem) > 0 {
		return fmt.Errorf("app: pending cleanup remains for %s (%d host(s))", w, len(rem))
	}
	return nil
}

func (a *App) suspendIdleSession(w appcore.WSID, p contract.Provider) error {
	if a.manager == nil {
		return nil
	}
	if h := a.hookBeforeIdleParkSuspend; h != nil {
		if err := h(w); err != nil {
			return err
		}
	}
	h := a.hostFor(w)
	busyCheck, _ := a.strictHostTeardown(w, p, h)
	teardownCalled := false
	wrappedTeardown := func() error {
		teardownCalled = true
		return a.runTrackedHostTeardown(w, p, h)
	}

	err := appcore.IdleParkFlow(a.manager, w, busyCheck, wrappedTeardown)
	if err != nil {
		return err
	}
	// If Manager already transitioned to phaseIdle (ErrNoSession), IdleParkFlow
	// returns nil without invoking teardown. When a live host still exists for w,
	// tear it down before draining any unconfirmed residual cleanup targets.
	if !teardownCalled && h != nil {
		if busyCheck != nil && busyCheck() {
			return appcore.ErrProviderBusy
		}
		if err := wrappedTeardown(); err != nil {
			return err
		}
	}
	return a.drainPendingParkCleanup(w, p)
}

func (a *App) parkIdleSessions() {
	adm := a.ensureAdmission()
	candidates := adm.IdleCandidates()
	for _, cand := range candidates {
		if a.phaseNow() == phaseShuttingDown {
			return
		}
		if h := a.hookAfterIdleParkCheck; h != nil {
			h(cand.WSID)
		}
		if _, ok := adm.TryBeginPark(cand.WSID); !ok {
			continue
		}
		if err := a.suspendIdleSession(cand.WSID, cand.Provider); err != nil {
			adm.CancelPark(cand.WSID)
			if !isBenignIdleParkErr(err) {
				a.audit("admission_park_suspend_error", map[string]any{
					"wsid":     string(cand.WSID),
					"provider": string(cand.Provider),
					"error":    err.Error(),
				})
			}
			continue
		}
		if prov, committed := adm.CommitPark(cand.WSID); committed {
			a.audit("admission_session_parked", map[string]any{
				"wsid":     string(cand.WSID),
				"provider": string(prov),
			})
			a.emit("admission:session-parked", map[string]any{
				"wsid":     string(cand.WSID),
				"provider": string(prov),
			})
		}
	}
}

func (a *App) sampleUsage() appcore.UsageReading {
	a.admissionMu.Lock()
	sampler := a.admissionSampler
	prevCPU := a.admissionPrevCPU
	prevWall := a.admissionPrevWall
	a.admissionMu.Unlock()
	if sampler != nil {
		return sampler()
	}
	reading, nextCPU, nextWall := appcore.SampleProcessUsage(prevCPU, prevWall)
	a.admissionMu.Lock()
	a.admissionPrevCPU = nextCPU
	a.admissionPrevWall = nextWall
	a.admissionMu.Unlock()
	return reading
}

// sweepAdmission executes one idle-parking pass and one CPU/RSS usage evaluation
// pass, emitting audit records and UI events when watermarks are breached.
func (a *App) sweepAdmission() appcore.UsageReport {
	if a.phaseNow() == phaseShuttingDown {
		return appcore.UsageReport{}
	}
	a.parkIdleSessions()
	adm := a.ensureAdmission()
	report := adm.EvaluateUsage(a.sampleUsage())
	a.emitUsageWarningsIfChanged(report)
	return report
}

func (a *App) emitUsageWarningsIfChanged(report appcore.UsageReport) {
	if !report.HasWarnings() {
		a.admissionMu.Lock()
		a.admissionLastWarnSig = ""
		a.admissionMu.Unlock()
		return
	}
	parts := make([]string, len(report.Warnings))
	warningsPayload := make([]map[string]any, len(report.Warnings))
	for i, w := range report.Warnings {
		parts[i] = fmt.Sprintf("%s:%s", w.Metric, w.Status)
		warningsPayload[i] = map[string]any{
			"metric":    w.Metric,
			"status":    string(w.Status),
			"current":   w.Current,
			"threshold": w.Threshold,
			"message":   w.Message,
		}
	}
	slices.Sort(parts)
	sig := strings.Join(parts, "|")

	a.admissionMu.Lock()
	if a.admissionLastWarnSig == sig {
		a.admissionMu.Unlock()
		return
	}
	a.admissionLastWarnSig = sig
	a.admissionMu.Unlock()

	payload := map[string]any{
		"source":          report.Reading.Source,
		"warnings":        warningsPayload,
		"unknown_metrics": report.UnknownMetrics,
		"partial_metrics": report.PartialMetrics,
		"evaluated_at":    report.EvaluatedAt.UTC().Format(time.RFC3339Nano),
	}
	a.audit("admission_usage_warning", payload)
	a.emit("admission:usage-warning", payload)
}

func (a *App) startAdmissionMonitor(interval time.Duration) {
	if interval <= 0 {
		interval = defaultAdmissionSweepInterval
	}
	a.stopAdmissionMonitor()
	if a.phaseNow() == phaseShuttingDown {
		return
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	a.admissionMu.Lock()
	a.admissionMonitorStop = stop
	a.admissionMonitorDone = done
	a.admissionMu.Unlock()

	var ctxDone <-chan struct{}
	if a.ctx != nil {
		ctxDone = a.ctx.Done()
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer func() {
			ticker.Stop()
			close(done)
		}()
		for {
			select {
			case <-stop:
				return
			case <-ctxDone:
				return
			case <-ticker.C:
				if a.phaseNow() == phaseShuttingDown {
					return
				}
				a.sweepAdmission()
			}
		}
	}()
}

func (a *App) stopAdmissionMonitor() {
	a.admissionMu.Lock()
	stop := a.admissionMonitorStop
	done := a.admissionMonitorDone
	a.admissionMonitorStop = nil
	a.admissionMonitorDone = nil
	a.admissionMu.Unlock()
	if stop == nil {
		return
	}
	close(stop)
	if done != nil {
		<-done
	}
}
