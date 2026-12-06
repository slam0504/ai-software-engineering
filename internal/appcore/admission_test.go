package appcore

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/contract"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestDefaultAdmissionConfigSanity(t *testing.T) {
	cfg := DefaultAdmissionConfig()
	if cfg.DefaultMaxSessionsPerProvider <= 0 {
		t.Fatalf("DefaultMaxSessionsPerProvider must be > 0, got %d", cfg.DefaultMaxSessionsPerProvider)
	}
	if cfg.IdleTimeout <= 0 {
		t.Fatalf("IdleTimeout must be > 0, got %v", cfg.IdleTimeout)
	}
	if cfg.CPUWarnPercent <= 0 || cfg.RSSWarnBytes == 0 {
		t.Fatalf("watermarks must be positive, got cpu=%v rss=%d", cfg.CPUWarnPercent, cfg.RSSWarnBytes)
	}
	if cfg.MaxContextBytes <= 0 || cfg.MaxLogBytes <= 0 || cfg.MaxConcurrentEvidenceRuns <= 0 {
		t.Fatalf("bounds must be positive: ctx=%d log=%d ev=%d",
			cfg.MaxContextBytes, cfg.MaxLogBytes, cfg.MaxConcurrentEvidenceRuns)
	}
}

func TestAdmissionPerProviderSessionLimitsAndDefensiveCopy(t *testing.T) {
	providerCaps := map[contract.Provider]int{
		contract.ProviderClaude: 2,
	}
	ac := NewAdmissionController(AdmissionConfig{
		DefaultMaxSessionsPerProvider: 1,
		MaxSessionsPerProvider:        providerCaps,
	})
	// Mutating caller map after construction must not alter controller limits.
	providerCaps[contract.ProviderClaude] = 99
	providerCaps[contract.ProviderCodex] = 99

	if err := ac.AdmitSession(contract.ProviderClaude, "w1"); err != nil {
		t.Fatalf("claude w1: %v", err)
	}
	if err := ac.AdmitSession(contract.ProviderClaude, "w2"); err != nil {
		t.Fatalf("claude w2: %v", err)
	}
	err := ac.AdmitSession(contract.ProviderClaude, "w3")
	if !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("expected ErrAdmissionRejected for claude w3, got %v", err)
	}
	var ae *AdmissionError
	if !errors.As(err, &ae) || ae.Dimension != "provider_session_limit" || ae.Current != 2 || ae.Limit != 2 {
		t.Fatalf("unexpected AdmissionError details: %+v (err=%v)", ae, err)
	}

	// Idempotent re-admit of an already-active WSID succeeds.
	if err := ac.AdmitSession(contract.ProviderClaude, "w1"); err != nil {
		t.Fatalf("idempotent re-admit w1: %v", err)
	}

	// Provider mismatch on existing WSID is rejected.
	if err := ac.AdmitSession(contract.ProviderCodex, "w1"); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("expected ErrAdmissionRejected on provider mismatch, got %v", err)
	}

	// Codex uses DefaultMaxSessionsPerProvider=1 independently of Claude.
	if err := ac.AdmitSession(contract.ProviderCodex, "c1"); err != nil {
		t.Fatalf("codex c1: %v", err)
	}
	if err := ac.AdmitSession(contract.ProviderCodex, "c2"); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("expected ErrAdmissionRejected for codex c2, got %v", err)
	}

	// Releasing frees capacity.
	ac.ReleaseSession("w1")
	if err := ac.AdmitSession(contract.ProviderClaude, "w3"); err != nil {
		t.Fatalf("claude w3 after release: %v", err)
	}
	if got := ac.ActiveSessionCount(contract.ProviderClaude); got != 2 {
		t.Fatalf("active claude count = %d, want 2", got)
	}

	// Invalid empty inputs.
	if err := ac.AdmitSession("", "x"); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("empty provider must reject, got %v", err)
	}
	if err := ac.AdmitSession(contract.ProviderClaude, ""); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("empty wsid must reject, got %v", err)
	}
}

