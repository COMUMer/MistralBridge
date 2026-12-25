package bridge

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	quotaPollHealthyInterval      = 30 * time.Minute
	quotaPollHealthyIdleInterval  = 60 * time.Minute
	quotaPollLowInterval          = 5 * time.Minute
	quotaPollLowIdleInterval      = 15 * time.Minute
	quotaPollCriticalInterval     = 2 * time.Minute
	quotaPollCriticalIdleInterval = 5 * time.Minute
	quotaPollIdleAfter            = 60 * time.Minute
	quotaPollMaxConcurrent        = 8
	quotaPollLowPercent           = 90.0
	quotaPollLowRemaining         = 5.0
	quotaPollCriticalPercent      = 98.0
	quotaPollCriticalRemaining    = 1.0
	quotaVerificationThrottle     = 30 * time.Second
)

var quotaPollErrorBackoff = []time.Duration{
	5 * time.Minute,
	10 * time.Minute,
	30 * time.Minute,
}

const (
	quotaPollHealthy = iota
	quotaPollLow
	quotaPollCritical
)

type quotaMonitor struct {
	mu             sync.Mutex
	lastUsed       map[string]time.Time
	failures       map[string]int
	lastAttempt    map[string]time.Time
	lastErrorCheck map[string]time.Time
	pending        map[string]bool
	inFlight       map[string]bool
	slots          chan struct{}
	wake           chan struct{}
}

func newQuotaMonitor() *quotaMonitor {
	return &quotaMonitor{
		lastUsed:       make(map[string]time.Time),
		failures:       make(map[string]int),
		lastAttempt:    make(map[string]time.Time),
		lastErrorCheck: make(map[string]time.Time),
		pending:        make(map[string]bool),
		inFlight:       make(map[string]bool),
		slots:          make(chan struct{}, quotaPollMaxConcurrent),
		wake:           make(chan struct{}, 1),
	}
}

var quotaWatch = newQuotaMonitor()

func noteQuotaUsage(keyID string) {
	if keyID == "" {
		return
	}
	quotaWatch.noteUsage(keyID, time.Now())
}

func (m *quotaMonitor) noteUsage(keyID string, now time.Time) {
	if m == nil || keyID == "" {
		return
	}
	m.mu.Lock()
	m.lastUsed[keyID] = now
	m.mu.Unlock()
}

func quotaPollPeriodLevel(hasLimit bool, remaining, usedPercent float64, resetAt string, now time.Time) int {
	if reset, err := time.Parse(time.RFC3339, resetAt); err == nil && !reset.After(now) {
		return quotaPollHealthy
	}
	if usedPercent >= quotaPollCriticalPercent || (hasLimit && remaining <= quotaPollCriticalRemaining) {
		return quotaPollCritical
	}
	if usedPercent >= quotaPollLowPercent || (hasLimit && remaining <= quotaPollLowRemaining) {
		return quotaPollLow
	}
	return quotaPollHealthy
}

func quotaPollPoolLevel(quota keyQuota, now time.Time) int {
	if !quota.Available {
		return quotaPollHealthy
	}
	level := quotaPollPeriodLevel(keyQuotaHasLimit(quota), quota.Remaining, quota.UsedPercent, quota.ResetAt, now)
	if level == quotaPollCritical {
		return level
	}
	for _, window := range quota.Windows {
		if windowLevel := quotaPollPeriodLevel(window.HasLimit, window.Remaining, window.UsedPercent, window.ResetAt, now); windowLevel > level {
			level = windowLevel
		}
	}
	return level
}

func quotaPollLevel(quotas *keyQuotas, now time.Time) int {
	if quotas == nil {
		return quotaPollHealthy
	}
	level := quotaPollPoolLevel(quotas.Vibe, now)
	if studioLevel := quotaPollPoolLevel(quotas.Studio, now); studioLevel > level {
		level = studioLevel
	}
	return level
}

func quotaPollInterval(level int, idle bool) time.Duration {
	switch level {
	case quotaPollCritical:
		if idle {
			return quotaPollCriticalIdleInterval
		}
		return quotaPollCriticalInterval
	case quotaPollLow:
		if idle {
			return quotaPollLowIdleInterval
		}
		return quotaPollLowInterval
	default:
		if idle {
			return quotaPollHealthyIdleInterval
		}
		return quotaPollHealthyInterval
	}
}

func quotaPollBackoff(failures int) time.Duration {
	if failures <= 0 {
		return 0
	}
	if failures > len(quotaPollErrorBackoff) {
		failures = len(quotaPollErrorBackoff)
	}
	return quotaPollErrorBackoff[failures-1]
}

// quotaPollResetDue reports whether an exhausted period's reset time plus the
// fixed post-reset delay has passed and the cached quota snapshot predates it.
// This is only a trigger; refreshKeyQuotas still has to confirm the result.
func quotaPollResetDue(quotas *keyQuotas, updatedAt, now time.Time) bool {
	if quotas == nil {
		return false
	}
	periodDue := func(hasLimit bool, remaining, usedPercent float64, resetAt string) bool {
		if !quotaPeriodExhausted(hasLimit, remaining, usedPercent) {
			return false
		}
		reset, err := time.Parse(time.RFC3339, resetAt)
		if err != nil {
			return false
		}
		resetCheck := reset.Add(autoRestoreResetDelay)
		return !resetCheck.After(now) && updatedAt.Before(resetCheck)
	}
	poolDue := func(quota keyQuota) bool {
		if periodDue(keyQuotaHasLimit(quota), quota.Remaining, quota.UsedPercent, quota.ResetAt) {
			return true
		}
		for _, window := range quota.Windows {
			if periodDue(window.HasLimit, window.Remaining, window.UsedPercent, window.ResetAt) {
				return true
			}
		}
		return false
	}
	return poolDue(quotas.Vibe) || poolDue(quotas.Studio)
}

