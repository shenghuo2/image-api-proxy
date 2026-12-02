package proxy

import (
	"net/http"
	"sync"
	"time"
)

type adminQuotaRefresh struct {
	account   upstreamAccount
	token     string
	previous  *quotaSnapshot
	epoch     uint64
	started   time.Time
	quota     upstreamQuota
	refreshed time.Time
	err       error
}

// adminQuotas fetches upstream balances outside the generation queue using quotaMu.
func (h *ManagedHandler) adminQuotas(r *http.Request, accountID string, force bool) (map[string]*quotaSnapshot, func(), error) {
	if err := r.Context().Err(); err != nil {
		return nil, nil, err
	}
	release := func() {}
	accounts := h.accounts.snapshot()
	results := make(map[string]*quotaSnapshot)
	var refreshes []*adminQuotaRefresh
	now := time.Now()
	floor := min(30*time.Second, h.quotaTTL)
	planaStaleFloor := min(10*time.Second, h.quotaTTL)
	for _, account := range accounts {
		if account.Disabled || accountID != "" && account.ID != accountID {
			continue
		}
		if account.provider() == providerNewAPI {
			results[account.ID] = &quotaSnapshot{LocalBudgetOnly: true, UnknownBalance: true, Official: upstreamQuota{Active: true, Tier: 3}, Refreshed: now}
			continue
		}
		h.quotaMu.Lock()
		previous := h.quotas[account.ID]
		lastAttempt := h.lastQuotaAttempt[account.ID]
		epoch := h.quotaEpoch
		h.quotaMu.Unlock()
		ttl := h.quotaTTL
		attemptFloor := floor
		if force {
			ttl = floor
		} else if account.provider() == providerPlana && previous != nil && previous.PlanaStale {
			ttl = planaStaleFloor
			attemptFloor = planaStaleFloor
		}
		if previous != nil && now.Sub(previous.Refreshed) < ttl {
			results[account.ID] = cloneQuotaSnapshot(previous)
			continue
		}
		if _, fetching := h.adminQuotaFetching.Load(account.ID); fetching {
			results[account.ID] = cloneQuotaSnapshot(previous)
			continue
		}
		if now.Sub(lastAttempt) < attemptFloor {
			if account.provider() == providerPlana && previous != nil {
				results[account.ID] = cloneQuotaSnapshot(previous)
			}
			continue
		}
		token, tokenErr := h.vault.open(account.TokenCiphertext)
		if tokenErr != nil {
			continue
		}
		h.adminQuotaFetching.Store(account.ID, now)
		h.quotaMu.Lock()
		h.lastQuotaAttempt[account.ID] = now
		h.quotaMu.Unlock()
		refreshes = append(refreshes, &adminQuotaRefresh{account: account, token: token, previous: previous, epoch: epoch, started: now})
	}
	if len(refreshes) == 0 {
		h.projectAdminQuotas(results)
		return results, release, nil
	}
	defer func() {
		for _, refresh := range refreshes {
			h.adminQuotaFetching.CompareAndDelete(refresh.account.ID, refresh.started)
		}
	}()

	var workers sync.WaitGroup
	limit := make(chan struct{}, 4)
	for _, refresh := range refreshes {
		workers.Add(1)
		go func(refresh *adminQuotaRefresh) {
			defer workers.Done()
			select {
			case limit <- struct{}{}:
				defer func() { <-limit }()
			case <-r.Context().Done():
				refresh.err = r.Context().Err()
				return
			}
			if refresh.account.provider() == providerPlana {
				refresh.quota, refresh.err = h.fetchPlanaQuota(r.Context(), refresh.account.Origin, refresh.token)
			} else {
				refresh.quota, refresh.err = h.fetchQuota(r.Context(), refresh.token)
			}
			refresh.refreshed = time.Now()
		}(refresh)
	}
	workers.Wait()
	if err := r.Context().Err(); err != nil {
		return nil, nil, err
	}
	// Cached pointers collected before the fetch may have been replaced meanwhile.
	h.quotaMu.Lock()
	for id, previous := range results {
		latest := h.quotas[id]
		// Cold official accounts may have no snapshot; relay placeholders stay local.
		if previous == nil || !previous.LocalBudgetOnly || latest != nil {
			results[id] = cloneQuotaSnapshot(latest)
		}
	}
	h.quotaMu.Unlock()
	for _, refresh := range refreshes {
		id := refresh.account.ID
		account, ok := h.accounts.find(id)
		if !ok || account.Disabled || account.TokenCiphertext != refresh.account.TokenCiphertext || account.Origin != refresh.account.Origin {
			delete(results, id)
			continue
		}
		h.quotaMu.Lock()
		latest := h.quotas[id]
		epochNow := h.quotaEpoch
		h.quotaMu.Unlock()
		if refresh.epoch != epochNow || latest != refresh.previous {
			// Never undo a reservation or a newer official snapshot with an old read.
			results[id] = cloneQuotaSnapshot(latest)
			continue
		}
		if refresh.err == nil {
			if account.provider() == providerPlana {
				trigger := "poll"
				if force {
					trigger = "manual"
				}
				results[id] = h.publishPlanaQuotaWithTrigger(id, refresh.quota, refresh.refreshed, trigger)
			} else if q, publishErr := h.publishQuota(id, refresh.token, refresh.quota, refresh.refreshed); publishErr == nil {
				results[id] = q
			}
		}
	}
	h.projectAdminQuotas(results)
	return results, release, nil
}

func (h *ManagedHandler) projectAdminQuotas(results map[string]*quotaSnapshot) {
	for id, q := range results {
		account, ok := h.accounts.find(id)
		if !ok || account.Disabled || q == nil {
			delete(results, id)
			continue
		}
		if !q.LocalBudgetOnly && !q.UnknownBalance {
			projected, err := h.predictQuota(id, q, time.Now())
			if err != nil {
				delete(results, id)
				continue
			}
			results[id] = projected
		}
	}
}