func TestAdmissionIdleParkingAndTouchDeterministicClock(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	var parkedEvents []string
	var ac *AdmissionController
	ac = NewAdmissionController(AdmissionConfig{
		DefaultMaxSessionsPerProvider: 2,
		IdleTimeout:                   5 * time.Minute,
		Clock:                         clk.Now,
		OnPark: func(wsid WSID, provider contract.Provider) {
			// Verify hook runs outside controller mutex (calling Snapshot must not deadlock).
			snap := ac.Snapshot()
			parkedEvents = append(parkedEvents, fmt.Sprintf("%s:%s:active=%d", provider, wsid, snap.ActiveByProvider[provider]))
		},
	})

	if err := ac.AdmitSession(contract.ProviderClaude, "w-b"); err != nil {
		t.Fatal(err)
	}
	if err := ac.AdmitSession(contract.ProviderClaude, "w-a"); err != nil {
		t.Fatal(err)
	}

	// Advance 3 minutes, touch w-b so only w-a becomes idle at +5m.
	clk.Advance(3 * time.Minute)
	if err := ac.Touch("w-b"); err != nil {
		t.Fatalf("touch w-b: %v", err)
	}
	if got := ac.ParkIdle(); len(got) != 0 {
		t.Fatalf("expected no parked sessions at +3m, got %v", got)
	}

	// Advance +2m (total +5m for w-a, +2m for w-b).
	clk.Advance(2 * time.Minute)
	parked := ac.ParkIdle()
	if len(parked) != 1 || parked[0] != "w-a" {
		t.Fatalf("expected [w-a] parked, got %v", parked)
	}
	if st, ok := ac.SessionState("w-a"); !ok || st != AdmissionSessionParked {
		t.Fatalf("w-a state = (%q, %v), want parked", st, ok)
	}
	if len(parkedEvents) != 1 || parkedEvents[0] != "claude:w-a:active=1" {
		t.Fatalf("unexpected OnPark hook calls: %v", parkedEvents)
	}

	// Because w-a is parked, active count is 1/2 so w-c can be admitted.
	if err := ac.AdmitSession(contract.ProviderClaude, "w-c"); err != nil {
		t.Fatalf("admit w-c while w-a parked: %v", err)
	}
	if ac.ActiveSessionCount(contract.ProviderClaude) != 2 || ac.ParkedSessionCount(contract.ProviderClaude) != 1 {
		t.Fatalf("unexpected counts active=%d parked=%d",
			ac.ActiveSessionCount(contract.ProviderClaude), ac.ParkedSessionCount(contract.ProviderClaude))
	}

	// Touching w-a while active slots are 2/2 must fail closed without waking w-a.
	if err := ac.Touch("w-a"); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("expected ErrAdmissionRejected waking w-a at capacity, got %v", err)
	}
	if st, _ := ac.SessionState("w-a"); st != AdmissionSessionParked {
		t.Fatalf("w-a must stay parked when wake rejected, got %q", st)
	}

	// Release w-c, then Touch wakes w-a back to active.
	ac.ReleaseSession("w-c")
	if err := ac.Touch("w-a"); err != nil {
		t.Fatalf("wake w-a after release: %v", err)
	}
	if st, _ := ac.SessionState("w-a"); st != AdmissionSessionActive {
		t.Fatalf("w-a must become active after Touch, got %q", st)
	}

	// Touch unknown or empty session fails closed.
	if err := ac.Touch("missing"); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("expected ErrAdmissionRejected on unknown touch, got %v", err)
	}
	if err := ac.Touch(""); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("expected ErrAdmissionRejected on empty touch, got %v", err)
	}
}

