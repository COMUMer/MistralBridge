package bridge

import (
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

const autoRestoreInterval = 30 * time.Second

var (
	autoRestoreMu     sync.Mutex
	autoRestoreCancel chan struct{}
)

// startAutoRestoreLoop periodically re-enables credentials that were disabled
// automatically after both quota pools ran out. It only uses the cached reset
// timestamps; a manual quota refresh can detect earlier recoveries.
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
		for {
			select {
			case now := <-ticker.C:
				if !autoRestoreDataReady() {
					continue
				}
				if err := restoreAutoDisabledKeys(now); err != nil {
					log.Printf("%s: restore auto-disabled credentials: %v", pluginID, err)
				}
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

func restoreAutoDisabledKeys(now time.Time) error {
	snapshot := currentState()
	eligible := false
	for _, key := range snapshot.Keys {
		if !key.AutoDisabled || key.Quotas == nil {
			continue
		}
		if keyQuotaUsable(key.Quotas.Vibe, now) || keyQuotaUsable(key.Quotas.Studio, now) {
			eligible = true
			break
		}
	}
	if !eligible {
		return nil
	}
	before := currentState()
	changed := false
	if err := mutateState(func(s *pluginState) error {
		for i := range s.Keys {
			key := &s.Keys[i]
			if !key.AutoDisabled {
				continue
			}
			if key.Enabled {
				key.AutoDisabled = false
				changed = true
				continue
			}
			if key.Quotas != nil && (keyQuotaUsable(key.Quotas.Vibe, now) || keyQuotaUsable(key.Quotas.Studio, now)) {
				key.Enabled = true
				key.AutoDisabled = false
				changed = true
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if changed && nativeAuthEnabled.Load() {
		nativeEditMu.Lock()
		syncErr := syncNativeAuthsAfterMutation(&before)
		nativeEditMu.Unlock()
		if syncErr != nil {
			return syncErr
		}
	}
	return nil
}
