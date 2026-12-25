package bridge

import (
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	autoRestoreInterval      = 30 * time.Second
	autoRestoreCheckInterval = 5 * time.Minute
	autoRestoreResetDelay    = 2 * time.Minute
)

var (
	autoRestoreMu     sync.Mutex
	autoRestoreCancel chan struct{}
)

// startAutoRestoreLoop watches cached reset timestamps for credentials that
// were disabled automatically. A reset time only becomes due after a fixed
// delay, then triggers a fresh quota check; refreshKeyQuotas decides to
// re-enable the credential only after that check succeeds and confirms that at
// least one pool is usable.
func startAutoRestoreLoop() {
	autoRestoreMu.Lock()
	if autoRestoreCancel != nil {
		autoRestoreMu.Unlock()
		return
	}
	cancel := make(chan struct{})
	autoRestoreCancel = cancel
	autoRestoreMu.Unlock()
	go func() {
		ticker := time.NewTicker(autoRestoreInterval)
		defer ticker.Stop()
		attempts := make(map[string]time.Time)
		for {
			select {
			case now := <-ticker.C:
				if !autoRestoreDataReady() {
					continue
				}
				quotaWatch.check(currentState(), now)
				checkDueAutoDisabledKeys(now, attempts)
			case <-quotaWatch.wake:
				if !autoRestoreDataReady() {
					continue
				}
				quotaWatch.check(currentState(), time.Now())
			case <-cancel:
				return
			}
		}
	}()
}

func stopAutoRestoreLoop() {
	autoRestoreMu.Lock()
	if autoRestoreCancel != nil {
		close(autoRestoreCancel)
		autoRestoreCancel = nil
	}
	autoRestoreMu.Unlock()
}

func autoRestoreDataReady() bool {
	if strings.TrimSpace(os.Getenv("MISTRAL_BRIDGE_DATA_DIR")) != "" {
		return true
	}
	dataMu.Lock()
	ready := strings.TrimSpace(dataDir) != ""
	dataMu.Unlock()
	return ready
}

func freshQuotaUsable(quota keyQuota, now time.Time) bool {
	return quota.Error == "" && keyQuotaUsable(quota, now)
}

func quotaPeriodResetDue(hasLimit bool, remaining, usedPercent float64, resetAt string, now time.Time) bool {
	if !quotaPeriodExhausted(hasLimit, remaining, usedPercent) {
		return false
	}
	reset, err := time.Parse(time.RFC3339, resetAt)
	return err == nil && !reset.Add(autoRestoreResetDelay).After(now)
}

func quotaResetDue(quota keyQuota, now time.Time) bool {
	if !quota.Available {
		return false
	}
	if quotaPeriodResetDue(keyQuotaHasLimit(quota), quota.Remaining, quota.UsedPercent, quota.ResetAt, now) {
		return true
	}
	for _, window := range quota.Windows {
		if quotaPeriodResetDue(window.HasLimit, window.Remaining, window.UsedPercent, window.ResetAt, now) {
			return true
		}
	}
	return false
}

func autoDisabledResetDue(quotas *keyQuotas, now time.Time) bool {
	if quotas == nil {
		return false
	}
	return quotaResetDue(quotas.Vibe, now) || quotaResetDue(quotas.Studio, now)
}

// checkDueAutoDisabledKeys performs a real quota query for auto-disabled
// credentials once a cached reset time plus autoRestoreResetDelay has passed.
// A successful query with at least one usable pool re-enables the credential
// inside refreshKeyQuotas; a failed query leaves it disabled. Repeated
// background checks for the same credential are limited to once per
// autoRestoreCheckInterval.
func checkDueAutoDisabledKeys(now time.Time, attempts map[string]time.Time) {
	snapshot := currentState()
	for _, key := range snapshot.Keys {
		if !key.AutoDisabled || !autoDisabledResetDue(key.Quotas, now) {
			continue
		}
		if last, ok := attempts[key.ID]; ok && now.Sub(last) < autoRestoreCheckInterval {
			continue
		}
		attempts[key.ID] = now
		if _, err := refreshKeyQuotas(key.ID, true, ""); err != nil {
			log.Printf("%s: confirm quota for auto-disabled credential %s: %v", pluginID, key.ID, err)
		}
	}
}