func TestAdmissionEvaluateUsageKnownPartialUnknown(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	ac := NewAdmissionController(AdmissionConfig{
		CPUWarnPercent: 75.0,
		RSSWarnBytes:   500 * 1024 * 1024,
		Clock:          clk.Now,
	})

	// 1. Both Known and below threshold.
	r1 := ac.EvaluateUsage(UsageReading{
		CPUPercent: 20.0,
		CPUStatus:  MetricKnown,
		RSSBytes:   256 * 1024 * 1024,
		RSSStatus:  MetricKnown,
		Source:     "procfs",
	})
	if r1.HasWarnings() || r1.HasUnknown() || r1.HasPartial() || !r1.FullyKnownWithinLimits() {
		t.Fatalf("expected clean known report, got %+v", r1)
	}

	// 2. Unknown metrics (including unset/empty status and NaN/negative CPU) must
	// NEVER be treated as 0 / FullyKnownWithinLimits.
	r2 := ac.EvaluateUsage(UsageReading{
		CPUPercent: 0,
		CPUStatus:  MetricUnknown,
		RSSBytes:   0,
		RSSStatus:  "", // unset defaults fail-closed to unknown
	})
	if r2.HasWarnings() {
		t.Fatalf("unknown metrics must not emit false threshold warnings: %+v", r2)
	}
	if !r2.HasUnknown() || r2.FullyKnownWithinLimits() {
		t.Fatalf("unknown metrics must flag UnknownMetrics and not claim FullyKnownWithinLimits: %+v", r2)
	}
	if len(r2.UnknownMetrics) != 2 {
		t.Fatalf("expected [cpu rss] unknown, got %v", r2.UnknownMetrics)
	}

	rNeg := ac.EvaluateUsage(UsageReading{
		CPUPercent: -1,
		CPUStatus:  MetricKnown,
		RSSBytes:   100,
		RSSStatus:  MetricKnown,
	})
	if !rNeg.HasUnknown() || rNeg.FullyKnownWithinLimits() {
		t.Fatalf("negative CPU must be downgraded to unknown, got %+v", rNeg)
	}
	rNaN := ac.EvaluateUsage(UsageReading{
		CPUPercent: math.NaN(),
		CPUStatus:  MetricKnown,
		RSSBytes:   100,
		RSSStatus:  MetricKnown,
	})
	if !rNaN.HasUnknown() || rNaN.FullyKnownWithinLimits() {
		t.Fatalf("NaN CPU must be downgraded to unknown, got %+v", rNaN)
	}

	// 3. Partial below threshold: no warning yet, but NOT FullyKnownWithinLimits.
	r3 := ac.EvaluateUsage(UsageReading{
		CPUPercent: 40.0,
		CPUStatus:  MetricPartial,
		RSSBytes:   100 * 1024 * 1024,
		RSSStatus:  MetricKnown,
	})
	if r3.HasWarnings() || !r3.HasPartial() || r3.FullyKnownWithinLimits() {
		t.Fatalf("partial below threshold must remain flagged partial: %+v", r3)
	}

	// 4. Partial AND Known breaching watermarks both raise warnings.
	r4 := ac.EvaluateUsage(UsageReading{
		CPUPercent: 85.0,
		CPUStatus:  MetricPartial,
		RSSBytes:   600 * 1024 * 1024,
		RSSStatus:  MetricKnown,
	})
	if !r4.HasWarnings() || len(r4.Warnings) != 2 || !r4.HasPartial() || r4.FullyKnownWithinLimits() {
		t.Fatalf("expected 2 warnings + partial flag, got %+v", r4)
	}
	if r4.Warnings[0].Status != MetricPartial || r4.Warnings[1].Status != MetricKnown {
		t.Fatalf("warning statuses mismatch: %+v", r4.Warnings)
	}

	last, ok := ac.LastUsageReport()
	if !ok || len(last.Warnings) != 2 {
		t.Fatalf("LastUsageReport mismatch: ok=%v report=%+v", ok, last)
	}
}

