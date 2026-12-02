package proxy

import (
	"context"
	"errors"
	"net/http"
	"time"
)

var errQueueFull = errors.New("queue full")
var errKeyQueueFull = errors.New("key queue full")
var errQueueDraining = errors.New("queue draining")

const globalQueueLane = "__global__"

type ticket struct {
	ctx              context.Context
	cancel           context.CancelFunc
	id               string
	keyID            string
	route            string
	accountID        string
	candidates       []string
	keyMaxConcurrent int
	queuedAt         time.Time
	startedAt        time.Time
	ready            chan struct{}
}

type queueEntry struct {
	ID          string    `json:"id,omitempty"`
	Position    int       `json:"position,omitempty"`
	KeyID       string    `json:"key_id,omitempty"`
	KeyName     string    `json:"key_name"`
	AccountID   string    `json:"account_id,omitempty"`
	AccountName string    `json:"account_name,omitempty"`
	Route       string    `json:"route"`
	QueuedAt    time.Time `json:"queued_at"`
	StartedAt   time.Time `json:"started_at,omitempty"`
}

type queueSnapshot struct {
	Capacity       int          `json:"capacity"`
	MaxConcurrency int          `json:"max_concurrency"`
	Active         *queueEntry  `json:"active"`
	ActiveList     []queueEntry `json:"active_list"`
	Waiting        []queueEntry `json:"waiting"`
}

func (h *ManagedHandler) enter(ctx context.Context, keyID, route string, limit int) (func(), error) {
	_, _, release, err := h.enterWithTicket(ctx, keyID, route, limit, -1, nil)
	return release, err
}

func (h *ManagedHandler) enterJob(ctx context.Context, keyID, route string, queueLimit, concurrencyLimit int, candidates []string) (*ticket, func(), error) {
	_, t, release, err := h.enterWithTicket(ctx, keyID, route, queueLimit, concurrencyLimit, candidates)
	return t, release, err
}

func (h *ManagedHandler) enterWithTicket(ctx context.Context, keyID, route string, queueLimit, concurrencyLimit int, candidates []string) (string, *ticket, func(), error) {
	if err := ctx.Err(); err != nil {
		return "", nil, nil, err
	}
	waitCtx, cancel := context.WithCancel(ctx)
	t := &ticket{
		ctx:              waitCtx,
		cancel:           cancel,
		keyID:            keyID,
		route:            route,
		candidates:       append([]string(nil), candidates...),
		keyMaxConcurrent: concurrencyLimit,
		queuedAt:         time.Now(),
		ready:            make(chan struct{}),
	}
	if err := h.enqueue(t, queueLimit, nil); err != nil {
		cancel()
		return "", nil, nil, err
	}
	release, err := h.waitTicket(t)
	if err != nil {
		cancel()
		return "", nil, nil, err
	}
	h.queueMu.Lock()
	assigned := t.accountID
	h.queueMu.Unlock()
	return assigned, t, func() { release(); cancel() }, nil
}

func (h *ManagedHandler) enqueue(t *ticket, limit int, beforeAppend func() error) error {
	h.queueMu.Lock()
	defer h.queueMu.Unlock()
	return h.enqueueLocked(t, limit, beforeAppend)
}

func (h *ManagedHandler) activeForAccountLocked(accountID string) int {
	count := 0
	for _, item := range h.active {
		if item.accountID == accountID {
			count++
		}
	}
	return count
}

func (h *ManagedHandler) activeForKeyLocked(keyID string) int {
	count := 0
	for _, item := range h.active {
		if item.keyID == keyID {
			count++
		}
	}
	return count
}

func (h *ManagedHandler) accountSlotLimitLocked(accountID string) int {
	if accountID == "" || accountID == globalQueueLane {
		return 1
	}
	account, ok := h.accounts.find(accountID)
	if !ok {
		return 1
	}
	return account.maxConcurrency()
}

func (h *ManagedHandler) keySlotLimitLocked(t *ticket) int {
	if t.keyID != "" && h.store != nil {
		if limit, ok := h.store.concurrencyLimitByID(t.keyID); ok {
			return limit
		}
	}
	return t.keyMaxConcurrent
}

func (h *ManagedHandler) hasWaitingGlobalBarrierLocked() bool {
	for _, item := range h.waiting {
		if len(item.candidates) == 0 && item.ctx.Err() == nil {
			return true
		}
	}
	return false
}

