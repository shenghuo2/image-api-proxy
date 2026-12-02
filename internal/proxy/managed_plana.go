package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type planaBalance struct {
	Known                  bool     `json:"known"`
	Points                 *float64 `json:"points,omitempty"`
	PointsFromSubscription bool     `json:"-"`
	WalletYuan             *float64 `json:"wallet_yuan,omitempty"`
	WalletFen              *int64   `json:"wallet_fen,omitempty"`
	LastPriceYuan          *float64 `json:"last_price_yuan,omitempty"`
	Source                 string   `json:"source,omitempty"`
}

func clonePlanaBalance(b *planaBalance) *planaBalance {
	if b == nil {
		return nil
	}
	copyVal := *b
	if b.Points != nil {
		v := *b.Points
		copyVal.Points = &v
	}
	if b.WalletYuan != nil {
		v := *b.WalletYuan
		copyVal.WalletYuan = &v
	}
	if b.WalletFen != nil {
		v := *b.WalletFen
		copyVal.WalletFen = &v
	}
	if b.LastPriceYuan != nil {
		v := *b.LastPriceYuan
		copyVal.LastPriceYuan = &v
	}
	return &copyVal
}

func trimFoldPrefix(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

func trimFoldSuffix(s, suffix string) (string, bool) {
	if len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix) {
		return s[:len(s)-len(suffix)], true
	}
	return s, false
}