func TestAdmissionContextAndLogBounds(t *testing.T) {
	ac := NewAdmissionController(AdmissionConfig{
		MaxContextBytes: 1024,
		MaxLogBytes:     2048,
	})

	if err := ac.CheckContextBytes(1024); err != nil {
		t.Fatalf("exact context boundary must pass: %v", err)
	}
	if err := ac.CheckContextBytes(1025); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("over context limit must reject: %v", err)
	}
	if err := ac.CheckContextBytes(-1); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("negative context bytes must reject: %v", err)
	}

	if err := ac.CheckLogBytes(2048); err != nil {
		t.Fatalf("exact log boundary must pass: %v", err)
	}
	if err := ac.CheckLogBytes(2049); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("over log limit must reject: %v", err)
	}
	if err := ac.CheckLogBytes(-5); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("negative log bytes must reject: %v", err)
	}

	// Per-session cumulative log tracking rejects atomically without mutating tally.
	if err := ac.AdmitSession(contract.ProviderCodex, "ws-log"); err != nil {
		t.Fatal(err)
	}
	total, err := ac.RecordSessionLogBytes("ws-log", 1500)
	if err != nil || total != 1500 {
		t.Fatalf("first log record = (%d, %v), want (1500, nil)", total, err)
	}
	if cur, err := ac.RecordSessionLogBytes("ws-log", 600); !errors.Is(err, ErrAdmissionRejected) || cur != 1500 {
		t.Fatalf("exceeding cumulative log limit must reject and keep 1500: (%d, %v)", cur, err)
	}
	total, err = ac.RecordSessionLogBytes("ws-log", 548)
	if err != nil || total != 2048 {
		t.Fatalf("exact remaining log record = (%d, %v), want (2048, nil)", total, err)
	}
}

func TestAdmissionEvidenceConcurrencyLimitAndTokenIdempotency(t *testing.T) {
	ac := NewAdmissionController(AdmissionConfig{
		MaxConcurrentEvidenceRuns: 2,
	})

	tok1, err := ac.AcquireEvidenceSlot()
	if err != nil {
		t.Fatalf("slot 1: %v", err)
	}
	tok2, err := ac.AcquireEvidenceSlot()
	if err != nil {
		t.Fatalf("slot 2: %v", err)
	}
	if ac.ActiveEvidenceSlots() != 2 {
		t.Fatalf("active evidence slots = %d, want 2", ac.ActiveEvidenceSlots())
	}

	if _, err := ac.AcquireEvidenceSlot(); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("slot 3 must be rejected deterministically: %v", err)
	}

	// Double-release on tok1 must be idempotent and only free 1 slot.
	tok1.Release()
	tok1.Release()
	var nilTok *EvidenceSlotToken
	nilTok.Release()

	if ac.ActiveEvidenceSlots() != 1 {
		t.Fatalf("after double release of tok1, active = %d, want 1", ac.ActiveEvidenceSlots())
	}

	tok3, err := ac.AcquireEvidenceSlot()
	if err != nil {
		t.Fatalf("slot 3 after release: %v", err)
	}
	tok2.Release()
	tok3.Release()
	if ac.ActiveEvidenceSlots() != 0 {
		t.Fatalf("all slots released, active = %d, want 0", ac.ActiveEvidenceSlots())
	}
}

