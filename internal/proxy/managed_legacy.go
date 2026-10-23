package proxy

import (
	"errors"
	"math"
)

// Compatibility for persisted ledgers and the original admin API lives here.
// These are data migrations, not feature flags. Keep them until old state and
// clients are explicitly unsupported.
func normalizeLegacyKey(key *clientKey) {
	if key.PolicyVersion != 0 {
		return
	}
	key.PolicyVersion = 1
	key.AllowFixed = true
	key.FixedLimit, key.FixedSpent, key.FixedPending = key.Allocated, key.Spent, key.Pending
	key.Allocated, key.Spent, key.Pending = 0, 0, 0
}

func normalizeLegacyPolicy(input keyPolicyInput) (keyPolicyInput, error) {
	if input.Allocation == nil {
		return input, nil
	}
	if input.FixedLimit != nil {
		return input, errors.New("allocation_anlas and fixed_anlas_limit are mutually exclusive")
	}
	input.FixedLimit = input.Allocation
	input.Allocation = nil
	if input.AllowFixed == nil {
		enabled := true
		input.AllowFixed = &enabled
	}
	return input, nil
}

// A v1 percentage limit was a lifetime allowance. Seed its remaining budget
// once; an old pool must wait until all account snapshots are known so the
// same remaining budget cannot be independently credited to every account.
func seedLegacyOpusBucket(keys []clientKey, index int, accountID string, balance, available int64, accountCount int) bool {
	key := &keys[index]
	if key.PolicyVersion >= 2 {
		return false
	}
	if accountCount > 1 && keyAccountID(*key) == poolAccountID {
		return true
	}
	bucket := bucketFor(key, accountID)
	if bucket.Seeded {
		return true
	}
	remaining := max(0, opusEffectiveLimit(*key)-key.OpusUsed) * opusUnit
	bucket.Balance = min(balance, remaining, max(0, available-opusAllocated(keys, accountID)))
	bucket.Seeded = true
	key.OpusBuckets[accountID] = bucket
	key.PolicyVersion = 2
	return true
}

func migrateLegacyOpusPool(keys []clientKey, states map[string]opusAccountState, accounts []upstreamAccount, count int) {
	if count <= 1 {
		return
	}
	for _, account := range accounts {
		if !account.Disabled && account.provider() == providerNovelAI && states[account.ID].ConfirmedAt.IsZero() {
			return
		}
	}
	for index := range keys {
		key := &keys[index]
		if key.PolicyVersion >= 2 || keyAccountID(*key) != poolAccountID || !key.AllowOpus || opusMode(*key) != "percent" {
			continue
		}
		weights := make(map[string]int64)
		var totalWeight int64
		for _, account := range accounts {
			if account.Disabled || account.provider() != providerNovelAI {
				continue
			}
			state := states[account.ID]
			weight := min(opusCapacity(keys, *key, account.ID, accounts), int64(math.Floor(float64(state.Projected)*opusShare(keys, *key, account.ID, accounts)+0.0001)))
			weights[account.ID] = weight
			totalWeight += weight
		}
		if totalWeight == 0 {
			continue
		}
		budget := min(max(0, opusEffectiveLimit(*key)-key.OpusUsed)*opusUnit, totalWeight)
		remaining := budget
		for _, account := range accounts {
			if account.Disabled || account.provider() != providerNovelAI {
				continue
			}
			allocation := budget * weights[account.ID] / totalWeight
			if allocation > remaining {
				allocation = remaining
			}
			allocation = min(allocation, max(0, states[account.ID].Projected-opusAllocated(keys, account.ID)))
			bucket := bucketFor(key, account.ID)
			bucket.Balance = allocation
			bucket.Seeded = true
			key.OpusBuckets[account.ID] = bucket
			remaining -= allocation
		}
		key.PolicyVersion = 2
	}
}
