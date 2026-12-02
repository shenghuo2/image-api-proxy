package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxPlanaHistoryRecords     = 5000
	compactPlanaHistoryTrigger = 6000
	defaultPlanaRefreshDelay   = 2 * time.Second
)

type planaPointsRecord struct {
	ID               string    `json:"id"`
	RecordedAt       time.Time `json:"recorded_at"`
	AccountID        string    `json:"account_id"`
	AccountName      string    `json:"account_name"`
	Trigger          string    `json:"trigger"`
	PointsBefore     *float64  `json:"points_before,omitempty"`
	PointsAfter      float64   `json:"points_after"`
	PointsDelta      float64   `json:"points_delta"`
	WalletBefore     *float64  `json:"wallet_before,omitempty"`
	WalletAfter      *float64  `json:"wallet_after,omitempty"`
	WalletDelta      *float64  `json:"wallet_delta,omitempty"`
	GenerationsSince int64     `json:"generations_since"`
	ImagesSince      int64     `json:"images_since"`
	OpusSince        int64     `json:"opus_since"`
	AnlasSince       int64     `json:"anlas_since"`
	FormulaSince     int64     `json:"formula_since"`
	LastKeyName      string    `json:"last_key_name,omitempty"`
	LastRoute        string    `json:"last_route,omitempty"`
	LastModel        string    `json:"last_model,omitempty"`
	LastRequestID    string    `json:"last_request_id,omitempty"`
	LastHeaderPoints *float64  `json:"last_header_points,omitempty"`
	LastPriceYuan    *float64  `json:"last_price_yuan,omitempty"`
}

type planaPointsSummary struct {
	TotalRecords             int        `json:"total_records"`
	IncreaseCount            int        `json:"increase_count"`
	DecreaseCount            int        `json:"decrease_count"`
	UnchangedCount           int        `json:"unchanged_count"`
	BaselineCount            int        `json:"baseline_count"`
	TotalIncreasePoints      float64    `json:"total_increase_points"`
	TotalDecreasePoints      float64    `json:"total_decrease_points"`
	NetDeltaPoints           float64    `json:"net_delta_points"`
	AvgIncreasePoints        float64    `json:"avg_increase_points"`
	MinIncreasePoints        *float64   `json:"min_increase_points,omitempty"`
	MaxIncreasePoints        *float64   `json:"max_increase_points,omitempty"`
	AvgDecreasePoints        float64    `json:"avg_decrease_points"`
	TotalGenerationsObserved int64      `json:"total_generations_observed"`
	TotalImagesObserved      int64      `json:"total_images_observed"`
	TotalOpusObserved        int64      `json:"total_opus_observed"`
	TotalAnlasObserved       int64      `json:"total_anlas_observed"`
	TotalWalletDeltaYuan     float64    `json:"total_wallet_delta_yuan"`
	IdleIncreaseCount        int        `json:"idle_increase_count"`
	IdleIncreasePoints       float64    `json:"idle_increase_points"`
	LatestPoints             *float64   `json:"latest_points,omitempty"`
	LatestRecordedAt         *time.Time `json:"latest_recorded_at,omitempty"`
}

type planaPointsHistoryResponse struct {
	Summary planaPointsSummary  `json:"summary"`
	Items   []planaPointsRecord `json:"items"`
}

type planaPointsFilter struct {
	AccountID string
	Direction string
	From      time.Time
	To        time.Time
	Limit     int
}

type planaPendingActivity struct {
	generations  int64
	images       int64
	opus         int64
	anlas        int64
	formula      int64
	keyName      string
	route        string
	model        string
	requestID    string
	headerPoints *float64
	priceYuan    *float64
	walletYuan   *float64
}

type planaLastSnapshot struct {
	points     float64
	walletYuan *float64
}

type planaPointsStore struct {
	mu      sync.Mutex
	path    string
	records []planaPointsRecord
	last    map[string]planaLastSnapshot
	pending map[string]*planaPendingActivity
}

func roundPoints(v float64) float64 {
	return math.Round(v*1000) / 1000
}

func roundYuan(v float64) float64 {
	return math.Round(v*100) / 100
}