func TestAdmissionConcurrencySafetyAndNoGoroutineLeak(t *testing.T) {
	runtime.GC()
	beforeGoroutines := runtime.NumGoroutine()

	clk := newFakeClock(time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC))
	ac := NewAdmissionController(AdmissionConfig{
		DefaultMaxSessionsPerProvider: 4,
		IdleTimeout:                   time.Minute,
		CPUWarnPercent:                80,
		RSSWarnBytes:                  1024,
		MaxContextBytes:               100,
		MaxLogBytes:                   1000,
		MaxConcurrentEvidenceRuns:     3,
		Clock:                         clk.Now,
	})

	var activeEvidenceMax atomic.Int64
	var curEvidence atomic.Int64

	const workers = 16
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start

			wsid := WSID(fmt.Sprintf("ws-%02d", id))
			if err := ac.AdmitSession(contract.ProviderClaude, wsid); err == nil {
				_ = ac.Touch(wsid)
				_, _ = ac.RecordSessionLogBytes(wsid, 100)
				defer ac.ReleaseSession(wsid)
			}

			if tok, err := ac.AcquireEvidenceSlot(); err == nil {
				cur := curEvidence.Add(1)
				for {
					prev := activeEvidenceMax.Load()
					if cur <= prev || activeEvidenceMax.CompareAndSwap(prev, cur) {
						break
					}
				}
				curEvidence.Add(-1)
				tok.Release()
			}

			_ = ac.CheckContextBytes(50)
			_ = ac.CheckLogBytes(500)
			_ = ac.EvaluateUsage(UsageReading{
				CPUPercent: 50,
				CPUStatus:  MetricKnown,
				RSSBytes:   512,
				RSSStatus:  MetricKnown,
			})
			_ = ac.ParkIdle()
			_ = ac.Snapshot()
		}(i)
	}

	close(start)
	wg.Wait()

	if maxEv := activeEvidenceMax.Load(); maxEv > 3 {
		t.Fatalf("evidence concurrency cap exceeded: max=%d > 3", maxEv)
	}
	if ac.ActiveEvidenceSlots() != 0 {
		t.Fatalf("leaked evidence slots: %d", ac.ActiveEvidenceSlots())
	}
	if ac.ActiveSessionCount(contract.ProviderClaude) != 0 || ac.ParkedSessionCount(contract.ProviderClaude) != 0 {
		t.Fatalf("leaked session slots: active=%d parked=%d",
			ac.ActiveSessionCount(contract.ProviderClaude), ac.ParkedSessionCount(contract.ProviderClaude))
	}

	runtime.GC()
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > beforeGoroutines+2 {
		t.Fatalf("unexpected goroutine growth: before=%d after=%d", beforeGoroutines, afterGoroutines)
	}
}

func TestAdmissionPromptTurnCheckCommitRollbackAndObserveLogBytes(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 1, 15, 0, 0, 0, time.UTC))
	ac := NewAdmissionController(AdmissionConfig{
		DefaultMaxSessionsPerProvider: 1,
		IdleTimeout:                   5 * time.Minute,
		MaxContextBytes:               64,
		MaxLogBytes:                   100,
		Clock:                         clk.Now,
	})

	if err := ac.AdmitSession(contract.ProviderClaude, "w1"); err != nil {
		t.Fatal(err)
	}
	// Park w1 via idle timeout.
	clk.Advance(6 * time.Minute)
	parked := ac.ParkIdle()
	if len(parked) != 1 || parked[0] != "w1" {
		t.Fatalf("expected [w1] parked, got %v", parked)
	}

	// 1. CheckPromptTurn rejected on log limit must NOT wake parked w1.
	if err := ac.CheckPromptTurn("w1", 10, 101); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("expected ErrAdmissionRejected on log bound, got %v", err)
	}
	if st, _ := ac.SessionState("w1"); st != AdmissionSessionParked {
		t.Fatalf("w1 must remain parked when CheckPromptTurn rejects, got %q", st)
	}

	// 2. BeginPromptTurn + Rollback keeps w1 parked and preserves full log budget.
	for range 5 {
		tok, err := ac.BeginPromptTurn("w1", 20, 40)
		if err != nil {
			t.Fatalf("BeginPromptTurn should succeed: %v", err)
		}
		// While reserved, session remains parked in state until Commit, yet cap blocks competing AdmitSession.
		if st, _ := ac.SessionState("w1"); st != AdmissionSessionParked {
			t.Fatalf("w1 must stay parked prior to Commit, got %q", st)
		}
		if err := ac.AdmitSession(contract.ProviderClaude, "w2"); !errors.Is(err, ErrAdmissionRejected) {
			t.Fatalf("pending wake must block competing AdmitSession at cap 1, got %v", err)
		}
		tok.Rollback()
	}
	if st, _ := ac.SessionState("w1"); st != AdmissionSessionParked {
		t.Fatalf("w1 must remain parked after Rollback, got %q", st)
	}
	if got, ok := ac.SessionLogBytes("w1"); !ok || got != 0 {
		t.Fatalf("rollback must not consume log budget: got (%d, %v)", got, ok)
	}

	// 3. Commit wakes w1 and records log bytes, and idempotent Rollback after Commit is a no-op.
	tok, err := ac.BeginPromptTurn("w1", 20, 40)
	if err != nil {
		t.Fatalf("BeginPromptTurn: %v", err)
	}
	tok.Commit()
	tok.Rollback()
	if st, _ := ac.SessionState("w1"); st != AdmissionSessionActive {
		t.Fatalf("w1 must become active after Commit, got %q", st)
	}
	if got, _ := ac.SessionLogBytes("w1"); got != 40 {
		t.Fatalf("expected 40 log bytes after Commit, got %d", got)
	}

	// 4. ObserveSessionLogBytes records actual written bytes past MaxLogBytes so subsequent turns reject.
	total, err := ac.ObserveSessionLogBytes("w1", 70)
	if !errors.Is(err, ErrAdmissionRejected) || total != 110 {
		t.Fatalf("expected (110, ErrAdmissionRejected), got (%d, %v)", total, err)
	}
	if err := ac.CheckPromptTurn("w1", 1, 1); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("subsequent tiny turn must reject once written log exceeds MaxLogBytes, got %v", err)
	}
}

