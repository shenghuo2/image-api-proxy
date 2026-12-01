package proxy

import "errors"

func keyHasPendingReservations(key clientKey) bool {
	if key.FixedPending > 0 || key.PurchasedPending > 0 || key.OpusPending > 0 {
		return true
	}
	for _, bucket := range key.OpusBuckets {
		if bucket.Pending > 0 {
			return true
		}
	}
	return false
}

// queueMu also guards admission of synchronous and durable generation requests.
func (h *ManagedHandler) keyHasUnfinishedRequestsLocked(keyID string) bool {
	for _, t := range h.active {
		if t.keyID == keyID {
			return true
		}
	}
	for _, ticket := range h.waiting {
		if ticket.keyID == keyID && ticket.ctx.Err() == nil {
			return true
		}
	}
	return false
}

func (h *ManagedHandler) accountChangeBlockedReason(key clientKey) string {
	h.queueMu.Lock()
	defer h.queueMu.Unlock()
	return h.accountChangeBlockedReasonLocked(key)
}

func (h *ManagedHandler) accountChangeBlockedReasonLocked(key clientKey) string {
	if h.keyHasUnfinishedRequestsLocked(key.ID) {
		return "unfinished_requests"
	}
	if keyHasPendingReservations(key) {
		return "pending_reservations"
	}
	return ""
}

func accountChangeError(reason string) error {
	switch reason {
	case "unfinished_requests":
		return errors.New("wait for running requests and complete or cancel queued jobs before changing account")
	case "pending_reservations":
		return errors.New("reconcile pending reservations before changing account")
	default:
		return nil
	}
}