func cloneFloatPtr(src *float64) *float64 {
	if src == nil {
		return nil
	}
	v := *src
	return &v
}

func openPlanaPointsStore(statePath string) *planaPointsStore {
	s := &planaPointsStore{
		path:    statePath + ".plana-points.jsonl",
		last:    make(map[string]planaLastSnapshot),
		pending: make(map[string]*planaPendingActivity),
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return s
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec planaPointsRecord
		if json.Unmarshal([]byte(line), &rec) != nil || rec.AccountID == "" {
			continue
		}
		s.records = append(s.records, rec)
		wallet := rec.WalletAfter
		if prev, ok := s.last[rec.AccountID]; ok && wallet == nil {
			wallet = prev.walletYuan
		}
		s.last[rec.AccountID] = planaLastSnapshot{
			points:     rec.PointsAfter,
			walletYuan: cloneFloatPtr(wallet),
		}
	}
	if len(s.records) > maxPlanaHistoryRecords {
		s.records = append([]planaPointsRecord(nil), s.records[len(s.records)-maxPlanaHistoryRecords:]...)
	}
	return s
}

func (s *planaPointsStore) noteGeneration(accountID string, images, opus, anlas, formula int64, keyName, route, model, requestID string, hb *planaBalance) {
	if s == nil || accountID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	act := s.pending[accountID]
	if act == nil {
		act = &planaPendingActivity{}
		s.pending[accountID] = act
	}
	act.generations++
	act.images += max(0, images)
	act.opus += max(0, opus)
	act.anlas += max(0, anlas)
	act.formula += max(0, formula)
	if keyName != "" {
		act.keyName = keyName
	}
	if route != "" {
		act.route = route
	}
	if model != "" {
		act.model = model
	}
	if requestID != "" {
		act.requestID = requestID
	}
	if hb != nil {
		if hb.Points != nil {
			v := roundPoints(*hb.Points)
			act.headerPoints = &v
		}
		if hb.LastPriceYuan != nil {
			v := roundYuan(*hb.LastPriceYuan)
			act.priceYuan = &v
		}
		if hb.WalletYuan != nil {
			v := roundYuan(*hb.WalletYuan)
			act.walletYuan = &v
		}
	}
}