func TestAdmissionCheckRestoreBatchAndConcurrentWakeConsistency(t *testing.T) {
	ac := NewAdmissionController(AdmissionConfig{
		DefaultMaxSessionsPerProvider: 1,
	})
	batch := []AdmissionRestoreTarget{
		{WSID: "w1", Provider: contract.ProviderClaude},
		{WSID: "w2", Provider: contract.ProviderClaude},
	}
	if err := ac.CheckRestoreBatch(batch); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("expected ErrAdmissionRejected for 2 claude sessions over cap 1, got %v", err)
	}

	// Single entry succeeds and re-checking same active entry is idempotent.
	single := batch[:1]
	if err := ac.CheckRestoreBatch(single); err != nil {
		t.Fatalf("single restore batch should pass: %v", err)
	}
	if err := ac.AdmitSession(contract.ProviderClaude, "w1"); err != nil {
		t.Fatal(err)
	}
	if err := ac.CheckRestoreBatch(single); err != nil {
		t.Fatalf("idempotent restore batch for already-active w1 should pass: %v", err)
	}

	// Concurrent BeginPromptTurn race between two parked sessions at cap=1: at most one wins.
	clk := newFakeClock(time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC))
	ac2 := NewAdmissionController(AdmissionConfig{
		DefaultMaxSessionsPerProvider: 1,
		IdleTimeout:                   time.Minute,
		MaxContextBytes:               100,
		MaxLogBytes:                   100,
		Clock:                         clk.Now,
	})
	_ = ac2.AdmitSession(contract.ProviderClaude, "p1")
	clk.Advance(2 * time.Minute)
	_ = ac2.ParkIdle()
	_ = ac2.AdmitSession(contract.ProviderClaude, "p2")
	clk.Advance(2 * time.Minute)
	_ = ac2.ParkIdle()

	var wins atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, w := range []WSID{"p1", "p2"} {
		wg.Add(1)
		go func(wsid WSID) {
			defer wg.Done()
			<-start
			tok, err := ac2.BeginPromptTurn(wsid, 10, 10)
			if err == nil {
				wins.Add(1)
				tok.Commit()
			}
		}(w)
	}
	close(start)
	wg.Wait()
	if wins.Load() != 1 || ac2.ActiveSessionCount(contract.ProviderClaude) != 1 {
		t.Fatalf("expected exactly 1 wake winner at cap=1, got wins=%d active=%d",
			wins.Load(), ac2.ActiveSessionCount(contract.ProviderClaude))
	}
}

