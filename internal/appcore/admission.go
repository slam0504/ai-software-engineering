package appcore

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/slam0504/sdlc-workbench/internal/contract"
)

// ErrAdmissionRejected is the sentinel wrapped by all D4 admission-control
// rejections (provider active session limit, context/log volume bounds,
// concurrent evidence runner saturation, or invalid admission input).
var ErrAdmissionRejected = errors.New("appcore: admission rejected")

// AdmissionError provides structured context while unwrapping to
// ErrAdmissionRejected for callers using errors.Is.
type AdmissionError struct {
	Dimension string
	Provider  contract.Provider
	WSID      WSID
	Current   int64
	Limit     int64
	Reason    string
}

func (e *AdmissionError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("appcore: admission rejected (%s): %s", e.Dimension, e.Reason)
	}
	return fmt.Sprintf("appcore: admission rejected (%s): current=%d limit=%d", e.Dimension, e.Current, e.Limit)
}

func (e *AdmissionError) Unwrap() error {
	return ErrAdmissionRejected
}

// AdmissionConfig holds all configurable thresholds for D4 resource admission
// control.
//
// Governance notice (D4: 上限數值需 owner 裁決):
// Numeric defaults returned by DefaultAdmissionConfig are configurable
// engineering defaults pending formal owner ratification. None of these
// thresholds are copied from external Review-Bridge defaults (see
// docs/architecture/external-references.md §3.7).
type AdmissionConfig struct {
	// DefaultMaxSessionsPerProvider caps active (non-parked) sessions per
	// provider when a provider has no explicit override in
	// MaxSessionsPerProvider. Values <= 0 disable the cap.
	DefaultMaxSessionsPerProvider int

	// MaxSessionsPerProvider overrides the active session cap per provider.
	// When a provider key is present, its value governs (<= 0 disables the cap
	// for that provider).
	MaxSessionsPerProvider map[contract.Provider]int

	// IdleTimeout specifies how long an active session may remain idle before
	// ParkIdle transitions it to AdmissionSessionParked and invokes OnPark.
	// Values <= 0 disable idle parking.
	IdleTimeout time.Duration

	// OnPark is an optional hook invoked outside the controller mutex whenever
	// ParkIdle transitions an idle session into AdmissionSessionParked.
	OnPark func(wsid WSID, provider contract.Provider)

	// CPUWarnPercent is the CPU usage percentage watermark at or above which
	// EvaluateUsage emits a warning. Values <= 0 disable CPU warnings.
	CPUWarnPercent float64

	// RSSWarnBytes is the resident set size watermark (in bytes) at or above
	// which EvaluateUsage emits a warning. Values == 0 disable RSS warnings.
	RSSWarnBytes uint64

	// MaxContextBytes caps single-context payload sizes checked via
	// CheckContextBytes. Values <= 0 disable the bound.
	MaxContextBytes int

	// MaxLogBytes caps log volume checked via CheckLogBytes and cumulative
	// per-session RecordSessionLogBytes. Values <= 0 disable the bound.
	MaxLogBytes int64

	// MaxConcurrentEvidenceRuns caps simultaneous evidence runner executions
	// admitted via AcquireEvidenceSlot. Values <= 0 disable the cap.
	MaxConcurrentEvidenceRuns int

	// Clock provides deterministic time for idle tracking and usage reports.
	// Defaults to time.Now when nil.
	Clock func() time.Time
}

// DefaultAdmissionConfig returns configurable engineering defaults pending
// owner ratification (D4: 上限數值需 owner 裁決). None of these values are
// copied from external Review-Bridge defaults.
func DefaultAdmissionConfig() AdmissionConfig {
	return AdmissionConfig{
		DefaultMaxSessionsPerProvider: MaxSessionsPerProvider, // matches appcore.MaxSessionsPerProvider (4)
		MaxSessionsPerProvider:        map[contract.Provider]int{},
		IdleTimeout:                   30 * time.Minute,
		CPUWarnPercent:                80.0,
		RSSWarnBytes:                  1024 * 1024 * 1024, // 1 GiB engineering placeholder (baseline idle Claude ~385 MB)
		MaxContextBytes:               512 * 1024,         // 512 KiB engineering placeholder
		MaxLogBytes:                   16 * 1024 * 1024,   // 16 MiB engineering placeholder
		MaxConcurrentEvidenceRuns:     2,                  // engineering placeholder
		Clock:                         time.Now,
	}
}

// AdmissionSessionState represents whether a tracked session is active or
// parked/suspended due to idle timeout.
type AdmissionSessionState string

const (
	AdmissionSessionActive AdmissionSessionState = "active"
	AdmissionSessionParked AdmissionSessionState = "parked"
)

// MetricAvailability models explicit usage observability per
// external-references.md §3.7: unknown or partial metrics must never be
// silently treated as 0 / healthy.
type MetricAvailability string

const (
	MetricKnown   MetricAvailability = "known"
	MetricPartial MetricAvailability = "partial"
	MetricUnknown MetricAvailability = "unknown"
)

// UsageReading is a CPU/RSS sample with explicit availability status per metric.
type UsageReading struct {
	CPUPercent float64
	CPUStatus  MetricAvailability
	RSSBytes   uint64
	RSSStatus  MetricAvailability
	Source     string
}

// WatermarkWarning describes a CPU or RSS threshold breach.
type WatermarkWarning struct {
	Metric    string
	Status    MetricAvailability
	Current   float64
	Threshold float64
	Message   string
}

// UsageReport captures watermark alerts alongside explicit unknown/partial
// metric flags so callers never confuse missing telemetry with zero usage.
type UsageReport struct {
	Reading        UsageReading
	Warnings       []WatermarkWarning
	UnknownMetrics []string
	PartialMetrics []string
	EvaluatedAt    time.Time
}

