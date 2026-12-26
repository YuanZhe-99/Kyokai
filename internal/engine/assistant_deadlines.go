package engine

import "time"

// assistantRetry limits retries for one failed operation. All fields are protected by m.mu.
type assistantRetry struct {
	timer   *time.Timer
	attempt int
	version uint64
}

// reset cancels a pending wakeup, including callbacks already waiting for m.mu.
func (r *assistantRetry) reset() {
	if r.timer != nil {
		r.timer.Stop()
	}
	*r = assistantRetry{}
}

// retryLocked schedules only a wakeup. The sync loop always reads current state.
func (m *assistantManager) retryLocked(r *assistantRetry) {
	if m.closed || m.parentCtx != nil && m.parentCtx.Err() != nil {
		return
	}
	if r.version != m.stateVersion {
		r.reset()
		r.version = m.stateVersion
	}
	if r.timer != nil || r.attempt >= 4 {
		return
	}
	delay := (250 * time.Millisecond) << r.attempt
	r.attempt++
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if r.timer != timer {
			return
		}
		r.timer = nil
		if !m.closed && (m.parentCtx == nil || m.parentCtx.Err() == nil) {
			m.triggerSync()
		}
	})
	r.timer = timer
}

// cancelDeadlinesLocked retires timers and transient route evidence at lifecycle boundaries.
func (m *assistantManager) cancelDeadlinesLocked() {
	m.coreRetry.reset()
	m.lanRetry.reset()
	if m.arbTimer != nil {
		m.arbTimer.Stop()
		m.arbTimer = nil
	}
	if m.routeTimer != nil {
		m.routeTimer.Stop()
	}
	m.routeTimer = nil
	m.routeDeadline = time.Time{}
	clear(m.resolvedPeers)
	m.resolvedUntil = time.Time{}
	m.discSnapBuilt = false
}

// expireRoutesAtLocked keeps the earliest outstanding native route expiry.
// A later incremental update must not extend the lifetime of an earlier one.
func (m *assistantManager) expireRoutesAtLocked(deadline time.Time) {
	if m.closed || m.suspended || deadline.IsZero() {
		return
	}
	if m.routeTimer != nil {
		if !deadline.Before(m.routeDeadline) {
			return
		}
		m.routeTimer.Stop()
	}
	m.routeDeadline = deadline
	var timer *time.Timer
	timer = time.AfterFunc(time.Until(deadline), func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.routeTimer != timer {
			return
		}
		m.routeTimer = nil
		m.routeDeadline = time.Time{}
		if m.closed || m.suspended || m.parentCtx != nil && m.parentCtx.Err() != nil {
			return
		}
		m.discSnapBuilt = false
		m.lastSyncJSON = nil
		m.triggerSync()
	})
	m.routeTimer = timer
}