func (h *ManagedHandler) pickAccountLocked(t *ticket, respectBarrier bool) (string, bool) {
	if len(t.candidates) == 0 {
		// Global operations (admin mutations, queue barriers) require all active slots to drain.
		if len(h.active) == 0 {
			return globalQueueLane, true
		}
		return "", false
	}
	if h.activeForAccountLocked(globalQueueLane) > 0 {
		return "", false
	}
	if respectBarrier && h.hasWaitingGlobalBarrierLocked() {
		return "", false
	}
	limit := h.keySlotLimitLocked(t)
	if t.keyID != "" && limit > 0 && h.activeForKeyLocked(t.keyID) >= limit {
		return "", false
	}
	start := 0
	if len(t.candidates) > 1 {
		start = h.poolCursor % len(t.candidates)
	}
	for offset := range t.candidates {
		idx := (start + offset) % len(t.candidates)
		accountID := t.candidates[idx]
		if h.activeForAccountLocked(accountID) < h.accountSlotLimitLocked(accountID) {
			if len(t.candidates) > 1 {
				h.poolCursor = (idx + 1) % len(t.candidates)
			}
			return accountID, true
		}
	}
	return "", false
}

func (h *ManagedHandler) enqueueLocked(t *ticket, limit int, beforeAppend func() error) error {
	if h.draining {
		return errQueueDraining
	}
	accountID, canStart := h.pickAccountLocked(t, true)
	if !canStart {
		if t.keyID != "" && limit >= 0 && h.waitingForKeyLocked(t.keyID) >= limit {
			return errKeyQueueFull
		}
		if len(h.waiting) >= h.queueSize {
			return errQueueFull
		}
	}
	if beforeAppend != nil {
		if err := beforeAppend(); err != nil {
			return err
		}
	}
	if canStart {
		t.accountID = accountID
		t.startedAt = time.Now()
		h.active = append(h.active, t)
		close(t.ready)
	} else {
		h.waiting = append(h.waiting, t)
	}
	return nil
}

func (h *ManagedHandler) waitTicket(t *ticket) (func(), error) {
	select {
	case <-t.ready:
		return func() { h.finish(t) }, nil
	case <-t.ctx.Done():
		h.cancel(t)
		return nil, t.ctx.Err()
	}
}

func (h *ManagedHandler) waitingForKeyLocked(keyID string) int {
	count := 0
	for _, t := range h.waiting {
		if t.keyID == keyID {
			count++
		}
	}
	return count
}

func (h *ManagedHandler) queueLength() int {
	h.queueMu.Lock()
	defer h.queueMu.Unlock()
	return len(h.waiting)
}

func (h *ManagedHandler) keyQueueLength(keyID string) int {
	h.queueMu.Lock()
	defer h.queueMu.Unlock()
	return h.waitingForKeyLocked(keyID)
}