// HasWarnings reports whether any CPU or RSS watermark was reached or exceeded.
func (r UsageReport) HasWarnings() bool {
	return len(r.Warnings) > 0
}

// HasUnknown reports whether any metric had unknown/unmeasured availability.
func (r UsageReport) HasUnknown() bool {
	return len(r.UnknownMetrics) > 0
}

// HasPartial reports whether any metric was only partially observed.
func (r UsageReport) HasPartial() bool {
	return len(r.PartialMetrics) > 0
}

// FullyKnownWithinLimits returns true only when every metric is explicitly
// known and no watermark warnings fired.
func (r UsageReport) FullyKnownWithinLimits() bool {
	return len(r.Warnings) == 0 && len(r.UnknownMetrics) == 0 && len(r.PartialMetrics) == 0
}

type sessionAdmissionEntry struct {
	wsid            WSID
	provider        contract.Provider
	state           AdmissionSessionState
	lastActive      time.Time
	parkedAt        time.Time
	logBytes        int64
	pendingWake     bool
	pendingTurns    int
	pendingLogBytes int64
	parking         bool
	logExceeded     bool
}

// ParkCandidate identifies an active session eligible for two-phase idle parking.
type ParkCandidate struct {
	WSID     WSID
	Provider contract.Provider
}

// LogObserveResult reports the outcome of a pre-write log-volume check.
type LogObserveResult struct {
	Allowed       bool
	Total         int64
	Exceeded      bool
	FirstExceeded bool
}

// AdmissionSnapshot summarizes the controller's live resource state.
type AdmissionSnapshot struct {
	ActiveByProvider    map[contract.Provider]int
	ParkedByProvider    map[contract.Provider]int
	ActiveEvidenceSlots int
	LastUsage           *UsageReport
}

// EvidenceSlotToken represents a single admitted evidence-runner execution slot.
// Callers must invoke Release() once finished; Release() is idempotent.
type EvidenceSlotToken struct {
	ac   *AdmissionController
	once sync.Once
}

// Release frees the evidence slot back to the AdmissionController. Calling
// Release multiple times or on a nil receiver is a safe no-op.
func (t *EvidenceSlotToken) Release() {
	if t == nil || t.ac == nil {
		return
	}
	t.once.Do(func() {
		t.ac.releaseEvidenceSlot()
	})
}

// AdmissionController enforces D4 resource admission limits across provider
// sessions, idle parking/suspend hooks, CPU/RSS watermark evaluation,
// context/log volume bounds, and concurrent evidence-runner execution slots.
//
// It spawns zero background goroutines; idle parking is driven deterministically
// via ParkIdle and an injected Clock.
type AdmissionController struct {
	mu             sync.Mutex
	cfg            AdmissionConfig
	sessions       map[WSID]*sessionAdmissionEntry
	activeEvidence int
	lastUsage      *UsageReport
}

// NewAdmissionController creates an AdmissionController using a defensive copy
// of cfg.
func NewAdmissionController(cfg AdmissionConfig) *AdmissionController {
	copied := cfg
	copied.MaxSessionsPerProvider = maps.Clone(cfg.MaxSessionsPerProvider)
	if copied.Clock == nil {
		copied.Clock = time.Now
	}
	return &AdmissionController{
		cfg:      copied,
		sessions: make(map[WSID]*sessionAdmissionEntry),
	}
}

func (ac *AdmissionController) now() time.Time {
	return ac.cfg.Clock()
}

func (ac *AdmissionController) sessionLimitForLocked(p contract.Provider) int {
	if ac.cfg.MaxSessionsPerProvider != nil {
		if v, ok := ac.cfg.MaxSessionsPerProvider[p]; ok {
			return v
		}
	}
	return ac.cfg.DefaultMaxSessionsPerProvider
}

func (ac *AdmissionController) countByStateLocked(p contract.Provider, state AdmissionSessionState) int {
	n := 0
	for _, e := range ac.sessions {
		if e.provider == p && e.state == state {
			n++
		}
	}
	return n
}

func (ac *AdmissionController) activeOrPendingWakeLocked(p contract.Provider) int {
	n := 0
	for _, e := range ac.sessions {
		if e.provider == p && (e.state == AdmissionSessionActive || e.pendingWake) {
			n++
		}
	}
	return n
}

// AdmissionRestoreTarget describes a registry entry validated for batch admission.
type AdmissionRestoreTarget struct {
	WSID     WSID
	Provider contract.Provider
}