func TestAdmissionActivePendingTurnBlocksParkingAndCommitsCleanly(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC))
	ac := NewAdmissionController(AdmissionConfig{
		DefaultMaxSessionsPerProvider: 1,
		IdleTimeout:                   5 * time.Minute,
		MaxContextBytes:               128,
		MaxLogBytes:                   1024,
		Clock:                         clk.Now,
	})
	if err := ac.AdmitSession(contract.ProviderClaude, "w1"); err != nil {
		t.Fatal(err)
	}

	// Deterministic barrier/interleaving: active session acquires a prompt ticket,
	// clock advances past IdleTimeout, parking attempts are blocked while ticket is
	// in flight, and Commit keeps w1 active without leaking cap.
	ticketReady := make(chan struct{})
	allowCommit := make(chan struct{})
	parkChecked := make(chan struct{})
	commitErrCh := make(chan error, 1)

	go func() {
		tok, err := ac.BeginPromptTurn("w1", 16, 24)
		if err != nil {
			commitErrCh <- err
			close(ticketReady)
			return
		}
		close(ticketReady)
		<-allowCommit
		tok.Commit()
		commitErrCh <- nil
	}()

	<-ticketReady
	clk.Advance(10 * time.Minute)

	if parked := ac.ParkIdle(); len(parked) != 0 {
		t.Fatalf("ParkIdle must skip active session with pending turn ticket, got %v", parked)
	}
	if cands := ac.IdleCandidates(); len(cands) != 0 {
		t.Fatalf("IdleCandidates must skip session with pending turn ticket, got %v", cands)
	}
	if cands := ac.BeginParkIdle(); len(cands) != 0 {
		t.Fatalf("BeginParkIdle must skip session with pending turn ticket, got %v", cands)
	}
	if _, ok := ac.TryBeginPark("w1"); ok {
		t.Fatal("TryBeginPark must reject session with pending turn ticket")
	}
	if st, ok := ac.SessionState("w1"); !ok || st != AdmissionSessionActive {
		t.Fatalf("w1 must stay active while ticket pending, got (%q, %v)", st, ok)
	}
	if err := ac.AdmitSession(contract.ProviderClaude, "w2"); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("cap must remain occupied by w1 while ticket pending, got %v", err)
	}
	close(parkChecked)
	<-parkChecked
	close(allowCommit)

	if err := <-commitErrCh; err != nil {
		t.Fatalf("ticket goroutine failed: %v", err)
	}
	if st, ok := ac.SessionState("w1"); !ok || st != AdmissionSessionActive {
		t.Fatalf("w1 must remain active after Commit, got (%q, %v)", st, ok)
	}
	if ac.ActiveSessionCount(contract.ProviderClaude) != 1 || ac.ParkedSessionCount(contract.ProviderClaude) != 0 {
		t.Fatalf("unexpected counts after commit: active=%d parked=%d",
			ac.ActiveSessionCount(contract.ProviderClaude), ac.ParkedSessionCount(contract.ProviderClaude))
	}
	if used, _ := ac.SessionLogBytes("w1"); used != 24 {
		t.Fatalf("expected 24 committed log bytes, got %d", used)
	}
	// Once committed at +10m, w1 is no longer immediately idle until another IdleTimeout elapses.
	if cands := ac.IdleCandidates(); len(cands) != 0 {
		t.Fatalf("freshly committed w1 must not be idle immediately, got %v", cands)
	}
}