func (s *planaPointsStore) recordSnapshot(accountID, accountName, trigger string, bal *planaBalance, at time.Time) {
	if s == nil || accountID == "" || bal == nil || bal.Points == nil || !bal.PointsFromSubscription {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	ptsAfter := roundPoints(*bal.Points)

	s.mu.Lock()
	defer s.mu.Unlock()

	act := s.pending[accountID]
	var walletAfter *float64
	if bal.WalletYuan != nil {
		v := roundYuan(*bal.WalletYuan)
		walletAfter = &v
	} else if act != nil && act.walletYuan != nil {
		v := *act.walletYuan
		walletAfter = &v
	}

	prev, hasPrev := s.last[accountID]
	if !hasPrev {
		rec := s.buildRecordLocked(accountID, accountName, "baseline", at, nil, ptsAfter, 0, nil, walletAfter, nil, act)
		s.appendRecordLocked(rec)
		s.last[accountID] = planaLastSnapshot{points: ptsAfter, walletYuan: cloneFloatPtr(walletAfter)}
		delete(s.pending, accountID)
		return
	}

	ptsBeforeVal := prev.points
	ptsBefore := &ptsBeforeVal
	ptsDelta := roundPoints(ptsAfter - ptsBeforeVal)

	var walletBefore, walletDelta *float64
	if prev.walletYuan != nil {
		wb := *prev.walletYuan
		walletBefore = &wb
		if walletAfter != nil {
			wd := roundYuan(*walletAfter - wb)
			walletDelta = &wd
		}
	}

	hasGenerations := act != nil && act.generations > 0
	hasWalletDelta := walletDelta != nil && *walletDelta != 0
	if ptsDelta == 0 && !hasWalletDelta && !hasGenerations {
		// Preserve newly observed wallet balance if none existed previously.
		if prev.walletYuan == nil && walletAfter != nil {
			s.last[accountID] = planaLastSnapshot{points: ptsAfter, walletYuan: cloneFloatPtr(walletAfter)}
		}
		return
	}

	rec := s.buildRecordLocked(accountID, accountName, trigger, at, ptsBefore, ptsAfter, ptsDelta, walletBefore, walletAfter, walletDelta, act)
	s.appendRecordLocked(rec)

	nextWallet := cloneFloatPtr(walletAfter)
	if nextWallet == nil {
		nextWallet = cloneFloatPtr(prev.walletYuan)
	}
	s.last[accountID] = planaLastSnapshot{points: ptsAfter, walletYuan: nextWallet}
	delete(s.pending, accountID)
}

func (s *planaPointsStore) buildRecordLocked(
	accountID, accountName, trigger string,
	at time.Time,
	ptsBefore *float64,
	ptsAfter, ptsDelta float64,
	walletBefore, walletAfter, walletDelta *float64,
	act *planaPendingActivity,
) planaPointsRecord {
	suffix, _ := randomHex(6)
	if trigger == "" {
		trigger = "poll"
	}
	rec := planaPointsRecord{
		ID:           at.UTC().Format("20060102-150405.000000000-") + suffix,
		RecordedAt:   at.UTC(),
		AccountID:    accountID,
		AccountName:  accountName,
		Trigger:      trigger,
		PointsBefore: ptsBefore,
		PointsAfter:  ptsAfter,
		PointsDelta:  ptsDelta,
		WalletBefore: walletBefore,
		WalletAfter:  walletAfter,
		WalletDelta:  walletDelta,
	}
	if act != nil {
		rec.GenerationsSince = act.generations
		rec.ImagesSince = act.images
		rec.OpusSince = act.opus
		rec.AnlasSince = act.anlas
		rec.FormulaSince = act.formula
		rec.LastKeyName = act.keyName
		rec.LastRoute = act.route
		rec.LastModel = act.model
		rec.LastRequestID = act.requestID
		rec.LastHeaderPoints = cloneFloatPtr(act.headerPoints)
		rec.LastPriceYuan = cloneFloatPtr(act.priceYuan)
	}
	return rec
}

func (s *planaPointsStore) appendRecordLocked(rec planaPointsRecord) {
	s.records = append(s.records, rec)
	if s.path == "" {
		return
	}
	if len(s.records) > compactPlanaHistoryTrigger {
		s.records = append([]planaPointsRecord(nil), s.records[len(s.records)-maxPlanaHistoryRecords:]...)
		if err := s.rewriteFileLocked(); err != nil {
			slog.Warn("plana points history compaction failed", "error", err)
		}
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		slog.Warn("plana points history dir unavailable", "error", err)
		return
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(line, '\n')
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		slog.Warn("plana points history append failed", "error", err)
		return
	}
	_ = f.Chmod(0600)
	_, writeErr := f.Write(line)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		slog.Warn("plana points history write failed", "error", errors.Join(writeErr, closeErr))
	}
}