// CheckRestoreBatch validates that admitting all targets would not exceed any
// per-provider active session cap, accounting for already-admitted sessions
// without mutating controller state.
func (ac *AdmissionController) CheckRestoreBatch(targets []AdmissionRestoreTarget) error {
	ac.mu.Lock()
	defer ac.mu.Unlock()

	addedByProvider := make(map[contract.Provider]int)
	seen := make(map[WSID]contract.Provider, len(targets))
	for _, t := range targets {
		if t.Provider == "" {
			return &AdmissionError{
				Dimension: "provider_session_limit",
				WSID:      t.WSID,
				Reason:    "provider must not be empty",
			}
		}
		if t.WSID == "" {
			return &AdmissionError{
				Dimension: "provider_session_limit",
				Provider:  t.Provider,
				Reason:    "wsid must not be empty",
			}
		}
		if prev, dup := seen[t.WSID]; dup {
			if prev != t.Provider {
				return &AdmissionError{
					Dimension: "provider_mismatch",
					Provider:  t.Provider,
					WSID:      t.WSID,
					Reason:    fmt.Sprintf("duplicate wsid with mismatched provider %q", prev),
				}
			}
			continue
		}
		seen[t.WSID] = t.Provider

		if existing, ok := ac.sessions[t.WSID]; ok {
			if existing.provider != t.Provider {
				return &AdmissionError{
					Dimension: "provider_mismatch",
					Provider:  t.Provider,
					WSID:      t.WSID,
					Reason:    fmt.Sprintf("wsid already registered under provider %q", existing.provider),
				}
			}
			if existing.state == AdmissionSessionActive || existing.pendingWake {
				continue
			}
		}
		addedByProvider[t.Provider]++
	}

	providers := make([]contract.Provider, 0, len(addedByProvider))
	for p := range addedByProvider {
		providers = append(providers, p)
	}
	slices.Sort(providers)
	for _, p := range providers {
		added := addedByProvider[p]
		if added == 0 {
			continue
		}
		limit := ac.sessionLimitForLocked(p)
		active := ac.activeOrPendingWakeLocked(p)
		if limit > 0 && active+added > limit {
			return &AdmissionError{
				Dimension: "provider_session_limit",
				Provider:  p,
				Current:   int64(active + added),
				Limit:     int64(limit),
				Reason:    fmt.Sprintf("provider %q restore batch (%d+%d) exceeds active limit (%d)", p, active, added, limit),
			}
		}
	}
	return nil
}

// AdmitSession admits or reactivates a session for provider p under WSID.
// Active (non-parked) sessions are bounded by the configured per-provider
// session limit.
func (ac *AdmissionController) AdmitSession(p contract.Provider, wsid WSID) error {
	if p == "" {
		return &AdmissionError{
			Dimension: "provider_session_limit",
			WSID:      wsid,
			Reason:    "provider must not be empty",
		}
	}
	if wsid == "" {
		return &AdmissionError{
			Dimension: "provider_session_limit",
			Provider:  p,
			Reason:    "wsid must not be empty",
		}
	}

	ac.mu.Lock()
	defer ac.mu.Unlock()

	now := ac.now()
	if existing, ok := ac.sessions[wsid]; ok {
		if existing.provider != p {
			return &AdmissionError{
				Dimension: "provider_mismatch",
				Provider:  p,
				WSID:      wsid,
				Reason:    fmt.Sprintf("wsid already registered under provider %q", existing.provider),
			}
		}
		if existing.state == AdmissionSessionActive {
			if existing.parking {
				return &AdmissionError{
					Dimension: "session_parking",
					Provider:  p,
					WSID:      wsid,
					Reason:    fmt.Sprintf("session %q is parking due to idle timeout", wsid),
				}
			}
			existing.lastActive = now
			return nil
		}
		if !existing.pendingWake {
			limit := ac.sessionLimitForLocked(p)
			active := ac.activeOrPendingWakeLocked(p)
			if limit > 0 && active >= limit {
				return &AdmissionError{
					Dimension: "provider_session_limit",
					Provider:  p,
					WSID:      wsid,
					Current:   int64(active),
					Limit:     int64(limit),
					Reason:    fmt.Sprintf("provider %q active session limit reached (%d/%d)", p, active, limit),
				}
			}
		}
		existing.pendingWake = false
		existing.state = AdmissionSessionActive
		existing.lastActive = now
		existing.parkedAt = time.Time{}
		return nil
	}

	limit := ac.sessionLimitForLocked(p)
	active := ac.activeOrPendingWakeLocked(p)
	if limit > 0 && active >= limit {
		return &AdmissionError{
			Dimension: "provider_session_limit",
			Provider:  p,
			WSID:      wsid,
			Current:   int64(active),
			Limit:     int64(limit),
			Reason:    fmt.Sprintf("provider %q active session limit reached (%d/%d)", p, active, limit),
		}
	}

	ac.sessions[wsid] = &sessionAdmissionEntry{
		wsid:       wsid,
		provider:   p,
		state:      AdmissionSessionActive,
		lastActive: now,
	}
	return nil
}

// ReleaseSession removes wsid from admission tracking. Calling it on an unknown
// WSID is a safe no-op.
func (ac *AdmissionController) ReleaseSession(wsid WSID) {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	delete(ac.sessions, wsid)
}

// Touch updates wsid's last-activity timestamp. If wsid is currently parked,
// Touch attempts to reactivate it subject to the provider's active session cap.
func (ac *AdmissionController) Touch(wsid WSID) error {
	if wsid == "" {
		return &AdmissionError{
			Dimension: "unknown_session",
			Reason:    "wsid must not be empty",
		}
	}

	ac.mu.Lock()
	defer ac.mu.Unlock()

	entry, ok := ac.sessions[wsid]
	if !ok {
		return &AdmissionError{
			Dimension: "unknown_session",
			WSID:      wsid,
			Reason:    fmt.Sprintf("session %q is not admitted", wsid),
		}
	}
	if entry.parking {
		return &AdmissionError{
			Dimension: "session_parking",
			Provider:  entry.provider,
			WSID:      wsid,
			Reason:    fmt.Sprintf("session %q is parking due to idle timeout", wsid),
		}
	}

	now := ac.now()
	if entry.state == AdmissionSessionParked {
		if !entry.pendingWake {
			limit := ac.sessionLimitForLocked(entry.provider)
			active := ac.activeOrPendingWakeLocked(entry.provider)
			if limit > 0 && active >= limit {
				return &AdmissionError{
					Dimension: "provider_session_limit",
					Provider:  entry.provider,
					WSID:      wsid,
					Current:   int64(active),
					Limit:     int64(limit),
					Reason:    fmt.Sprintf("cannot wake parked session %q: provider %q active limit reached (%d/%d)", wsid, entry.provider, active, limit),
				}
			}
		}
		entry.pendingWake = false
		entry.state = AdmissionSessionActive
		entry.parkedAt = time.Time{}
	}
	entry.lastActive = now
	return nil
}