func (h *ManagedHandler) trySwitchAccount(t *ticket, targetAccountID string) bool {
	if t == nil {
		return true
	}
	h.queueMu.Lock()
	defer h.queueMu.Unlock()
	found := false
	for _, item := range h.active {
		if item == t {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	if t.accountID == targetAccountID {
		return true
	}
	if h.activeForAccountLocked(targetAccountID) >= h.accountSlotLimitLocked(targetAccountID) {
		return false
	}
	t.accountID = targetAccountID
	if !h.draining {
		h.dispatchLocked()
	}
	return true
}

func (h *ManagedHandler) ticketAccountID(t *ticket) string {
	if t == nil {
		return ""
	}
	h.queueMu.Lock()
	defer h.queueMu.Unlock()
	return t.accountID
}

func (h *ManagedHandler) dispatchLocked() {
	if h.draining || len(h.waiting) == 0 {
		return
	}
	kept := h.waiting[:0]
	barrierBlocked := false
	for _, next := range h.waiting {
		if next.ctx.Err() != nil {
			continue
		}
		if barrierBlocked {
			kept = append(kept, next)
			continue
		}
		accountID, ok := h.pickAccountLocked(next, false)
		if !ok {
			if len(next.candidates) == 0 {
				// Preserve strict FIFO ordering across a waiting global barrier.
				barrierBlocked = true
			}
			kept = append(kept, next)
			continue
		}
		next.accountID = accountID
		next.startedAt = time.Now()
		h.active = append(h.active, next)
		close(next.ready)
	}
	for i := len(kept); i < len(h.waiting); i++ {
		h.waiting[i] = nil
	}
	h.waiting = kept
}

func (h *ManagedHandler) wakeQueue() {
	h.queueMu.Lock()
	defer h.queueMu.Unlock()
	h.dispatchLocked()
}

func (h *ManagedHandler) finish(t *ticket) {
	h.queueMu.Lock()
	defer h.queueMu.Unlock()
	removed := false
	for i, item := range h.active {
		if item == t {
			copy(h.active[i:], h.active[i+1:])
			h.active[len(h.active)-1] = nil
			h.active = h.active[:len(h.active)-1]
			removed = true
			break
		}
	}
	if !removed || h.draining {
		return
	}
	h.dispatchLocked()
}

// BeginDrain lets active requests finish and leaves durable waiters on disk.
func (h *ManagedHandler) BeginDrain() {
	h.stopPlanaRefresh()
	if h.logs != nil {
		h.logs.once.Do(func() { close(h.logs.stop) })
	}
	h.queueMu.Lock()
	h.draining = true
	for _, t := range h.waiting {
		if t.cancel != nil {
			t.cancel()
		}
	}
	h.queueMu.Unlock()
}

func (h *ManagedHandler) WaitActive(ctx context.Context) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		h.queueMu.Lock()
		active := len(h.active) > 0
		h.queueMu.Unlock()
		if !active {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (h *ManagedHandler) cancel(t *ticket) {
	h.queueMu.Lock()
	for _, item := range h.active {
		if item == t {
			h.queueMu.Unlock()
			h.finish(t)
			return
		}
	}
	removedWaiting := false
	for i, waiting := range h.waiting {
		if waiting == t {
			copy(h.waiting[i:], h.waiting[i+1:])
			h.waiting[len(h.waiting)-1] = nil
			h.waiting = h.waiting[:len(h.waiting)-1]
			removedWaiting = true
			break
		}
	}
	if removedWaiting && !h.draining {
		h.dispatchLocked()
	}
	h.queueMu.Unlock()
}

func (h *ManagedHandler) queueState() queueSnapshot {
	h.queueMu.Lock()
	state := queueSnapshot{
		Capacity:   h.queueSize,
		ActiveList: make([]queueEntry, 0, len(h.active)),
		Waiting:    make([]queueEntry, 0, len(h.waiting)),
	}
	for _, item := range h.active {
		entry := queueEntry{
			ID:        item.id,
			KeyID:     item.keyID,
			AccountID: item.accountID,
			Route:     item.route,
			QueuedAt:  item.queuedAt,
			StartedAt: item.startedAt,
		}
		if entry.AccountID == globalQueueLane {
			entry.AccountID = ""
		}
		state.ActiveList = append(state.ActiveList, entry)
	}
	for i, t := range h.waiting {
		state.Waiting = append(state.Waiting, queueEntry{ID: t.id, Position: i + 1, KeyID: t.keyID, Route: t.route, QueuedAt: t.queuedAt})
	}
	h.queueMu.Unlock()

	names := make(map[string]string)
	for _, key := range h.store.snapshot() {
		names[key.ID] = key.Name
	}
	accountNames := make(map[string]string)
	maxConcurrency := 0
	for _, account := range h.accounts.snapshot() {
		accountNames[account.ID] = account.Name
		if !account.Disabled {
			maxConcurrency += account.maxConcurrency()
		}
	}
	if maxConcurrency < 1 {
		maxConcurrency = 1
	}
	state.MaxConcurrency = maxConcurrency
	nameEntry := func(entry *queueEntry) {
		if entry.KeyID == "" {
			entry.KeyName = "管理员"
		} else if name := names[entry.KeyID]; name != "" {
			entry.KeyName = name
		} else {
			entry.KeyName = entry.KeyID
		}
		if entry.AccountID != "" {
			if name := accountNames[entry.AccountID]; name != "" {
				entry.AccountName = name
			} else {
				entry.AccountName = entry.AccountID
			}
		}
	}
	for i := range state.ActiveList {
		nameEntry(&state.ActiveList[i])
	}
	if len(state.ActiveList) > 0 {
		first := state.ActiveList[0]
		state.Active = &first
	}
	for i := range state.Waiting {
		nameEntry(&state.Waiting[i])
	}
	return state
}

func (h *ManagedHandler) serveAdminQueue(w http.ResponseWriter, _ *http.Request) {
	jsonReply(w, http.StatusOK, h.queueState())
}