func TestAdmissionTwoPhaseParkingCapPreservationAndCancelRetry(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 12, 1, 18, 0, 0, 0, time.UTC))
	ac := NewAdmissionController(AdmissionConfig{
		DefaultMaxSessionsPerProvider: 1,
		IdleTimeout:                   5 * time.Minute,
		MaxContextBytes:               128,
		MaxLogBytes:                   1024,
		Clock:                         clk.Now,
	})
	if err := ac.AdmitSession(contract.ProviderClaude, "w1"); err != nil {
		t.Fatal(err)
	}

	clk.Advance(6 * time.Minute)
	cands := ac.BeginParkIdle()
	if len(cands) != 1 || cands[0].WSID != "w1" {
		t.Fatalf("expected [w1] parking candidate, got %v", cands)
	}
	// While parking, active cap is still reserved and concurrent BeginPromptTurn / Touch are blocked.
	if ac.ActiveSessionCount(contract.ProviderClaude) != 1 || ac.ParkedSessionCount(contract.ProviderClaude) != 0 {
		t.Fatalf("parking must preserve active slot until CommitPark: active=%d parked=%d",
			ac.ActiveSessionCount(contract.ProviderClaude), ac.ParkedSessionCount(contract.ProviderClaude))
	}
	if err := ac.AdmitSession(contract.ProviderClaude, "w2"); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("cap must remain full while w1 is parking, got %v", err)
	}
	if _, err := ac.BeginPromptTurn("w1", 8, 8); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("BeginPromptTurn must block while w1 is parking, got %v", err)
	}
	if err := ac.Touch("w1"); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("Touch must block while w1 is parking, got %v", err)
	}

	// CancelPark keeps w1 active, preserves cap, and allows subsequent retry.
	ac.CancelPark("w1")
	if st, _ := ac.SessionState("w1"); st != AdmissionSessionActive {
		t.Fatalf("CancelPark must keep w1 active, got %q", st)
	}
	if err := ac.AdmitSession(contract.ProviderClaude, "w2"); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("CancelPark must retain active cap, got %v", err)
	}
	if _, ok := ac.TryBeginPark("w1"); !ok {
		t.Fatal("TryBeginPark retry after CancelPark must succeed")
	}

	// CommitPark transitions w1 to parked and releases cap for w2.
	if prov, ok := ac.CommitPark("w1"); !ok || prov != contract.ProviderClaude {
		t.Fatalf("CommitPark failed: prov=%q ok=%v", prov, ok)
	}
	if st, _ := ac.SessionState("w1"); st != AdmissionSessionParked {
		t.Fatalf("expected w1 parked after CommitPark, got %q", st)
	}
	if err := ac.AdmitSession(contract.ProviderClaude, "w2"); err != nil {
		t.Fatalf("AdmitSession w2 after CommitPark failed: %v", err)
	}
}

func TestAdmissionTryObserveSessionLogBytesBounded(t *testing.T) {
	ac := NewAdmissionController(AdmissionConfig{
		DefaultMaxSessionsPerProvider: 1,
		MaxContextBytes:               128,
		MaxLogBytes:                   100,
	})
	if err := ac.AdmitSession(contract.ProviderClaude, "w1"); err != nil {
		t.Fatal(err)
	}

	res1, err := ac.TryObserveSessionLogBytes("w1", 60)
	if err != nil || !res1.Allowed || res1.Exceeded || res1.FirstExceeded || res1.Total != 60 {
		t.Fatalf("unexpected first TryObserveSessionLogBytes: res=%+v err=%v", res1, err)
	}
	res2, err := ac.TryObserveSessionLogBytes("w1", 50)
	if !errors.Is(err, ErrAdmissionRejected) || res2.Allowed || !res2.Exceeded || !res2.FirstExceeded || res2.Total != 60 {
		t.Fatalf("expected bounded rejection on exceed: res=%+v err=%v", res2, err)
	}
	res3, err := ac.TryObserveSessionLogBytes("w1", 5)
	if !errors.Is(err, ErrAdmissionRejected) || res3.Allowed || !res3.Exceeded || res3.FirstExceeded || res3.Total != 60 {
		t.Fatalf("subsequent tiny write after exceed must stay suppressed without FirstExceeded: res=%+v err=%v", res3, err)
	}
	if !ac.SessionLogExceeded("w1") {
		t.Fatal("expected SessionLogExceeded(w1) == true")
	}
	if err := ac.CheckPromptTurn("w1", 1, 1); !errors.Is(err, ErrAdmissionRejected) {
		t.Fatalf("subsequent tiny CheckPromptTurn must reject after log exceed, got %v", err)
	}

	// Untracked WSID must remain allowed without false rejection.
	untracked, err := ac.TryObserveSessionLogBytes("untracked", 500)
	if err != nil || !untracked.Allowed {
		t.Fatalf("untracked WSID must pass without blocking: res=%+v err=%v", untracked, err)
	}
}