func (ac *AdmissionController) isIdleCandidateLocked(entry *sessionAdmissionEntry, now time.Time) bool {
	if entry.state != AdmissionSessionActive || entry.pendingWake || entry.pendingTurns > 0 || entry.parking {
		return false
	}
	return now.Sub(entry.lastActive) >= ac.cfg.IdleTimeout
}

// IdleCandidates returns active, non-reserved sessions whose idle duration meets
// or exceeds IdleTimeout in deterministic lexicographical WSID order without
// mutating controller state.
func (ac *AdmissionController) IdleCandidates() []ParkCandidate {
	if ac.cfg.IdleTimeout <= 0 {
		return nil
	}
	ac.mu.Lock()
	now := ac.now()
	var cands []ParkCandidate
	for _, entry := range ac.sessions {
		if ac.isIdleCandidateLocked(entry, now) {
			cands = append(cands, ParkCandidate{WSID: entry.wsid, Provider: entry.provider})
		}
	}
	ac.mu.Unlock()
	slices.SortFunc(cands, func(a, b ParkCandidate) int {
		if a.WSID < b.WSID {
			return -1
		}
		if a.WSID > b.WSID {
			return 1
		}
		return 0
	})
	return cands
}

// BeginParkIdle atomically marks all idle active sessions as parking (retaining
// their active session slot until CommitPark) and returns them in deterministic
// lexicographical WSID order.
func (ac *AdmissionController) BeginParkIdle() []ParkCandidate {
	if ac.cfg.IdleTimeout <= 0 {
		return nil
	}
	ac.mu.Lock()
	now := ac.now()
	var cands []ParkCandidate
	for _, entry := range ac.sessions {
		if ac.isIdleCandidateLocked(entry, now) {
			entry.parking = true
			cands = append(cands, ParkCandidate{WSID: entry.wsid, Provider: entry.provider})
		}
	}
	ac.mu.Unlock()
	slices.SortFunc(cands, func(a, b ParkCandidate) int {
		if a.WSID < b.WSID {
			return -1
		}
		if a.WSID > b.WSID {
			return 1
		}
		return 0
	})
	return cands
}

// TryBeginPark atomically marks wsid as parking if it is currently an active,
// non-reserved session whose idle duration meets or exceeds IdleTimeout. While
// parking, wsid retains its active cap slot and blocks concurrent prompt turns.
func (ac *AdmissionController) TryBeginPark(wsid WSID) (contract.Provider, bool) {
	if ac.cfg.IdleTimeout <= 0 || wsid == "" {
		return "", false
	}
	ac.mu.Lock()
	defer ac.mu.Unlock()
	entry, ok := ac.sessions[wsid]
	if !ok || !ac.isIdleCandidateLocked(entry, ac.now()) {
		return "", false
	}
	entry.parking = true
	return entry.provider, true
}

// CommitPark finalizes an in-progress idle park for wsid, transitioning it from
// active+parking to AdmissionSessionParked and releasing its active cap slot.
func (ac *AdmissionController) CommitPark(wsid WSID) (contract.Provider, bool) {
	if wsid == "" {
		return "", false
	}
	ac.mu.Lock()
	defer ac.mu.Unlock()
	entry, ok := ac.sessions[wsid]
	if !ok || !entry.parking || entry.state != AdmissionSessionActive || entry.pendingWake || entry.pendingTurns > 0 {
		if ok && entry.parking {
			entry.parking = false
		}
		return "", false
	}
	entry.parking = false
	entry.state = AdmissionSessionParked
	entry.parkedAt = ac.now()
	return entry.provider, true
}

// CancelPark aborts an in-progress idle park for wsid, retaining its active cap
// slot and lastActive timestamp so subsequent sweeps may retry parking.
func (ac *AdmissionController) CancelPark(wsid WSID) {
	if wsid == "" {
		return
	}
	ac.mu.Lock()
	defer ac.mu.Unlock()
	if entry, ok := ac.sessions[wsid]; ok {
		entry.parking = false
	}
}

// ParkIdle transitions active sessions whose idle duration meets or exceeds
// IdleTimeout to AdmissionSessionParked, returns their WSIDs in deterministic
// lexicographical order, and invokes OnPark (outside the mutex) for each.
func (ac *AdmissionController) ParkIdle() []WSID {
	if ac.cfg.IdleTimeout <= 0 {
		return nil
	}

	type parkedItem struct {
		wsid     WSID
		provider contract.Provider
	}

	ac.mu.Lock()
	now := ac.now()
	var parked []parkedItem
	for _, entry := range ac.sessions {
		if ac.isIdleCandidateLocked(entry, now) {
			entry.state = AdmissionSessionParked
			entry.parkedAt = now
			parked = append(parked, parkedItem{wsid: entry.wsid, provider: entry.provider})
		}
	}
	onPark := ac.cfg.OnPark
	ac.mu.Unlock()

	if len(parked) == 0 {
		return nil
	}

	slices.SortFunc(parked, func(a, b parkedItem) int {
		if a.wsid < b.wsid {
			return -1
		}
		if a.wsid > b.wsid {
			return 1
		}
		return 0
	})

	wsids := make([]WSID, len(parked))
	for i, item := range parked {
		wsids[i] = item.wsid
		if onPark != nil {
			onPark(item.wsid, item.provider)
		}
	}
	return wsids
}