func (m *quotaMonitor) isIdleLocked(keyID string, now time.Time) bool {
	last := m.lastUsed[keyID]
	if last.IsZero() {
		m.lastUsed[keyID] = now
		return false
	}
	return now.Sub(last) >= quotaPollIdleAfter
}

func (m *quotaMonitor) intervalLocked(key apiKey, now time.Time) time.Duration {
	return quotaPollInterval(quotaPollLevel(key.Quotas, now), m.isIdleLocked(key.ID, now))
}

func (m *quotaMonitor) dueLocked(key apiKey, now time.Time) bool {
	if key.ID == "" || !key.Enabled || key.AutoDisabled {
		return false
	}
	if m.inFlight[key.ID] {
		return false
	}
	if m.pending[key.ID] {
		return true
	}
	if key.Quotas == nil {
		return true
	}
	failures := m.failures[key.ID]
	if failures == 0 && quotaRefreshFailed(key) {
		return now.Sub(key.Quotas.UpdatedAt) >= quotaPollBackoff(1)
	}
	if failures > 0 {
		last, observed := m.lastAttempt[key.ID]
		if !observed || key.Quotas.UpdatedAt.After(last) {
			delete(m.failures, key.ID)
		} else {
			return now.Sub(key.Quotas.UpdatedAt) >= quotaPollBackoff(failures)
		}
	}
	if now.Sub(key.Quotas.UpdatedAt) >= m.intervalLocked(key, now) {
		return true
	}
	return quotaPollResetDue(key.Quotas, key.Quotas.UpdatedAt, now)
}

// check launches bounded asynchronous quota refreshes for due enabled
// credentials. It never queries disabled credentials: auto-disabled ones are
// handled by checkDueAutoDisabledKeys after their reset delay.
func (m *quotaMonitor) check(settings pluginState, now time.Time) {
	if m == nil {
		return
	}
	launch := make([]string, 0, quotaPollMaxConcurrent)
	m.mu.Lock()
	for _, key := range settings.Keys {
		if !m.dueLocked(key, now) {
			continue
		}
		select {
		case m.slots <- struct{}{}:
			m.inFlight[key.ID] = true
			delete(m.pending, key.ID)
			launch = append(launch, key.ID)
		default:
			m.mu.Unlock()
			for _, id := range launch {
				go m.run(id)
			}
			return
		}
	}
	m.mu.Unlock()
	for _, id := range launch {
		go m.run(id)
	}
}

func quotaRefreshFailed(key apiKey) bool {
	if key.Quotas == nil {
		return true
	}
	return key.Quotas.Vibe.Error != "" && key.Quotas.Studio.Error != ""
}

func (m *quotaMonitor) run(keyID string) {
	defer func() {
		<-m.slots
		// Wake the monitor immediately so a due queue can refill this slot
		// instead of waiting for the next 30-second scan.
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}()
	key, err := refreshKeyQuotas(keyID, true, "")
	finished := time.Now()
	m.mu.Lock()
	delete(m.inFlight, keyID)
	m.lastAttempt[keyID] = finished
	if err != nil || quotaRefreshFailed(key) {
		failures := m.failures[keyID] + 1
		if failures > len(quotaPollErrorBackoff) {
			failures = len(quotaPollErrorBackoff)
		}
		m.failures[keyID] = failures
	} else {
		delete(m.failures, keyID)
	}
	m.mu.Unlock()
}

// requestVerification is the async verification path used after a suspicious
// Mistral error. It is throttled per credential, marks it for an immediate
// check, and wakes the monitor loop. If no worker slot is available, the next
// monitor tick picks the pending credential up.
func (m *quotaMonitor) requestVerification(keyID string, now time.Time) {
	if m == nil || keyID == "" {
		return
	}
	m.mu.Lock()
	if last, ok := m.lastErrorCheck[keyID]; ok && now.Sub(last) < quotaVerificationThrottle {
		m.mu.Unlock()
		return
	}
	m.lastErrorCheck[keyID] = now
	m.pending[keyID] = true
	m.mu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func shouldVerifyQuotaAfterUpstreamError(status int, body []byte) bool {
	if status == http.StatusTooManyRequests || status == http.StatusPaymentRequired {
		return true
	}
	if status < 400 {
		return false
	}
	if len(body) > 4096 {
		body = body[:4096]
	}
	text := strings.ToLower(string(body))
	for _, marker := range []string{
		"quota",
		"billing",
		"insufficient",
		"balance",
		"credit",
		"monthly limit",
		"weekly limit",
		"usage limit",
		"limit exceeded",
		"too many requests",
		"rate limit",
		"exhausted",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func triggerQuotaVerification(keyID string, status int, body []byte) {
	if keyID == "" || !shouldVerifyQuotaAfterUpstreamError(status, body) {
		return
	}
	quotaWatch.requestVerification(keyID, time.Now())
}