func parseFiniteHeaderFloat(headers http.Header, name string) (float64, bool) {
	raw := strings.TrimSpace(headers.Get(name))
	if raw == "" {
		return 0, false
	}
	cleaned := strings.ReplaceAll(raw, ",", "")
	sign := ""
	if strings.HasPrefix(cleaned, "-") || strings.HasPrefix(cleaned, "+") {
		sign = cleaned[:1]
		cleaned = strings.TrimSpace(cleaned[1:])
	}
	for {
		trimmed := cleaned
		for _, prefix := range []string{"¥", "￥", "$", "CNY", "RMB"} {
			if next, ok := trimFoldPrefix(trimmed, prefix); ok {
				trimmed = strings.TrimSpace(next)
			}
		}
		if trimmed == cleaned {
			break
		}
		cleaned = trimmed
	}
	if sign == "" && (strings.HasPrefix(cleaned, "-") || strings.HasPrefix(cleaned, "+")) {
		sign = cleaned[:1]
		cleaned = strings.TrimSpace(cleaned[1:])
	}
	for {
		trimmed := cleaned
		for _, suffix := range []string{"元", "点", "points", "pts", "CNY", "RMB"} {
			if next, ok := trimFoldSuffix(trimmed, suffix); ok {
				trimmed = strings.TrimSpace(next)
			}
		}
		if trimmed == cleaned {
			break
		}
		cleaned = trimmed
	}
	if cleaned == "" {
		return 0, false
	}
	if sign == "-" {
		cleaned = "-" + cleaned
	}
	value, err := strconv.ParseFloat(cleaned, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

func truncatePlanaHeaderValue(raw string, limit int) string {
	raw = strings.TrimSpace(raw)
	if limit <= 0 || len(raw) <= limit {
		return raw
	}
	return raw[:limit] + "..."
}

func parsePlanaHeaders(headers http.Header) *planaBalance {
	bal := &planaBalance{}
	hasAny := false
	if raw := strings.TrimSpace(headers.Get("X-Plana-Points")); raw != "" {
		if points, ok := parseFiniteHeaderFloat(headers, "X-Plana-Points"); ok {
			bal.Points = &points
			hasAny = true
		} else {
			slog.Warn("plana response header unparseable", "header", "X-Plana-Points", "value", truncatePlanaHeaderValue(raw, 64))
		}
	}
	if raw := strings.TrimSpace(headers.Get("X-Plana-Balance")); raw != "" {
		if balance, ok := parseFiniteHeaderFloat(headers, "X-Plana-Balance"); ok {
			bal.WalletYuan = &balance
			fen := int64(math.Round(balance * 100))
			bal.WalletFen = &fen
			hasAny = true
		} else {
			slog.Warn("plana response header unparseable", "header", "X-Plana-Balance", "value", truncatePlanaHeaderValue(raw, 64))
		}
	}
	if raw := strings.TrimSpace(headers.Get("X-Plana-Price")); raw != "" {
		if price, ok := parseFiniteHeaderFloat(headers, "X-Plana-Price"); ok {
			bal.LastPriceYuan = &price
			hasAny = true
		} else {
			slog.Warn("plana response header unparseable", "header", "X-Plana-Price", "value", truncatePlanaHeaderValue(raw, 64))
		}
	}
	if !hasAny {
		return nil
	}
	bal.Known = bal.Points != nil || bal.WalletYuan != nil
	bal.Source = "response_headers"
	return bal
}

func stripPlanaHeaders(header http.Header) {
	header.Del("X-Plana-Price")
	header.Del("X-Plana-Balance")
	header.Del("X-Plana-Points")
}

func parsePlanaSubscriptionBody(body []byte, headerBal *planaBalance) (upstreamQuota, *planaBalance, error) {
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(body, &rawMap); err != nil {
		if headerBal != nil && headerBal.Known {
			return upstreamQuota{Active: true, Tier: 3, Plana: clonePlanaBalance(headerBal)}, clonePlanaBalance(headerBal), nil
		}
		return upstreamQuota{}, nil, err
	}
	var data struct {
		Active *bool `json:"active"`
		Grace  bool  `json:"isGracePeriod"`
		Tier   *int  `json:"tier"`
		Steps  *struct {
			Fixed     *int64 `json:"fixedTrainingStepsLeft"`
			Purchased *int64 `json:"purchasedTrainingSteps"`
		} `json:"trainingStepsLeft"`
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(body, &data); err != nil {
		return upstreamQuota{}, nil, err
	}
	active := true
	if data.Active != nil {
		active = *data.Active
	}
	tier := 3
	if data.Tier != nil {
		tier = *data.Tier
	}
	quota := upstreamQuota{
		Tier:   tier,
		Active: active,
		Grace:  data.Grace,
		Usage:  data.Usage,
	}
	if data.Steps != nil && data.Steps.Fixed != nil && data.Steps.Purchased != nil &&
		*data.Steps.Fixed >= 0 && *data.Steps.Purchased >= 0 && *data.Steps.Fixed <= 1e9 && *data.Steps.Purchased <= 1e9 {
		quota.Fixed = *data.Steps.Fixed
		quota.Purchased = *data.Steps.Purchased
	}
	parseUpstreamUsage(data.Usage, &quota)

	bal := clonePlanaBalance(headerBal)
	if bal == nil {
		bal = &planaBalance{}
	}
	if bal.Points != nil && *bal.Points < 0 {
		bal.Points = nil
	}
	if bal.Points == nil {
		if points, ok := extractPlanaPoints(rawMap, data.Steps != nil && data.Steps.Fixed != nil && data.Steps.Purchased != nil, quota.Fixed+quota.Purchased); ok {
			bal.Points = &points
			bal.PointsFromSubscription = true
		}
	}
	if bal.WalletYuan == nil || bal.WalletFen == nil {
		if yuan, fen, ok := extractPlanaWallet(rawMap); ok {
			bal.WalletYuan = &yuan
			bal.WalletFen = &fen
		}
	}
	bal.Known = bal.Points != nil || bal.WalletYuan != nil
	if bal.Known && bal.Source == "" {
		bal.Source = "subscription"
	}
	quota.Plana = bal
	return quota, bal, nil
}

func extractPlanaPoints(rawMap map[string]json.RawMessage, hasSteps bool, stepsTotal int64) (float64, bool) {
	if raw, ok := rawMap["points"]; ok && len(raw) > 0 {
		var num float64
		if json.Unmarshal(raw, &num) == nil && !math.IsNaN(num) && !math.IsInf(num, 0) {
			return num, true
		}
		var obj struct {
			Balance       *float64 `json:"balance"`
			BalanceTenths *float64 `json:"balance_tenths"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			if obj.Balance != nil && !math.IsNaN(*obj.Balance) && !math.IsInf(*obj.Balance, 0) {
				return *obj.Balance, true
			}
			if obj.BalanceTenths != nil && !math.IsNaN(*obj.BalanceTenths) && !math.IsInf(*obj.BalanceTenths, 0) {
				return *obj.BalanceTenths / 10.0, true
			}
		}
	}
	if raw, ok := rawMap["points_tenths"]; ok && len(raw) > 0 {
		var tenths float64
		if json.Unmarshal(raw, &tenths) == nil && !math.IsNaN(tenths) && !math.IsInf(tenths, 0) {
			return tenths / 10.0, true
		}
	}
	if hasSteps {
		return float64(stepsTotal), true
	}
	return 0, false
}

func extractPlanaWallet(rawMap map[string]json.RawMessage) (float64, int64, bool) {
	for _, field := range []string{"balance_fen", "wallet_balance_fen"} {
		if raw, ok := rawMap[field]; ok && len(raw) > 0 {
			var fen int64
			if json.Unmarshal(raw, &fen) == nil {
				return float64(fen) / 100.0, fen, true
			}
		}
	}
	for _, field := range []string{"balance", "wallet_balance"} {
		if raw, ok := rawMap[field]; ok && len(raw) > 0 {
			var yuan float64
			if json.Unmarshal(raw, &yuan) == nil && !math.IsNaN(yuan) && !math.IsInf(yuan, 0) {
				return yuan, int64(math.Round(yuan * 100)), true
			}
		}
	}
	if raw, ok := rawMap["wallet"]; ok && len(raw) > 0 {
		var w struct {
			BalanceFen *int64   `json:"balance_fen"`
			Balance    *float64 `json:"balance"`
		}
		if json.Unmarshal(raw, &w) == nil {
			if w.BalanceFen != nil {
				return float64(*w.BalanceFen) / 100.0, *w.BalanceFen, true
			}
			if w.Balance != nil && !math.IsNaN(*w.Balance) && !math.IsInf(*w.Balance, 0) {
				return *w.Balance, int64(math.Round(*w.Balance * 100)), true
			}
		}
	}
	return 0, 0, false
}

func (h *ManagedHandler) fetchPlanaQuota(ctx context.Context, origin, token string) (upstreamQuota, error) {
	target, err := parseUpstream(origin)
	if err != nil {
		return upstreamQuota{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, h.client.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String()+"/user/subscription", nil)
	if err != nil {
		return upstreamQuota{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := h.client.Do(req)
	if err != nil {
		return upstreamQuota{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return upstreamQuota{}, fmt.Errorf("plana subscription returned %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return upstreamQuota{}, err
	}
	headerBal := parsePlanaHeaders(resp.Header)
	quota, bal, err := parsePlanaSubscriptionBody(body, headerBal)
	if err != nil {
		return upstreamQuota{}, err
	}
	if bal == nil || !bal.Known {
		if len(quota.Usage) == 0 && quota.Fixed == 0 && quota.Purchased == 0 {
			return upstreamQuota{}, errors.New("plana subscription did not report points or wallet balance")
		}
	}
	return quota, nil
}

func (h *ManagedHandler) publishPlanaQuota(accountID string, quota upstreamQuota, refreshed time.Time) *quotaSnapshot {
	return h.publishPlanaQuotaWithTrigger(accountID, quota, refreshed, "poll")
}

func (h *ManagedHandler) publishPlanaQuotaWithTrigger(accountID string, quota upstreamQuota, refreshed time.Time, trigger string) *quotaSnapshot {
	h.quotaMu.Lock()
	if prev := h.quotas[accountID]; prev != nil && prev.Official.Plana != nil {
		if quota.Plana == nil {
			quota.Plana = &planaBalance{}
		}
		if quota.Plana.Points == nil && prev.Official.Plana.Points != nil {
			v := *prev.Official.Plana.Points
			quota.Plana.Points = &v
			quota.Plana.PointsFromSubscription = prev.Official.Plana.PointsFromSubscription
		}
		if quota.Plana.WalletYuan == nil && prev.Official.Plana.WalletYuan != nil {
			v := *prev.Official.Plana.WalletYuan
			quota.Plana.WalletYuan = &v
		}
		if quota.Plana.WalletFen == nil && prev.Official.Plana.WalletFen != nil {
			v := *prev.Official.Plana.WalletFen
			quota.Plana.WalletFen = &v
		}
		if quota.Plana.LastPriceYuan == nil && prev.Official.Plana.LastPriceYuan != nil {
			v := *prev.Official.Plana.LastPriceYuan
			quota.Plana.LastPriceYuan = &v
		}
		quota.Plana.Known = quota.Plana.Points != nil || quota.Plana.WalletYuan != nil
		if quota.Plana.Source == "" && prev.Official.Plana.Source != "" {
			quota.Plana.Source = prev.Official.Plana.Source
		}
	}
	known := quota.Plana != nil && quota.Plana.Known
	snapshot := &quotaSnapshot{
		Official:        quota,
		LocalBudgetOnly: true,
		PlanaOpus:       true,
		PlanaStale:      false,
		UnknownBalance:  !known,
		Refreshed:       refreshed,
	}
	h.quotas[accountID] = snapshot
	res := cloneQuotaSnapshot(snapshot)
	bal := clonePlanaBalance(snapshot.Official.Plana)
	h.quotaMu.Unlock()

	if h.planaPoints != nil {
		accountName := accountID
		if account, ok := h.accounts.find(accountID); ok && account.Name != "" {
			accountName = account.Name
		}
		h.planaPoints.recordSnapshot(accountID, accountName, trigger, bal, refreshed)
	}
	return res
}

func (h *ManagedHandler) markPlanaQuotaStale(accountID string) {
	h.quotaMu.Lock()
	defer h.quotaMu.Unlock()
	if prev := h.quotas[accountID]; prev != nil {
		next := cloneQuotaSnapshot(prev)
		next.PlanaStale = true
		h.quotas[accountID] = next
	}
}

func (h *ManagedHandler) applyPlanaResponseBalance(accountID string, headers http.Header) {
	hb := parsePlanaHeaders(headers)
	if hb == nil {
		return
	}
	h.quotaMu.Lock()
	defer h.quotaMu.Unlock()
	prev := h.quotas[accountID]
	var snapshot *quotaSnapshot
	if prev == nil {
		snapshot = &quotaSnapshot{
			LocalBudgetOnly: true,
			PlanaOpus:       true,
			UnknownBalance:  true,
			Official:        upstreamQuota{Active: true, Tier: 3},
		}
	} else {
		snapshot = cloneQuotaSnapshot(prev)
	}
	bal := clonePlanaBalance(snapshot.Official.Plana)
	if bal == nil {
		bal = &planaBalance{}
	}
	// Ignore negative X-Plana-Points headers (e.g. per-request deltas or sentinels)
	// and preserve authoritative /user/subscription points so background refresh updates them.
	if hb.Points != nil && *hb.Points >= 0 && !bal.PointsFromSubscription {
		v := *hb.Points
		bal.Points = &v
	}
	if hb.WalletYuan != nil {
		v := *hb.WalletYuan
		bal.WalletYuan = &v
	}
	if hb.WalletFen != nil {
		v := *hb.WalletFen
		bal.WalletFen = &v
	}
	if hb.LastPriceYuan != nil {
		v := *hb.LastPriceYuan
		bal.LastPriceYuan = &v
	}
	bal.Known = bal.Points != nil || bal.WalletYuan != nil
	if bal.Known {
		bal.Source = "response_headers"
	}
	snapshot.Official.Plana = bal
	snapshot.LocalBudgetOnly = true
	snapshot.PlanaOpus = true
	snapshot.UnknownBalance = !bal.Known
	if snapshot.Refreshed.IsZero() {
		snapshot.Refreshed = time.Now()
	}
	snapshot.PlanaStale = true
	h.quotas[accountID] = snapshot
	h.quotaEpoch++
}