// SessionState reports the admission lifecycle state of wsid.
func (ac *AdmissionController) SessionState(wsid WSID) (AdmissionSessionState, bool) {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	entry, ok := ac.sessions[wsid]
	if !ok {
		return "", false
	}
	return entry.state, true
}

// ActiveSessionCount returns the number of active (non-parked) sessions for p.
func (ac *AdmissionController) ActiveSessionCount(p contract.Provider) int {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	return ac.countByStateLocked(p, AdmissionSessionActive)
}

// ParkedSessionCount returns the number of parked sessions for p.
func (ac *AdmissionController) ParkedSessionCount(p contract.Provider) int {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	return ac.countByStateLocked(p, AdmissionSessionParked)
}

func normalizeMetricStatus(s MetricAvailability) MetricAvailability {
	switch s {
	case MetricKnown, MetricPartial, MetricUnknown:
		return s
	default:
		return MetricUnknown
	}
}

// EvaluateUsage inspects reading against CPU/RSS watermarks while preserving
// explicit Known / Partial / Unknown telemetry semantics. Unknown metrics are
// never coerced to 0; partial metrics that already exceed thresholds still
// trigger warnings while remaining flagged in PartialMetrics.
func (ac *AdmissionController) EvaluateUsage(reading UsageReading) UsageReport {
	normalized := reading
	normalized.CPUStatus = normalizeMetricStatus(reading.CPUStatus)
	normalized.RSSStatus = normalizeMetricStatus(reading.RSSStatus)

	// Invalid negative/NaN/Inf CPU samples are classified as unknown rather
	// than masquerading as 0% load.
	if normalized.CPUStatus != MetricUnknown &&
		(normalized.CPUPercent < 0 || math.IsNaN(normalized.CPUPercent) || math.IsInf(normalized.CPUPercent, 0)) {
		normalized.CPUStatus = MetricUnknown
	}

	ac.mu.Lock()
	defer ac.mu.Unlock()

	report := UsageReport{
		Reading:     normalized,
		EvaluatedAt: ac.now(),
	}

	switch normalized.CPUStatus {
	case MetricUnknown:
		report.UnknownMetrics = append(report.UnknownMetrics, "cpu")
	case MetricPartial:
		report.PartialMetrics = append(report.PartialMetrics, "cpu")
		if ac.cfg.CPUWarnPercent > 0 && normalized.CPUPercent >= ac.cfg.CPUWarnPercent {
			report.Warnings = append(report.Warnings, WatermarkWarning{
				Metric:    "cpu",
				Status:    MetricPartial,
				Current:   normalized.CPUPercent,
				Threshold: ac.cfg.CPUWarnPercent,
				Message:   fmt.Sprintf("partial CPU usage %.1f%% reached watermark %.1f%%", normalized.CPUPercent, ac.cfg.CPUWarnPercent),
			})
		}
	case MetricKnown:
		if ac.cfg.CPUWarnPercent > 0 && normalized.CPUPercent >= ac.cfg.CPUWarnPercent {
			report.Warnings = append(report.Warnings, WatermarkWarning{
				Metric:    "cpu",
				Status:    MetricKnown,
				Current:   normalized.CPUPercent,
				Threshold: ac.cfg.CPUWarnPercent,
				Message:   fmt.Sprintf("CPU usage %.1f%% reached watermark %.1f%%", normalized.CPUPercent, ac.cfg.CPUWarnPercent),
			})
		}
	}

	switch normalized.RSSStatus {
	case MetricUnknown:
		report.UnknownMetrics = append(report.UnknownMetrics, "rss")
	case MetricPartial:
		report.PartialMetrics = append(report.PartialMetrics, "rss")
		if ac.cfg.RSSWarnBytes > 0 && normalized.RSSBytes >= ac.cfg.RSSWarnBytes {
			report.Warnings = append(report.Warnings, WatermarkWarning{
				Metric:    "rss",
				Status:    MetricPartial,
				Current:   float64(normalized.RSSBytes),
				Threshold: float64(ac.cfg.RSSWarnBytes),
				Message:   fmt.Sprintf("partial RSS %d bytes reached watermark %d bytes", normalized.RSSBytes, ac.cfg.RSSWarnBytes),
			})
		}
	case MetricKnown:
		if ac.cfg.RSSWarnBytes > 0 && normalized.RSSBytes >= ac.cfg.RSSWarnBytes {
			report.Warnings = append(report.Warnings, WatermarkWarning{
				Metric:    "rss",
				Status:    MetricKnown,
				Current:   float64(normalized.RSSBytes),
				Threshold: float64(ac.cfg.RSSWarnBytes),
				Message:   fmt.Sprintf("RSS %d bytes reached watermark %d bytes", normalized.RSSBytes, ac.cfg.RSSWarnBytes),
			})
		}
	}

	stored := copyUsageReport(report)
	ac.lastUsage = &stored
	return report
}

func copyUsageReport(r UsageReport) UsageReport {
	out := r
	out.Warnings = slices.Clone(r.Warnings)
	out.UnknownMetrics = slices.Clone(r.UnknownMetrics)
	out.PartialMetrics = slices.Clone(r.PartialMetrics)
	return out
}

// LastUsageReport returns the most recent EvaluateUsage snapshot, if any.
func (ac *AdmissionController) LastUsageReport() (UsageReport, bool) {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	if ac.lastUsage == nil {
		return UsageReport{}, false
	}
	return copyUsageReport(*ac.lastUsage), true
}