func (s *planaPointsStore) rewriteFileLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".plana-points-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	for _, rec := range s.records {
		line, err := json.Marshal(rec)
		if err != nil {
			_ = tmp.Close()
			return err
		}
		if _, err := tmp.Write(append(line, '\n')); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (s *planaPointsStore) query(filter planaPointsFilter) planaPointsHistoryResponse {
	if s == nil {
		return planaPointsHistoryResponse{Items: []planaPointsRecord{}}
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	} else if limit > 2000 {
		limit = 2000
	}

	s.mu.Lock()
	snapshot := append([]planaPointsRecord(nil), s.records...)
	s.mu.Unlock()

	var summary planaPointsSummary
	matched := make([]planaPointsRecord, 0, min(limit, len(snapshot)))
	var totalWalletDelta float64
	for i := len(snapshot) - 1; i >= 0; i-- {
		rec := snapshot[i]
		if filter.AccountID != "" && rec.AccountID != filter.AccountID {
			continue
		}
		if !filter.From.IsZero() && rec.RecordedAt.Before(filter.From) {
			continue
		}
		if !filter.To.IsZero() && !rec.RecordedAt.Before(filter.To) {
			continue
		}
		switch filter.Direction {
		case "", "all":
		case "increase":
			if rec.PointsBefore == nil || rec.PointsDelta <= 0 {
				continue
			}
		case "decrease":
			if rec.PointsBefore == nil || rec.PointsDelta >= 0 {
				continue
			}
		case "changed":
			if rec.PointsBefore == nil || rec.PointsDelta == 0 {
				continue
			}
		}

		summary.TotalRecords++
		if summary.LatestRecordedAt == nil {
			at := rec.RecordedAt
			pts := rec.PointsAfter
			summary.LatestRecordedAt = &at
			summary.LatestPoints = &pts
		}
		if rec.PointsBefore == nil {
			summary.BaselineCount++
		} else if rec.PointsDelta > 0 {
			summary.IncreaseCount++
			summary.TotalIncreasePoints += rec.PointsDelta
			if summary.MinIncreasePoints == nil || rec.PointsDelta < *summary.MinIncreasePoints {
				v := rec.PointsDelta
				summary.MinIncreasePoints = &v
			}
			if summary.MaxIncreasePoints == nil || rec.PointsDelta > *summary.MaxIncreasePoints {
				v := rec.PointsDelta
				summary.MaxIncreasePoints = &v
			}
			if rec.GenerationsSince == 0 {
				summary.IdleIncreaseCount++
				summary.IdleIncreasePoints += rec.PointsDelta
			}
		} else if rec.PointsDelta < 0 {
			summary.DecreaseCount++
			summary.TotalDecreasePoints += -rec.PointsDelta
		} else {
			summary.UnchangedCount++
		}
		summary.NetDeltaPoints += rec.PointsDelta
		summary.TotalGenerationsObserved += rec.GenerationsSince
		summary.TotalImagesObserved += rec.ImagesSince
		summary.TotalOpusObserved += rec.OpusSince
		summary.TotalAnlasObserved += rec.AnlasSince
		if rec.WalletDelta != nil {
			totalWalletDelta += *rec.WalletDelta
		}

		if len(matched) < limit {
			matched = append(matched, rec)
		}
	}
	summary.TotalIncreasePoints = roundPoints(summary.TotalIncreasePoints)
	summary.TotalDecreasePoints = roundPoints(summary.TotalDecreasePoints)
	summary.NetDeltaPoints = roundPoints(summary.NetDeltaPoints)
	summary.IdleIncreasePoints = roundPoints(summary.IdleIncreasePoints)
	summary.TotalWalletDeltaYuan = roundYuan(totalWalletDelta)
	if summary.IncreaseCount > 0 {
		summary.AvgIncreasePoints = roundPoints(summary.TotalIncreasePoints / float64(summary.IncreaseCount))
	}
	if summary.DecreaseCount > 0 {
		summary.AvgDecreasePoints = roundPoints(summary.TotalDecreasePoints / float64(summary.DecreaseCount))
	}
	return planaPointsHistoryResponse{
		Summary: summary,
		Items:   matched,
	}
}

func (s *planaPointsStore) clear() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = nil
	s.last = make(map[string]planaLastSnapshot)
	s.pending = make(map[string]*planaPendingActivity)
	if s.path == "" {
		return nil
	}
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (h *ManagedHandler) cachedPlanaPoints(accountID string) *float64 {
	if h == nil || accountID == "" {
		return nil
	}
	h.quotaMu.Lock()
	defer h.quotaMu.Unlock()
	q := h.quotas[accountID]
	if q != nil && q.Official.Plana != nil && q.Official.Plana.Points != nil && q.Official.Plana.PointsFromSubscription {
		return cloneFloatPtr(q.Official.Plana.Points)
	}
	return nil
}

func (h *ManagedHandler) schedulePlanaPointsRefresh(accountID string) {
	if h == nil || accountID == "" {
		return
	}
	h.planaRefreshMu.Lock()
	defer h.planaRefreshMu.Unlock()
	if h.planaRefreshStopped {
		return
	}
	if h.planaRefreshInFlight[accountID] {
		h.planaRefreshPending[accountID] = true
		return
	}
	if _, scheduled := h.planaRefreshTimers[accountID]; scheduled {
		return
	}
	delay := h.planaRefreshDebounce
	if delay <= 0 {
		delay = defaultPlanaRefreshDelay
	}
	h.planaRefreshTimers[accountID] = time.AfterFunc(delay, func() {
		h.runPlanaBackgroundRefresh(accountID)
	})
}