// CheckContextBytes validates a context payload byte count against MaxContextBytes.
func (ac *AdmissionController) CheckContextBytes(size int) error {
	if size < 0 {
		return &AdmissionError{
			Dimension: "context_bytes",
			Current:   int64(size),
			Limit:     int64(ac.cfg.MaxContextBytes),
			Reason:    fmt.Sprintf("negative context byte count %d", size),
		}
	}
	if ac.cfg.MaxContextBytes > 0 && size > ac.cfg.MaxContextBytes {
		return &AdmissionError{
			Dimension: "context_bytes",
			Current:   int64(size),
			Limit:     int64(ac.cfg.MaxContextBytes),
			Reason:    fmt.Sprintf("context size %d bytes exceeds limit %d bytes", size, ac.cfg.MaxContextBytes),
		}
	}
	return nil
}

// CheckLogBytes validates a log volume byte count against MaxLogBytes.
func (ac *AdmissionController) CheckLogBytes(size int64) error {
	if size < 0 {
		return &AdmissionError{
			Dimension: "log_bytes",
			Current:   size,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    fmt.Sprintf("negative log byte count %d", size),
		}
	}
	if ac.cfg.MaxLogBytes > 0 && size > ac.cfg.MaxLogBytes {
		return &AdmissionError{
			Dimension: "log_bytes",
			Current:   size,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    fmt.Sprintf("log volume %d bytes exceeds limit %d bytes", size, ac.cfg.MaxLogBytes),
		}
	}
	return nil
}

// RecordSessionLogBytes adds delta bytes to wsid's cumulative log tally,
// rejecting atomically without mutating state if MaxLogBytes would be exceeded.
func (ac *AdmissionController) RecordSessionLogBytes(wsid WSID, delta int64) (int64, error) {
	if delta < 0 {
		return 0, &AdmissionError{
			Dimension: "log_bytes",
			WSID:      wsid,
			Current:   delta,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    fmt.Sprintf("negative log delta %d", delta),
		}
	}

	ac.mu.Lock()
	defer ac.mu.Unlock()

	entry, ok := ac.sessions[wsid]
	if !ok {
		return 0, &AdmissionError{
			Dimension: "unknown_session",
			WSID:      wsid,
			Reason:    fmt.Sprintf("session %q is not admitted", wsid),
		}
	}
	if entry.logBytes > math.MaxInt64-delta {
		return entry.logBytes, &AdmissionError{
			Dimension: "log_bytes",
			WSID:      wsid,
			Current:   entry.logBytes,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    "log byte counter overflow",
		}
	}
	next := entry.logBytes + delta
	if ac.cfg.MaxLogBytes > 0 && next > ac.cfg.MaxLogBytes {
		return entry.logBytes, &AdmissionError{
			Dimension: "log_bytes",
			Provider:  entry.provider,
			WSID:      wsid,
			Current:   next,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    fmt.Sprintf("cumulative log volume %d bytes exceeds limit %d bytes", next, ac.cfg.MaxLogBytes),
		}
	}
	entry.logBytes = next
	return next, nil
}

// ObserveSessionLogBytes records already-written log bytes for wsid (e.g.
// session wire log, recording, or event sink writes), advancing the cumulative
// counter so subsequent turns observe the true written total and returning an
// AdmissionError (wrapping ErrAdmissionRejected) if MaxLogBytes is exceeded.
func (ac *AdmissionController) ObserveSessionLogBytes(wsid WSID, written int64) (int64, error) {
	if written < 0 {
		return 0, &AdmissionError{
			Dimension: "log_bytes",
			WSID:      wsid,
			Current:   written,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    fmt.Sprintf("negative written log bytes %d", written),
		}
	}

	ac.mu.Lock()
	defer ac.mu.Unlock()

	entry, ok := ac.sessions[wsid]
	if !ok {
		return 0, &AdmissionError{
			Dimension: "unknown_session",
			WSID:      wsid,
			Reason:    fmt.Sprintf("session %q is not admitted", wsid),
		}
	}
	if entry.logBytes > math.MaxInt64-written {
		entry.logBytes = math.MaxInt64
	} else {
		entry.logBytes += written
	}
	if entry.state == AdmissionSessionActive && !entry.parking {
		entry.lastActive = ac.now()
	}
	if ac.cfg.MaxLogBytes > 0 && entry.logBytes > ac.cfg.MaxLogBytes {
		entry.logExceeded = true
		return entry.logBytes, &AdmissionError{
			Dimension: "log_bytes",
			Provider:  entry.provider,
			WSID:      wsid,
			Current:   entry.logBytes,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    fmt.Sprintf("cumulative log volume %d bytes exceeds limit %d bytes", entry.logBytes, ac.cfg.MaxLogBytes),
		}
	}
	return entry.logBytes, nil
}

// TryObserveSessionLogBytes checks whether appending delta bytes for wsid stays
// within MaxLogBytes before writing to disk. When allowed, it advances the
// cumulative tally and updates lastActive; when MaxLogBytes would be exceeded,
// it rejects the growth without mutating logBytes, latches logExceeded so
// subsequent writes and prompt turns are bounded, and sets FirstExceeded on the
// initial transition. Untracked or empty WSIDs are allowed without mutation.
func (ac *AdmissionController) TryObserveSessionLogBytes(wsid WSID, delta int64) (LogObserveResult, error) {
	if delta < 0 {
		return LogObserveResult{Allowed: false}, &AdmissionError{
			Dimension: "log_bytes",
			WSID:      wsid,
			Current:   delta,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    fmt.Sprintf("negative log delta %d", delta),
		}
	}
	if wsid == "" {
		return LogObserveResult{Allowed: true}, nil
	}

	ac.mu.Lock()
	defer ac.mu.Unlock()

	entry, ok := ac.sessions[wsid]
	if !ok {
		return LogObserveResult{Allowed: true}, nil
	}
	if ac.cfg.MaxLogBytes <= 0 {
		if entry.logBytes > math.MaxInt64-delta {
			entry.logBytes = math.MaxInt64
		} else {
			entry.logBytes += delta
		}
		if entry.state == AdmissionSessionActive && !entry.parking {
			entry.lastActive = ac.now()
		}
		return LogObserveResult{Allowed: true, Total: entry.logBytes}, nil
	}

	overflow := entry.logBytes > math.MaxInt64-entry.pendingLogBytes ||
		entry.logBytes+entry.pendingLogBytes > math.MaxInt64-delta
	var next int64
	if overflow {
		next = math.MaxInt64
	} else {
		next = entry.logBytes + entry.pendingLogBytes + delta
	}
	if entry.logExceeded || overflow || next > ac.cfg.MaxLogBytes {
		first := !entry.logExceeded
		entry.logExceeded = true
		res := LogObserveResult{
			Allowed:       false,
			Total:         entry.logBytes,
			Exceeded:      true,
			FirstExceeded: first,
		}
		err := &AdmissionError{
			Dimension: "log_bytes",
			Provider:  entry.provider,
			WSID:      wsid,
			Current:   next,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    fmt.Sprintf("cumulative log volume %d bytes exceeds limit %d bytes", next, ac.cfg.MaxLogBytes),
		}
		return res, err
	}

	entry.logBytes += delta
	if entry.state == AdmissionSessionActive && !entry.parking {
		entry.lastActive = ac.now()
	}
	return LogObserveResult{Allowed: true, Total: entry.logBytes}, nil
}

// SessionLogExceeded reports whether wsid has reached or exceeded MaxLogBytes.
func (ac *AdmissionController) SessionLogExceeded(wsid WSID) bool {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	entry, ok := ac.sessions[wsid]
	if !ok {
		return false
	}
	return entry.logExceeded
}

// SessionLogBytes returns the currently recorded cumulative log bytes for wsid.
func (ac *AdmissionController) SessionLogBytes(wsid WSID) (int64, bool) {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	entry, ok := ac.sessions[wsid]
	if !ok {
		return 0, false
	}
	return entry.logBytes, true
}

// PromptTurnTicket represents a reserved prompt turn that has not yet been
// committed after provider send confirmation. Callers must invoke Commit() on
// confirmed send or Rollback() on failure (typically via defer ticket.Rollback()).
// Both Commit and Rollback share a sync.Once and are idempotent.
type PromptTurnTicket struct {
	ac           *AdmissionController
	wsid         WSID
	logBytes     int64
	reservedWake bool
	once         sync.Once
}

// Commit finalizes a reserved turn: wakes any reserved parked session, updates
// lastActive, and commits the reserved prompt log bytes.
func (t *PromptTurnTicket) Commit() {
	if t == nil || t.ac == nil {
		return
	}
	t.once.Do(func() {
		t.ac.commitPromptTurn(t.wsid, t.logBytes, t.reservedWake)
	})
}

// Rollback cancels a reserved turn without waking a parked session or
// consuming log budget. Safe to defer even after Commit().
func (t *PromptTurnTicket) Rollback() {
	if t == nil || t.ac == nil {
		return
	}
	t.once.Do(func() {
		t.ac.rollbackPromptTurn(t.wsid, t.logBytes, t.reservedWake)
	})
}

func (ac *AdmissionController) checkPromptTurnLocked(wsid WSID, contextBytes int, logBytes int64) (*sessionAdmissionEntry, error) {
	if err := ac.CheckContextBytes(contextBytes); err != nil {
		return nil, err
	}
	if err := ac.CheckLogBytes(logBytes); err != nil {
		return nil, err
	}
	if wsid == "" {
		return nil, nil
	}
	entry, ok := ac.sessions[wsid]
	if !ok {
		return nil, nil
	}
	if entry.parking {
		return nil, &AdmissionError{
			Dimension: "session_parking",
			Provider:  entry.provider,
			WSID:      wsid,
			Reason:    fmt.Sprintf("session %q is parking due to idle timeout", wsid),
		}
	}
	if entry.state == AdmissionSessionParked && !entry.pendingWake {
		limit := ac.sessionLimitForLocked(entry.provider)
		active := ac.activeOrPendingWakeLocked(entry.provider)
		if limit > 0 && active >= limit {
			return nil, &AdmissionError{
				Dimension: "provider_session_limit",
				Provider:  entry.provider,
				WSID:      wsid,
				Current:   int64(active),
				Limit:     int64(limit),
				Reason:    fmt.Sprintf("cannot wake parked session %q: provider %q active limit reached (%d/%d)", wsid, entry.provider, active, limit),
			}
		}
	}
	if ac.cfg.MaxLogBytes > 0 && entry.logExceeded {
		return nil, &AdmissionError{
			Dimension: "log_bytes",
			Provider:  entry.provider,
			WSID:      wsid,
			Current:   entry.logBytes,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    fmt.Sprintf("session %q exceeded log volume limit (%d/%d bytes)", wsid, entry.logBytes, ac.cfg.MaxLogBytes),
		}
	}
	if entry.logBytes > math.MaxInt64-entry.pendingLogBytes || entry.logBytes+entry.pendingLogBytes > math.MaxInt64-logBytes {
		return nil, &AdmissionError{
			Dimension: "log_bytes",
			Provider:  entry.provider,
			WSID:      wsid,
			Current:   entry.logBytes,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    "log byte counter overflow",
		}
	}
	next := entry.logBytes + entry.pendingLogBytes + logBytes
	if ac.cfg.MaxLogBytes > 0 && next > ac.cfg.MaxLogBytes {
		return nil, &AdmissionError{
			Dimension: "log_bytes",
			Provider:  entry.provider,
			WSID:      wsid,
			Current:   next,
			Limit:     ac.cfg.MaxLogBytes,
			Reason:    fmt.Sprintf("cumulative log volume %d bytes exceeds limit %d bytes", next, ac.cfg.MaxLogBytes),
		}
	}
	return entry, nil
}