func (h *ManagedHandler) runPlanaBackgroundRefresh(accountID string) {
	h.planaRefreshMu.Lock()
	delete(h.planaRefreshTimers, accountID)
	if h.planaRefreshStopped {
		h.planaRefreshMu.Unlock()
		return
	}
	h.planaRefreshInFlight[accountID] = true
	baseCtx := h.bgCtx
	h.planaRefreshMu.Unlock()

	defer func() {
		h.planaRefreshMu.Lock()
		delete(h.planaRefreshInFlight, accountID)
		reschedule := !h.planaRefreshStopped && h.planaRefreshPending[accountID]
		delete(h.planaRefreshPending, accountID)
		if reschedule {
			if _, scheduled := h.planaRefreshTimers[accountID]; !scheduled {
				delay := h.planaRefreshDebounce
				if delay <= 0 {
					delay = defaultPlanaRefreshDelay
				}
				h.planaRefreshTimers[accountID] = time.AfterFunc(delay, func() {
					h.runPlanaBackgroundRefresh(accountID)
				})
			}
		}
		h.planaRefreshMu.Unlock()
	}()

	account, ok := h.accounts.find(accountID)
	if !ok || account.Disabled || account.provider() != providerPlana {
		return
	}
	token, err := h.vault.open(account.TokenCiphertext)
	if err != nil {
		return
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
	defer cancel()

	h.quotaMu.Lock()
	h.lastQuotaAttempt[accountID] = time.Now()
	h.quotaMu.Unlock()

	quota, err := h.fetchPlanaQuota(ctx, account.Origin, token)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("plana post-generation quota refresh failed", "account_id", accountID, "error", err)
		}
		return
	}
	_ = h.publishPlanaQuotaWithTrigger(accountID, quota, time.Now(), "post_generation")
}

func (h *ManagedHandler) stopPlanaRefresh() {
	if h == nil {
		return
	}
	h.planaRefreshMu.Lock()
	h.planaRefreshStopped = true
	for id, timer := range h.planaRefreshTimers {
		timer.Stop()
		delete(h.planaRefreshTimers, id)
	}
	for id := range h.planaRefreshPending {
		delete(h.planaRefreshPending, id)
	}
	cancel := h.bgCancel
	h.planaRefreshMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (h *ManagedHandler) serveAdminPlanaPoints(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	for field, values := range query {
		if len(values) != 1 {
			http.Error(w, "invalid plana points query", http.StatusBadRequest)
			return
		}
		switch field {
		case "account_id", "direction", "from", "to", "limit":
		default:
			http.Error(w, "invalid plana points query", http.StatusBadRequest)
			return
		}
	}
	filter := planaPointsFilter{
		AccountID: query.Get("account_id"),
		Direction: query.Get("direction"),
		Limit:     200,
	}
	switch filter.Direction {
	case "", "all", "increase", "decrease", "changed":
	default:
		http.Error(w, "invalid direction filter", http.StatusBadRequest)
		return
	}
	if rawLimit := query.Get("limit"); rawLimit != "" {
		limit, err := strconv.Atoi(rawLimit)
		if err != nil || limit < 1 || limit > 2000 {
			http.Error(w, "invalid limit", http.StatusBadRequest)
			return
		}
		filter.Limit = limit
	}
	if rawFrom := query.Get("from"); rawFrom != "" {
		from, err := time.Parse(time.RFC3339Nano, rawFrom)
		if err != nil {
			http.Error(w, "invalid from timestamp", http.StatusBadRequest)
			return
		}
		filter.From = from
	}
	if rawTo := query.Get("to"); rawTo != "" {
		to, err := time.Parse(time.RFC3339Nano, rawTo)
		if err != nil {
			http.Error(w, "invalid to timestamp", http.StatusBadRequest)
			return
		}
		filter.To = to
	}
	jsonReply(w, http.StatusOK, h.planaPoints.query(filter))
}