// CheckPromptTurn performs a read-only preflight admission check for context
// size, parked-session wake capacity, and cumulative log volume without mutating
// session state or consuming log budget.
func (ac *AdmissionController) CheckPromptTurn(wsid WSID, contextBytes int, logBytes int64) error {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	_, err := ac.checkPromptTurnLocked(wsid, contextBytes, logBytes)
	return err
}

// BeginPromptTurn atomically checks and reserves capacity for a prompt turn
// without waking a parked session or consuming permanent log budget until
// ticket.Commit() is called.
func (ac *AdmissionController) BeginPromptTurn(wsid WSID, contextBytes int, logBytes int64) (*PromptTurnTicket, error) {
	ac.mu.Lock()
	defer ac.mu.Unlock()

	entry, err := ac.checkPromptTurnLocked(wsid, contextBytes, logBytes)
	if err != nil {
		return nil, err
	}
	if entry == nil {
		return &PromptTurnTicket{ac: ac, wsid: wsid}, nil
	}
	reservedWake := false
	if entry.state == AdmissionSessionParked && !entry.pendingWake {
		entry.pendingWake = true
		reservedWake = true
	}
	entry.pendingTurns++
	entry.pendingLogBytes += logBytes
	return &PromptTurnTicket{
		ac:           ac,
		wsid:         wsid,
		logBytes:     logBytes,
		reservedWake: reservedWake,
	}, nil
}

func (ac *AdmissionController) commitPromptTurn(wsid WSID, logBytes int64, reservedWake bool) {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	entry, ok := ac.sessions[wsid]
	if !ok {
		return
	}
	if entry.pendingTurns > 0 {
		entry.pendingTurns--
	}
	if entry.state == AdmissionSessionParked && (reservedWake || entry.pendingWake) {
		entry.pendingWake = false
		entry.state = AdmissionSessionActive
		entry.parkedAt = time.Time{}
	}
	entry.lastActive = ac.now()
	entry.pendingLogBytes -= logBytes
	if entry.pendingLogBytes < 0 {
		entry.pendingLogBytes = 0
	}
	if logBytes > 0 {
		if entry.logBytes > math.MaxInt64-logBytes {
			entry.logBytes = math.MaxInt64
		} else {
			entry.logBytes += logBytes
		}
	}
}

func (ac *AdmissionController) rollbackPromptTurn(wsid WSID, logBytes int64, reservedWake bool) {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	entry, ok := ac.sessions[wsid]
	if !ok {
		return
	}
	if entry.pendingTurns > 0 {
		entry.pendingTurns--
	}
	if (reservedWake || entry.pendingTurns == 0) && entry.pendingWake && entry.pendingTurns == 0 {
		entry.pendingWake = false
	}
	entry.pendingLogBytes -= logBytes
	if entry.pendingLogBytes < 0 {
		entry.pendingLogBytes = 0
	}
}

// AcquireEvidenceSlot attempts to reserve one concurrent evidence-runner slot.
// When MaxConcurrentEvidenceRuns is saturated, it fails immediately and
// deterministically with an error wrapping ErrAdmissionRejected.
func (ac *AdmissionController) AcquireEvidenceSlot() (*EvidenceSlotToken, error) {
	ac.mu.Lock()
	defer ac.mu.Unlock()

	if ac.cfg.MaxConcurrentEvidenceRuns > 0 && ac.activeEvidence >= ac.cfg.MaxConcurrentEvidenceRuns {
		return nil, &AdmissionError{
			Dimension: "evidence_concurrency",
			Current:   int64(ac.activeEvidence),
			Limit:     int64(ac.cfg.MaxConcurrentEvidenceRuns),
			Reason:    fmt.Sprintf("evidence runner concurrency limit reached (%d/%d)", ac.activeEvidence, ac.cfg.MaxConcurrentEvidenceRuns),
		}
	}
	ac.activeEvidence++
	return &EvidenceSlotToken{ac: ac}, nil
}

func (ac *AdmissionController) releaseEvidenceSlot() {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	if ac.activeEvidence > 0 {
		ac.activeEvidence--
	}
}

// ActiveEvidenceSlots returns the number of currently acquired evidence slots.
func (ac *AdmissionController) ActiveEvidenceSlots() int {
	ac.mu.Lock()
	defer ac.mu.Unlock()
	return ac.activeEvidence
}

// Snapshot returns a point-in-time copy of admission metrics.
func (ac *AdmissionController) Snapshot() AdmissionSnapshot {
	ac.mu.Lock()
	defer ac.mu.Unlock()

	active := make(map[contract.Provider]int)
	parked := make(map[contract.Provider]int)
	for _, entry := range ac.sessions {
		switch entry.state {
		case AdmissionSessionActive:
			active[entry.provider]++
		case AdmissionSessionParked:
			parked[entry.provider]++
		}
	}
	var last *UsageReport
	if ac.lastUsage != nil {
		copied := copyUsageReport(*ac.lastUsage)
		last = &copied
	}
	return AdmissionSnapshot{
		ActiveByProvider:    active,
		ParkedByProvider:    parked,
		ActiveEvidenceSlots: ac.activeEvidence,
		LastUsage:           last,
	}
}
