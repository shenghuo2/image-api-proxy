package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ManagedConfig struct {
	AdminKey          string
	AdminOrigin       string
	NovelAIToken      string
	StatePath         string
	QueueSize         int
	QuotaTTL          time.Duration
	ImageUpstream     string
	Transport         http.RoundTripper
	TrustedProxyCIDRs []string
	LoopbackHostOnly  bool
}

type ManagedHandler struct {
	adminHash            [sha256.Size]byte
	adminOrigin          string
	store                *keyStore
	accounts             *accountStore
	vault                keyVault
	settings             *settingsStore
	jobs                 *jobStore
	db                   *stateDB
	archive              *archiveManager
	logs                 *requestLogStore
	trustedProxies       []*net.IPNet
	jobStaging           chan struct{}
	queueMu              sync.Mutex
	quotaMu              sync.Mutex
	queueSize            int
	draining             bool
	waiting              []*ticket
	active               []*ticket
	client               *http.Client
	transport            http.RoundTripper
	imageURL             *url.URL
	image                *httputil.ReverseProxy
	quotaTTL             time.Duration
	quotas               map[string]*quotaSnapshot
	lastQuotaAttempt     map[string]time.Time
	adminQuotaFetching   sync.Map // account ID -> refresh start time; cleanup also runs on cancellation
	quotaEpoch           uint64
	poolCursor           int
	planaPoints          *planaPointsStore
	planaRefreshMu       sync.Mutex
	planaRefreshDebounce time.Duration
	planaRefreshTimers   map[string]*time.Timer
	planaRefreshInFlight map[string]bool
	planaRefreshPending  map[string]bool
	planaRefreshStopped  bool
	bgCtx                context.Context
	bgCancel             context.CancelFunc
}

func (h *ManagedHandler) AdminUIPath() string {
	return h.settings.snapshot().AdminUIPath
}

func NewManaged(cfg ManagedConfig) (*ManagedHandler, error) {
	if len(cfg.AdminKey) < 32 || (cfg.NovelAIToken != "" && len(cfg.NovelAIToken) < 16) {
		return nil, errors.New("admin key must be at least 32 characters and configured NovelAI token at least 16")
	}
	if cfg.AdminOrigin != "" {
		origin, err := url.Parse(cfg.AdminOrigin)
		if err != nil || origin.Host == "" || (origin.Scheme != "http" && origin.Scheme != "https") || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" || origin.User != nil || origin.String() != cfg.AdminOrigin {
			return nil, errors.New("admin origin must be an exact http(s) origin")
		}
	}
	if cfg.QueueSize == 0 {
		cfg.QueueSize = 64
	}
	if cfg.QueueSize < 1 || cfg.QueueSize > 10000 {
		return nil, errors.New("queue size must be between 1 and 10000")
	}
	if cfg.QuotaTTL == 0 {
		cfg.QuotaTTL = 5 * time.Minute
	}
	if cfg.QuotaTTL < time.Second {
		return nil, errors.New("quota TTL must be at least one second")
	}
	if cfg.ImageUpstream == "" {
		cfg.ImageUpstream = "https://image.novelai.net"
	}
	imageURL, err := parseUpstream(cfg.ImageUpstream)
	if err != nil {
		return nil, fmt.Errorf("image upstream: %w", err)
	}
	trusted, err := parseTrustedProxies(cfg.TrustedProxyCIDRs, cfg.LoopbackHostOnly)
	if err != nil {
		return nil, err
	}
	vault := newKeyVault(cfg.AdminKey)
	migrated, err := databaseMigrated(cfg.StatePath)
	if err != nil {
		return nil, err
	}
	var store *keyStore
	var settings *settingsStore
	var accounts *accountStore
	var jobs *jobStore
	if migrated {
		store = &keyStore{path: cfg.StatePath, keys: []clientKey{}}
		settings = &settingsStore{path: cfg.StatePath + ".settings.json"}
		accounts = &accountStore{path: cfg.StatePath + ".accounts.json", accounts: []upstreamAccount{}}
		jobs = &jobStore{dir: cfg.StatePath + ".jobs", jobs: make(map[string]durableJob)}
		if err := os.MkdirAll(jobs.dir, 0700); err != nil {
			return nil, err
		}
	} else {
		store, err = openKeyStore(cfg.StatePath)
		if err != nil {
			return nil, err
		}
		settings, err = openSettingsStore(cfg.StatePath)
		if err != nil {
			return nil, err
		}
		accounts, err = openAccountStore(cfg.StatePath, cfg.NovelAIToken, vault)
		if err != nil {
			return nil, err
		}
		jobs, err = openJobStore(cfg.StatePath + ".jobs")
		if err != nil {
			return nil, err
		}
	}
	db, err := openStateDB(cfg.StatePath, store, accounts, settings, jobs, vault)
	if err != nil {
		return nil, err
	}
	if settings.snapshot().ChargePendingAsSpent {
		if err := settings.setWithAccounting(settings.snapshot(), store); err != nil {
			return nil, fmt.Errorf("commit pending accounting: %w", err)
		}
	}
	archive, err := newArchiveManager(db, cfg.StatePath, settings)
	if err != nil {
		return nil, err
	}
	transport := cfg.Transport
	if transport == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.ResponseHeaderTimeout = 6 * time.Minute
		t.DisableCompression = true
		t.MaxIdleConnsPerHost = 32
		transport = t
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	h := &ManagedHandler{
		adminHash:            sha256.Sum256([]byte(cfg.AdminKey)),
		adminOrigin:          cfg.AdminOrigin,
		store:                store,
		accounts:             accounts,
		vault:                vault,
		settings:             settings,
		jobs:                 jobs,
		db:                   db,
		archive:              archive,
		logs:                 newRequestLogStore(cfg.StatePath, settings),
		trustedProxies:       trusted,
		jobStaging:           make(chan struct{}, 4),
		queueSize:            cfg.QueueSize,
		client:               &http.Client{Transport: transport, Timeout: 25 * time.Second},
		transport:            transport,
		imageURL:             imageURL,
		image:                newReverseProxy(imageURL, "/image", transport),
		quotaTTL:             cfg.QuotaTTL,
		quotas:               make(map[string]*quotaSnapshot),
		lastQuotaAttempt:     make(map[string]time.Time),
		planaPoints:          openPlanaPointsStore(cfg.StatePath),
		planaRefreshDebounce: defaultPlanaRefreshDelay,
		planaRefreshTimers:   make(map[string]*time.Timer),
		planaRefreshInFlight: make(map[string]bool),
		planaRefreshPending:  make(map[string]bool),
		bgCtx:                bgCtx,
		bgCancel:             bgCancel,
	}
	if err := h.restoreJobs(); err != nil {
		return nil, fmt.Errorf("restore jobs: %w", err)
	}
	go h.logs.run()
	return h, nil
}

func (h *ManagedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/healthz" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.RawQuery != "" {
			http.Error(w, "unsupported request target", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, "ok\n")
		}
		return
	}
	if r.URL.EscapedPath() != r.URL.Path || (r.URL.RawQuery != "" && r.URL.Path != "/admin/images" && r.URL.Path != "/admin/images/ips" && r.URL.Path != "/admin/images/overview" && r.URL.Path != "/admin/usage/hours" && r.URL.Path != "/admin/logs" && r.URL.Path != "/admin/plana/points" && !(r.URL.Path == "/admin/keys" && r.Method == http.MethodGet)) {
		http.Error(w, "unsupported request target", http.StatusBadRequest)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/admin/") {
		if h.adminOrigin != "" {
			w.Header().Add("Vary", "Origin")
		}
		if h.adminOrigin != "" && r.Header.Get("Origin") == h.adminOrigin {
			w.Header().Set("Access-Control-Allow-Origin", h.adminOrigin)
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
				w.Header().Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		key, ok := bearerToken(r)
		if !ok || subtle.ConstantTimeCompare(h.adminHash[:], hashKey(key)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.serveAdmin(w, r)
		return
	}
	keyToken, ok := bearerToken(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	key, ok := h.store.find(keyToken)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/jobs/") {
		h.serveJobAPI(w, r, key)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/quota" {
		h.serveClientQuota(w, r, key)
		return
	}
	if r.Method == http.MethodGet && (r.URL.Path == "/user/subscription" || r.URL.Path == "/image/user/subscription") {
		h.serveSubscription(w, r, key)
		return
	}
	if r.URL.Path == "/user/login" || r.URL.Path == "/image/user/login" {
		http.NotFound(w, r)
		return
	}
	var selected *route
	var allowedMethod string
	for i := range routes {
		if routes[i].path == r.URL.Path {
			allowedMethod = routes[i].method
			if routes[i].method == r.Method {
				selected = &routes[i]
			}
			break
		}
	}
	if selected == nil {
		if allowedMethod != "" {
			w.Header().Set("Allow", allowedMethod)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		} else {
			http.NotFound(w, r)
		}
		return
	}
	h.serveJob(w, r, key, selected)
}

type upstreamQuota struct {
	Fixed                int64
	Purchased            int64
	Tier                 int
	Active               bool
	Grace                bool
	Usage                json.RawMessage
	OpusPercent          float64
	OpusPurchasedPercent float64
	OpusKnown            bool
	OpusNegative         bool
	NextPercentSeconds   int64
	Plana                *planaBalance
}

type quotaSnapshot struct {
	Official             upstreamQuota
	LocalBudgetOnly      bool
	PlanaOpus            bool
	PlanaStale           bool
	UnknownBalance       bool
	Fixed                int64
	Purchased            int64
	OpusJobsSinceRefresh int64
	OpusProjected        *float64
	OpusPredicted        bool
	OpusNextPercentAt    time.Time
	Refreshed            time.Time
}

func cloneQuotaSnapshot(q *quotaSnapshot) *quotaSnapshot {
	if q == nil {
		return nil
	}
	cloned := *q
	cloned.Official.Plana = clonePlanaBalance(q.Official.Plana)
	if q.OpusProjected != nil {
		v := *q.OpusProjected
		cloned.OpusProjected = &v
	}
	return &cloned
}

func (q *quotaSnapshot) projectedOpusPercent() float64 {
	if q.Official.Tier != 3 || (!q.Official.Active && !q.Official.Grace) {
		return 0
	}
	if q.OpusProjected != nil {
		return *q.OpusProjected
	}
	return math.Max(0, q.Official.OpusPercent-float64(q.OpusJobsSinceRefresh)*100/opusFullImages)
}

func (h *ManagedHandler) currentQuota(ctx context.Context, accountID string, force bool) (*quotaSnapshot, error) {
	account, ok := h.accounts.find(accountID)
	if !ok || account.Disabled {
		return nil, errors.New("upstream account unavailable")
	}
	token, err := h.vault.open(account.TokenCiphertext)
	if err != nil {
		return nil, err
	}
	if account.provider() == providerNewAPI {
		return &quotaSnapshot{LocalBudgetOnly: true, UnknownBalance: true,
			Official: upstreamQuota{Active: true, Tier: 3}, Refreshed: time.Now()}, nil
	}
	now := time.Now()
	refreshFloor := min(30*time.Second, h.quotaTTL)
	if account.provider() == providerPlana {
		h.quotaMu.Lock()
		cached := h.quotas[accountID]
		attempt := h.lastQuotaAttempt[accountID]
		if cached != nil && now.Sub(cached.Refreshed) < h.quotaTTL && !force {
			res := cloneQuotaSnapshot(cached)
			h.quotaMu.Unlock()
			return res, nil
		}
		if force && cached != nil && now.Sub(cached.Refreshed) < refreshFloor {
			res := cloneQuotaSnapshot(cached)
			h.quotaMu.Unlock()
			return res, nil
		}
		planaFallbackLocked := func() *quotaSnapshot {
			if q := h.quotas[accountID]; q != nil {
				return cloneQuotaSnapshot(q)
			}
			return &quotaSnapshot{LocalBudgetOnly: true, PlanaOpus: true, UnknownBalance: true,
				Official: upstreamQuota{Active: true, Tier: 3}, Refreshed: now}
		}
		_, adminFetching := h.adminQuotaFetching.Load(accountID)
		if !attempt.IsZero() && now.Sub(attempt) < refreshFloor && !adminFetching {
			res := planaFallbackLocked()
			h.quotaMu.Unlock()
			return res, nil
		}
		h.lastQuotaAttempt[accountID] = now
		h.quotaMu.Unlock()

		quota, err := h.fetchPlanaQuota(ctx, account.Origin, token)
		if err != nil {
			slog.Warn("plana upstream quota refresh failed", "account_id", accountID, "error", err)
			h.quotaMu.Lock()
			res := planaFallbackLocked()
			h.quotaMu.Unlock()
			return res, nil
		}
		trigger := "request"
		if force {
			trigger = "manual"
		}
		return h.publishPlanaQuotaWithTrigger(accountID, quota, time.Now(), trigger), nil
	}

	h.quotaMu.Lock()
	cached := h.quotas[accountID]
	attempt := h.lastQuotaAttempt[accountID]
	if cached != nil && now.Sub(cached.Refreshed) < h.quotaTTL && !force {
		h.quotaMu.Unlock()
		return h.predictQuota(accountID, cached, now)
	}
	if force && cached != nil && now.Sub(cached.Refreshed) < refreshFloor {
		res := cloneQuotaSnapshot(cached)
		h.quotaMu.Unlock()
		return res, nil
	}
	_, adminFetching := h.adminQuotaFetching.Load(accountID)
	if !attempt.IsZero() && now.Sub(attempt) < refreshFloor && !adminFetching {
		h.quotaMu.Unlock()
		return nil, errors.New("quota refresh backoff")
	}
	h.lastQuotaAttempt[accountID] = now
	h.quotaMu.Unlock()

	quota, err := h.fetchQuota(ctx, token)
	if err != nil {
		slog.Warn("upstream quota refresh failed", "error", err)
		return nil, err
	}
	return h.publishQuota(accountID, token, quota, time.Now())
}

func (h *ManagedHandler) predictQuota(accountID string, q *quotaSnapshot, now time.Time) (*quotaSnapshot, error) {
	state, err := h.predictOpusAccount(accountID, now)
	if err != nil {
		return nil, err
	}
	h.quotaMu.Lock()
	defer h.quotaMu.Unlock()
	base := h.quotas[accountID]
	if base == nil {
		base = q
	}
	next := cloneQuotaSnapshot(base)
	if state != nil && next != nil {
		projected := float64(state.Projected) * 100 / float64(opusFullUnits)
		next.OpusProjected, next.OpusPredicted, next.OpusNextPercentAt = &projected, state.Predicted, state.NextPercentAt
		if h.quotas[accountID] == base {
			h.quotas[accountID] = next
		}
	}
	return cloneQuotaSnapshot(next), nil
}

func (h *ManagedHandler) publishQuota(accountID, token string, quota upstreamQuota, refreshed time.Time) (*quotaSnapshot, error) {
	state, err := h.syncOpusAccount(accountID, token, quota, refreshed)
	if err != nil {
		return nil, err
	}
	next := &quotaSnapshot{Official: quota, Fixed: quota.Fixed, Purchased: quota.Purchased, Refreshed: refreshed}
	if state != nil {
		projected := float64(state.Projected) * 100 / float64(opusFullUnits)
		next.OpusProjected = &projected
		next.OpusPredicted = state.Predicted
		next.OpusNextPercentAt = state.NextPercentAt
	}
	h.quotaMu.Lock()
	h.quotas[accountID] = next
	h.quotaMu.Unlock()
	return cloneQuotaSnapshot(next), nil
}

func (h *ManagedHandler) accountToken(accountID string) (string, error) {
	account, ok := h.accounts.find(accountID)
	if !ok || account.Disabled {
		return "", errors.New("upstream account unavailable")
	}
	return h.vault.open(account.TokenCiphertext)
}

func (h *ManagedHandler) accountCandidates(k clientKey) []upstreamAccount {
	accounts := h.accounts.snapshot()
	available := make([]upstreamAccount, 0, len(accounts))
	for _, account := range accounts {
		if !account.Disabled && (keyAccountID(k) == poolAccountID || keyAccountID(k) == account.ID) {
			available = append(available, account)
		}
	}
	return available
}

func (h *ManagedHandler) accountCandidatesForJob(k clientKey, path string, cost jobCost) []upstreamAccount {
	accounts := h.accountCandidates(k)
	available := make([]upstreamAccount, 0, len(accounts))
	seen := make(map[string]bool)
	for _, account := range accounts {
		if account.isRelay() {
			supported := account.supports(path, cost.Model)
			// Model switches remain permissions for generation, including image operations.
			if cost.Model != "" && !account.supportsModel(cost.Model) {
				continue
			}
			allowHighStepFallback := account.FallbackHighSteps && k.AllowFallbackHighSteps
			if cost.RequiresOfficial || cost.ImageOperation && !account.RelayImageOperations || !supported || cost.Steps > 28 && allowHighStepFallback {
				// Official high-step fallback requires both account and key authorization.
				if cost.Steps > 28 && !allowHighStepFallback {
					continue
				}
				fallback, ok := h.accounts.find(account.FallbackAccountID)
				if !ok || fallback.Disabled || fallback.provider() != providerNovelAI {
					continue
				}
				account = fallback
			}
		}
		if !seen[account.ID] {
			available = append(available, account)
			seen[account.ID] = true
		}
	}
	return available
}

func (h *ManagedHandler) opusAccountCandidates(k clientKey) []upstreamAccount {
	accounts := h.accounts.snapshot()
	id := keyOpusAccountID(k, accounts)
	var available []upstreamAccount
	for _, account := range accounts {
		if !account.Disabled && account.provider() == providerNovelAI && (id == poolAccountID || id == account.ID) {
			available = append(available, account)
		}
	}
	return available
}

func (h *ManagedHandler) keyCanUseOpus(k clientKey) bool {
	if len(h.opusAccountCandidates(k)) > 0 {
		return true
	}
	id := keyAccountID(k)
	for _, account := range h.accounts.snapshot() {
		if !account.Disabled && account.provider() == providerPlana && (id == poolAccountID || id == account.ID) {
			return true
		}
	}
	return false
}

// Pool views combine projected balances while the job itself uses one account.
func (h *ManagedHandler) quotaForKey(ctx context.Context, k clientKey) (*quotaSnapshot, error) {
	accounts := h.accountCandidates(k)
	if len(accounts) == 0 {
		return nil, errors.New("no enabled upstream account")
	}
	if keyAccountID(k) != poolAccountID {
		q, err := h.currentQuota(ctx, accounts[0].ID, false)
		if err == nil && !q.PlanaOpus && (q.LocalBudgetOnly || q.UnknownBalance) && k.AllowOpus {
			for _, fallback := range h.opusAccountCandidates(k) {
				if official, fallbackErr := h.currentQuota(ctx, fallback.ID, false); fallbackErr == nil {
					combined := *official
					combined.LocalBudgetOnly = true
					combined.PlanaOpus = q.PlanaOpus
					combined.UnknownBalance = q.UnknownBalance
					combined.Official.Plana = clonePlanaBalance(q.Official.Plana)
					return &combined, nil
				}
			}
		}
		return q, err
	}
	combined := &quotaSnapshot{}
	combined.Official.OpusNegative = true
	var firstErr error
	for _, account := range accounts {
		q, err := h.currentQuota(ctx, account.ID, false)
		if err != nil {
			firstErr = err
			continue
		}
		if q.LocalBudgetOnly || q.UnknownBalance {
			combined.LocalBudgetOnly = true
			if q.PlanaOpus {
				combined.PlanaOpus = true
			}
			if q.UnknownBalance {
				combined.UnknownBalance = true
			}
			continue
		}
		combined.Fixed += q.Fixed
		combined.Purchased += q.Purchased
		combined.Official.Fixed += q.Official.Fixed
		combined.Official.Purchased += q.Official.Purchased
		combined.Official.Active = combined.Official.Active || q.Official.Active
		combined.Official.Grace = combined.Official.Grace || q.Official.Grace
		combined.Official.Tier = max(combined.Official.Tier, q.Official.Tier)
		if q.Official.OpusKnown {
			combined.Official.OpusKnown = true
			combined.Official.OpusPercent += q.projectedOpusPercent()
			combined.Official.OpusNegative = combined.Official.OpusNegative && q.Official.OpusNegative
			if len(combined.Official.Usage) == 0 {
				combined.Official.Usage = q.Official.Usage
			}
			if !q.OpusNextPercentAt.IsZero() && (combined.OpusNextPercentAt.IsZero() || q.OpusNextPercentAt.Before(combined.OpusNextPercentAt)) {
				combined.OpusNextPercentAt = q.OpusNextPercentAt
			}
			combined.OpusPredicted = combined.OpusPredicted || q.OpusPredicted
		}
		if combined.Refreshed.IsZero() || q.Refreshed.Before(combined.Refreshed) {
			combined.Refreshed = q.Refreshed
		}
	}
	if combined.Refreshed.IsZero() {
		if combined.LocalBudgetOnly || combined.UnknownBalance {
			combined.Refreshed = time.Now()
			combined.Official.Active = true
			combined.Official.Tier = 3
			return combined, nil
		}
		return nil, firstErr
	}
	combined.Official.OpusPercent = min(100, combined.Official.OpusPercent)
	return combined, nil
}

func (h *ManagedHandler) fetchQuota(ctx context.Context, token string) (upstreamQuota, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.imageURL.String()+"/user/subscription", nil)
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
		return upstreamQuota{}, fmt.Errorf("subscription returned %d", resp.StatusCode)
	}
	var data struct {
		Active bool `json:"active"`
		Grace  bool `json:"isGracePeriod"`
		Tier   int  `json:"tier"`
		Steps  *struct {
			Fixed     *int64 `json:"fixedTrainingStepsLeft"`
			Purchased *int64 `json:"purchasedTrainingSteps"`
		} `json:"trainingStepsLeft"`
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&data); err != nil {
		return upstreamQuota{}, err
	}
	if data.Steps == nil || data.Steps.Fixed == nil || data.Steps.Purchased == nil || *data.Steps.Fixed < 0 || *data.Steps.Purchased < 0 || *data.Steps.Fixed > 1e9 || *data.Steps.Purchased > 1e9 {
		return upstreamQuota{}, errors.New("invalid upstream balance")
	}
	quota := upstreamQuota{Fixed: *data.Steps.Fixed, Purchased: *data.Steps.Purchased,
		Tier: data.Tier, Active: data.Active, Grace: data.Grace, Usage: data.Usage}
	parseUpstreamUsage(data.Usage, &quota)
	return quota, nil
}

func parseUpstreamUsage(raw json.RawMessage, quota *upstreamQuota) {
	if len(raw) == 0 {
		return
	}
	var usage struct {
		Percent          *float64 `json:"percent"`
		Negative         bool     `json:"isNegative"`
		NextPercent      *float64 `json:"timeUntilNextPercent"`
		PurchasedPercent *float64 `json:"purchasedPercent"`
	}
	if json.Unmarshal(raw, &usage) != nil {
		return
	}
	if usage.Percent != nil && !math.IsNaN(*usage.Percent) && !math.IsInf(*usage.Percent, 0) && *usage.Percent >= -100 && *usage.Percent <= 200 {
		pct := *usage.Percent
		neg := usage.Negative
		if pct < 0 {
			pct = 0
			neg = true
		}
		if pct > 100 {
			pct = 100
		}
		quota.OpusPercent = pct
		quota.OpusKnown = true
		quota.OpusNegative = neg
		if usage.NextPercent != nil && !math.IsNaN(*usage.NextPercent) && !math.IsInf(*usage.NextPercent, 0) && *usage.NextPercent > 0 && *usage.NextPercent <= 7*24*3600 {
			quota.NextPercentSeconds = int64(math.Ceil(*usage.NextPercent))
		}
	}
	if usage.PurchasedPercent != nil && !math.IsNaN(*usage.PurchasedPercent) && !math.IsInf(*usage.PurchasedPercent, 0) && *usage.PurchasedPercent >= 0 && *usage.PurchasedPercent <= 1000 {
		quota.OpusPurchasedPercent = *usage.PurchasedPercent
	}
}

func jsonReply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func (h *ManagedHandler) serveClientQuota(w http.ResponseWriter, r *http.Request, key clientKey) {
	raw, _ := bearerToken(r)
	current, ok := h.store.find(raw)
	if !ok || current.ID != key.ID {
		http.Error(w, "key unavailable", http.StatusUnauthorized)
		return
	}
	for _, latest := range h.store.snapshot() {
		if latest.ID == key.ID && latest.Hash == current.Hash && !latest.Revoked {
			view := h.viewKey(latest)
			view.QueueLength = h.queueLength()
			view.KeyQueueLength = h.keyQueueLength(key.ID)
			w.Header().Set("X-Proxy-Allocated-Anlas", strconv.FormatInt(view.AllocatedAnlas, 10))
			w.Header().Set("X-Proxy-Remaining-Anlas", strconv.FormatInt(view.RemainingAnlas, 10))
			opusAllocatedHeader := int64(0)
			if view.AllowOpus {
				opusAllocatedHeader = view.OpusEffectiveLimit
			}
			w.Header().Set("X-Proxy-Opus-Allocated-Images", strconv.FormatInt(opusAllocatedHeader, 10))
			w.Header().Set("X-Proxy-Opus-Remaining-Images", strconv.FormatInt(view.OpusRemaining, 10))
			jsonReply(w, http.StatusOK, view)
			return
		}
	}
	http.Error(w, "key unavailable", http.StatusUnauthorized)
}

func (h *ManagedHandler) proxyAllocationView(k clientKey) map[string]any {
	view := h.viewKey(k)
	return map[string]any{
		"account_id":                  view.AccountID,
		"account_name":                view.AccountName,
		"account_provider":            view.AccountProvider,
		"allow_fixed_anlas":           view.AllowFixed,
		"fixed_anlas_limit":           view.FixedLimit,
		"fixed_anlas_spent":           view.FixedSpent,
		"fixed_anlas_pending":         view.FixedPending,
		"fixed_anlas_remaining":       view.FixedRemaining,
		"allow_purchased_anlas":       view.AllowPurchased,
		"purchased_anlas_limit":       view.PurchasedLimit,
		"purchased_anlas_spent":       view.PurchasedSpent,
		"purchased_anlas_pending":     view.PurchasedPending,
		"purchased_anlas_remaining":   view.PurchasedRemaining,
		"allocated_anlas":             view.AllocatedAnlas,
		"spent_anlas":                 view.SpentAnlas,
		"pending_anlas":               view.PendingAnlas,
		"remaining_anlas":             view.RemainingAnlas,
		"allow_opus":                  view.AllowOpus,
		"opus_limit_mode":             view.OpusLimitMode,
		"opus_effective_limit_images": view.OpusEffectiveLimit,
		"opus_used_images":            view.OpusUsed,
		"opus_pending_images":         view.OpusPending,
		"opus_remaining_images":       view.OpusRemaining,
	}
}

func (h *ManagedHandler) serveSubscription(w http.ResponseWriter, r *http.Request, key clientKey) {
	raw, _ := bearerToken(r)
	current, ok := h.store.find(raw)
	if !ok || current.ID != key.ID {
		http.Error(w, "key unavailable", http.StatusUnauthorized)
		return
	}
	q, err := h.quotaForKey(r.Context(), current)
	if err != nil {
		http.Error(w, "upstream quota unavailable", http.StatusBadGateway)
		return
	}
	for _, latest := range h.store.snapshot() {
		if latest.ID == key.ID && latest.Hash == current.Hash && !latest.Revoked {
			fixed, purchased := min(fixedRemaining(latest), q.Fixed), min(purchasedRemaining(latest), q.Purchased)
			balanceSource := "upstream_projection"
			if q.LocalBudgetOnly || q.UnknownBalance {
				fixed = fixedRemaining(latest)
				if fixed == math.MaxInt64 {
					fixed = 10000
				}
				purchased = purchasedRemaining(latest)
				if purchased == math.MaxInt64 {
					purchased = max(0, 10000-fixed)
				}
				balanceSource = "local_budget_upstream_unknown"
				if q.Official.Plana != nil && q.Official.Plana.Known {
					balanceSource = "local_budget_upstream_plana"
				}
			}
			opusRem := h.opusRemainingForSubscription(latest)
			allocation := h.proxyAllocationView(latest)
			w.Header().Set("X-Proxy-Allocated-Anlas", strconv.FormatInt(allocatedAnlas(latest), 10))
			w.Header().Set("X-Proxy-Remaining-Anlas", strconv.FormatInt(remaining(latest), 10))
			opusAllocatedHeader := int64(0)
			if latest.AllowOpus {
				opusAllocatedHeader = opusEffectiveLimit(latest)
			}
			w.Header().Set("X-Proxy-Opus-Allocated-Images", strconv.FormatInt(opusAllocatedHeader, 10))
			w.Header().Set("X-Proxy-Opus-Remaining-Images", strconv.FormatInt(displayRemaining(opusRem), 10))
			active := q.Official.Active
			grace := q.Official.Grace
			tier := q.Official.Tier
			if q.PlanaOpus {
				if latest.AllowOpus && opusRem != 0 {
					active = true
					grace = false
					tier = 3
				} else if h.keyTargetsPlanaAccount(latest) {
					// A Plana-bound key without remaining Opus quota must not advertise Opus tier.
					active = true
					grace = false
					tier = 0
				}
			}
			jsonReply(w, http.StatusOK, map[string]any{
				"active": active, "isGracePeriod": grace,
				"tier": tier,
				"trainingStepsLeft": map[string]int64{
					"fixedTrainingStepsLeft": fixed,
					"purchasedTrainingSteps": purchased,
				},
				"usage":            projectedUsage(q, opusRem),
				"balance_source":   balanceSource,
				"allocated_anlas":  allocatedAnlas(latest),
				"proxy_allocation": allocation,
			})
			return
		}
	}
	http.Error(w, "key unavailable", http.StatusUnauthorized)
}

func (h *ManagedHandler) queueError(w http.ResponseWriter, err error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	if errors.Is(err, errQueueDraining) {
		http.Error(w, "service restarting", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Retry-After", "2")
	http.Error(w, err.Error(), http.StatusTooManyRequests)
}

func accountIDs(accounts []upstreamAccount) []string {
	ids := make([]string, 0, len(accounts))
	for _, account := range accounts {
		ids = append(ids, account.ID)
	}
	return ids
}

func orderAccountsFirst(accounts []upstreamAccount, firstID string) []upstreamAccount {
	if firstID == "" || len(accounts) <= 1 || accounts[0].ID == firstID {
		return accounts
	}
	for i := 1; i < len(accounts); i++ {
		if accounts[i].ID == firstID {
			ordered := make([]upstreamAccount, 0, len(accounts))
			ordered = append(ordered, accounts[i])
			ordered = append(ordered, accounts[:i]...)
			ordered = append(ordered, accounts[i+1:]...)
			return ordered
		}
	}
	return accounts
}

func (h *ManagedHandler) serveJob(w http.ResponseWriter, r *http.Request, key clientKey, selected *route) {
	w, r, finishLog := h.traceRequest(w, r, key)
	logged := false
	logOnce := func() {
		if !logged {
			logged = true
			finishLog()
		}
	}
	defer logOnce()
	if r.ContentLength > maxBodyBytes {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	current, currentKey, body, cost, accounts, ok := h.prepareJob(w, r, key, selected)
	if !ok {
		return
	}
	activeTicket, release, err := h.enterJob(r.Context(), current.ID, r.Method+" "+r.URL.Path, keyQueueLimit(current), keyConcurrencyLimit(current), accountIDs(accounts))
	if err != nil {
		h.queueError(w, err)
		return
	}
	// Commit log entry before releasing the concurrency slot so barrier waiters observe both log and settlement.
	defer func() {
		logOnce()
		release()
	}()
	h.executePreparedJob(w, r, currentKey, selected, body, cost, activeTicket)
}

func (h *ManagedHandler) executeJob(w http.ResponseWriter, r *http.Request, key clientKey, selected *route) {
	h.executeJobWithTicket(w, r, key, selected, nil)
}

func (h *ManagedHandler) executeJobWithTicket(w http.ResponseWriter, r *http.Request, key clientKey, selected *route, activeTicket *ticket) {
	w, r, finishLog := h.traceRequest(w, r, key)
	defer finishLog()
	_, currentKey, body, cost, _, ok := h.prepareJob(w, r, key, selected)
	if !ok {
		return
	}
	h.executePreparedJob(w, r, currentKey, selected, body, cost, activeTicket)
}

func (h *ManagedHandler) prepareJob(w http.ResponseWriter, r *http.Request, key clientKey, selected *route) (clientKey, clientKey, []byte, jobCost, []upstreamAccount, bool) {
	trace := traceFor(r)
	raw, _ := bearerToken(r)
	currentKey, ok := h.store.find(raw)
	if !ok || currentKey.ID != key.ID {
		http.Error(w, "key unavailable", http.StatusUnauthorized)
		return clientKey{}, clientKey{}, nil, jobCost{}, nil, false
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(5 * time.Minute))
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	_ = controller.SetReadDeadline(time.Time{})
	if err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return clientKey{}, clientKey{}, nil, jobCost{}, nil, false
	}
	if len(body) > int(maxBodyBytes) {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return clientKey{}, clientKey{}, nil, jobCost{}, nil, false
	}
	trace.metadata(body, r.Header.Get("Content-Type"))
	cost, err := estimateJob(selected.path, body, r.Header.Get("Content-Type"))
	if err != nil {
		http.Error(w, "unsupported request parameters: "+err.Error(), http.StatusBadRequest)
		return clientKey{}, clientKey{}, nil, jobCost{}, nil, false
	}
	if trace != nil {
		trace.entry.FormulaAnlas = cost.FormulaAnlas
	}
	if cost.MultiImage && !h.settings.snapshot().AllowMultiImage {
		http.Error(w, "multi-image disabled in settings", http.StatusPaymentRequired)
		return clientKey{}, clientKey{}, nil, jobCost{}, nil, false
	}
	var current clientKey
	found := false
	for _, candidate := range h.store.snapshot() {
		if candidate.ID == key.ID && candidate.Hash == currentKey.Hash && !candidate.Revoked {
			current, found = candidate, true
			break
		}
	}
	if !found || (cost.MultiImage && !current.AllowMultiImage) {
		http.Error(w, "multi-image unavailable for key", http.StatusPaymentRequired)
		return clientKey{}, clientKey{}, nil, jobCost{}, nil, false
	}
	accounts := h.accountCandidatesForJob(current, selected.path, cost)
	if len(accounts) == 0 {
		http.Error(w, "no enabled upstream account supports this route and model", http.StatusServiceUnavailable)
		return clientKey{}, clientKey{}, nil, jobCost{}, nil, false
	}
	return current, currentKey, body, cost, accounts, true
}

func (h *ManagedHandler) executePreparedJob(w http.ResponseWriter, r *http.Request, currentKey clientKey, selected *route, body []byte, cost jobCost, activeTicket *ticket) {
	key := currentKey
	trace := traceFor(r)
	if trace != nil {
		trace.entry.QueueMS = max(0, time.Since(trace.entry.CreatedAt).Milliseconds())
	}
	var current clientKey
	found := false
	for _, candidate := range h.store.snapshot() {
		if candidate.ID == currentKey.ID && candidate.Hash == currentKey.Hash && !candidate.Revoked {
			current, found = candidate, true
			break
		}
	}
	if !found || (cost.MultiImage && (!h.settings.snapshot().AllowMultiImage || !current.AllowMultiImage)) {
		http.Error(w, "multi-image unavailable for key", http.StatusPaymentRequired)
		return
	}
	accounts := orderAccountsFirst(h.accountCandidatesForJob(current, selected.path, cost), h.ticketAccountID(activeTicket))
	if len(accounts) == 0 {
		http.Error(w, "no enabled upstream account supports this route and model", http.StatusServiceUnavailable)
		return
	}
	var q *quotaSnapshot
	var hold reservation
	var selectedAccount upstreamAccount
	var quotaErr, reservationErr error
	for _, account := range accounts {
		if activeTicket != nil && account.ID != h.ticketAccountID(activeTicket) {
			if !h.trySwitchAccount(activeTicket, account.ID) {
				continue
			}
		}
		candidate, err := h.currentQuota(r.Context(), account.ID, false)
		if err != nil {
			quotaErr = err
			continue
		}
		for _, latest := range h.store.snapshot() {
			if latest.ID == current.ID {
				current = latest
				break
			}
		}
		candidateHold, err := chooseReservation(current, cost, candidate)
		if err != nil {
			reservationErr = err
			continue
		}
		if candidateHold.Opus > 0 {
			states := h.store.opusSnapshot()
			state, known := states[account.ID]
			hasExtra := cost.V5 && candidate.Official.OpusPurchasedPercent >= 5
			if opusMode(current) == "percent" && !hasExtra && (!candidate.Official.OpusKnown || !known || h.opusAvailable(current, account.ID) < candidateHold.Opus) {
				reservationErr = errors.New("Opus quota unavailable for key on account")
				continue
			}
			if known && opusMode(current) == "images" && !hasExtra && state.Projected-opusAllocated(h.store.snapshot(), account.ID) < candidateHold.Opus*opusUnit {
				reservationErr = errors.New("unallocated Opus quota unavailable")
				continue
			}
		}
		selectedAccount, q, hold = account, candidate, candidateHold
		break
	}
	if q == nil {
		if quotaErr != nil {
			http.Error(w, "upstream quota unavailable", http.StatusBadGateway)
		} else if reservationErr != nil {
			http.Error(w, reservationErr.Error(), http.StatusPaymentRequired)
		} else {
			http.Error(w, "upstream account unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	token, err := h.accountToken(selectedAccount.ID)
	if err != nil {
		http.Error(w, "upstream account unavailable", http.StatusBadGateway)
		return
	}
	imageProxy := h.image
	upstreamHost := h.imageURL.Host
	var planaRespHeaders *planaBalance
	var planaPointsBefore *float64
	if selectedAccount.isRelay() {
		origin, err := parseUpstream(selectedAccount.Origin)
		if err != nil {
			http.Error(w, "upstream origin unavailable", http.StatusBadGateway)
			return
		}
		imageProxy = newReverseProxy(origin, "/image", h.transport)
		if selectedAccount.provider() == providerPlana {
			planaPointsBefore = h.cachedPlanaPoints(selectedAccount.ID)
			baseModify := imageProxy.ModifyResponse
			accountID := selectedAccount.ID
			imageProxy.ModifyResponse = func(response *http.Response) error {
				hb := parsePlanaHeaders(response.Header)
				planaRespHeaders = clonePlanaBalance(hb)
				trace.planaHeaders(planaPointsBefore, hb)
				h.applyPlanaResponseBalance(accountID, response.Header)
				if response.StatusCode >= 200 && response.StatusCode < 300 {
					h.markPlanaQuotaStale(accountID)
				}
				stripPlanaHeaders(response.Header)
				if baseModify != nil {
					return baseModify(response)
				}
				return nil
			}
		}
		upstreamHost = origin.Host
	}
	trace.selected(selectedAccount, upstreamHost, selectedAccount.provider(), token, hold, cost)
	var projectedOpus *float64
	err = h.store.updateWithOpus(func(keys []clientKey, states map[string]opusAccountState) ([]clientKey, error) {
		for i := range keys {
			if keys[i].ID == key.ID && keys[i].Hash == currentKey.Hash && !keys[i].Revoked && (!cost.MultiImage || (h.settings.snapshot().AllowMultiImage && keys[i].AllowMultiImage)) && fixedRemaining(keys[i]) >= hold.Fixed && purchasedRemaining(keys[i]) >= hold.Purchased && opusRemaining(keys[i]) >= hold.Opus {
				if hold.Opus > 0 {
					hasExtra := cost.V5 && q.Official.OpusPurchasedPercent >= 5
					state, known := states[selectedAccount.ID]
					if opusMode(keys[i]) == "percent" {
						bucket := bucketFor(&keys[i], selectedAccount.ID)
						if !known || !bucket.Seeded || (!hasExtra && bucket.Balance < hold.Opus*opusUnit) {
							return nil, errors.New("Opus quota unavailable for key on account")
						}
						bucket.Balance = max(0, bucket.Balance-hold.Opus*opusUnit)
						bucket.Pending += hold.Opus
						keys[i].OpusBuckets[selectedAccount.ID] = bucket
					} else if known {
						if !hasExtra && state.Projected-opusAllocated(keys, selectedAccount.ID) < hold.Opus*opusUnit {
							return nil, errors.New("unallocated Opus quota unavailable")
						}
						bucket := bucketFor(&keys[i], selectedAccount.ID)
						bucket.Pending += hold.Opus
						keys[i].OpusBuckets[selectedAccount.ID] = bucket
					}
					if known {
						if !hasExtra && state.Projected < hold.Opus*opusUnit {
							return nil, errors.New("upstream Opus quota unavailable")
						}
						state.Projected = max(0, state.Projected-hold.Opus*opusUnit)
						states[selectedAccount.ID] = state
						value := float64(state.Projected) * 100 / float64(opusFullUnits)
						projectedOpus = &value
					}
				}
				keys[i].FixedSpent += hold.Fixed
				keys[i].FixedPending += hold.Fixed
				keys[i].PurchasedSpent += hold.Purchased
				keys[i].PurchasedPending += hold.Purchased
				keys[i].OpusUsed += hold.Opus
				keys[i].OpusPending += hold.Opus
				return keys, nil
			}
		}
		return nil, errors.New("client quota insufficient or key revoked")
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusPaymentRequired)
		return
	}
	h.quotaMu.Lock()
	h.quotaEpoch++ // An admin refresh started before this reservation is now stale.
	if cached := h.quotas[selectedAccount.ID]; cached != nil {
		updated := cloneQuotaSnapshot(cached)
		if !updated.LocalBudgetOnly && !updated.UnknownBalance {
			updated.Fixed -= hold.Fixed
			updated.Purchased -= hold.Purchased
		}
		if projectedOpus != nil {
			v := *projectedOpus
			updated.OpusProjected = &v
		} else if cost.V5 {
			updated.OpusJobsSinceRefresh += hold.Opus
		}
		h.quotas[selectedAccount.ID] = updated
	}
	h.quotaMu.Unlock()
	if trace != nil {
		trace.entry.BillingState = "pending"
	}
	upstreamRequest := r.Clone(r.Context())
	upstreamRequest.Header = r.Header.Clone()
	upstreamRequest.Header.Set("Authorization", "Bearer "+token)
	upstreamRequest.Body = io.NopCloser(bytes.NewReader(body))
	upstreamRequest.ContentLength = int64(len(body))
	tracked := &statusWriter{ResponseWriter: w}
	if strings.HasSuffix(selected.path, "/ai/generate-image-stream") {
		tracked.stream = &streamOutcome{}
	}
	var capture *archiveWriter
	archiveEnabled := (strings.HasSuffix(selected.path, "/ai/generate-image") || strings.HasSuffix(selected.path, "/ai/generate-image-stream")) && h.settings.snapshot().ArchiveEnabled && !current.ArchiveDisabled
	if archiveEnabled {
		capture, err = h.archive.capture(tracked)
		if err != nil {
			h.archive.recordFailure(err)
		}
	}
	if capture != nil {
		defer func() { _ = capture.file.Close(); _ = os.Remove(capture.file.Name()) }()
	}
	var responseWriter http.ResponseWriter = tracked
	if capture != nil {
		responseWriter = capture
	}
	if trace != nil {
		trace.upstream = true
	}
	aborted := serveImageResponse(imageProxy, responseWriter, upstreamRequest)
	if aborted {
		// Settle the reservation before net/http terminates the response.
		defer func() { panic(http.ErrAbortHandler) }()
	}
	complete := !aborted && r.Context().Err() == nil
	generated := tracked.status >= 200 && tracked.status < 300 && cost.Samples > 0 && tracked.bodyBytes > 0 && tracked.generatedImage() && (complete || tracked.stream != nil)
	if capture != nil {
		id, idErr := randomHex(16)
		if idErr != nil {
			h.archive.recordFailure(idErr)
		} else {
			groupID := id
			if durableID, ok := r.Context().Value(archiveJobIDKey{}).(string); ok {
				groupID = durableID
			}
			h.archive.finishCapture(capture, archiveWork{ID: id, GroupID: groupID, KeyID: current.ID, KeyName: current.Name, IP: h.clientIP(r), Route: selected.path, Completed: time.Now()}, tracked.status >= 200 && tracked.status < 300 && (complete || generated))
		}
	}
	streamRejected := tracked.stream != nil && tracked.stream.errorCode >= 400 && tracked.stream.errorCode < 500
	refund := tracked.status >= 400 && tracked.status < 500 || tracked.status >= 200 && tracked.status < 300 && streamRejected
	uncertain := !generated && !refund && (tracked.status < 200 || tracked.status >= 300 || !complete || tracked.stream != nil)
	trace.settlement(tracked, generated, refund, uncertain, h.settings.snapshot().ChargePendingAsSpent, aborted || r.Context().Err() != nil)
	if uncertain {
		charge := h.settings.snapshot().ChargePendingAsSpent
		slog.Warn("generation outcome uncertain", "key_id", key.ID, "route", selected.path, "status", tracked.status, "response_interrupted", aborted, "client_closed", r.Context().Err() != nil, "charge_pending_as_spent", charge)
		if !charge {
			return // Keep the existing reservation pending for manual reconciliation.
		}
	}
	projectedOpus = nil
	err = h.store.updateWithOpus(func(keys []clientKey, states map[string]opusAccountState) ([]clientKey, error) {
		for i := range keys {
			if keys[i].ID == key.ID {
				if hold.Opus > 0 {
					bucket, ok := keys[i].OpusBuckets[selectedAccount.ID]
					if ok {
						bucket.Pending = max(0, bucket.Pending-hold.Opus)
						if refund && opusMode(keys[i]) == "percent" {
							bucket.Balance = min(opusCapacity(keys, keys[i], selectedAccount.ID, h.accounts.snapshot()), bucket.Balance+hold.Opus*opusUnit)
						}
						keys[i].OpusBuckets[selectedAccount.ID] = bucket
					}
					if refund {
						if state, ok := states[selectedAccount.ID]; ok {
							state.Projected = min(opusFullUnits, state.Projected+hold.Opus*opusUnit)
							states[selectedAccount.ID] = state
							value := float64(state.Projected) * 100 / float64(opusFullUnits)
							projectedOpus = &value
						}
					}
				}
				keys[i].FixedPending -= hold.Fixed
				keys[i].PurchasedPending -= hold.Purchased
				keys[i].OpusPending -= hold.Opus
				if refund {
					keys[i].FixedSpent -= hold.Fixed
					keys[i].PurchasedSpent -= hold.Purchased
					keys[i].OpusUsed -= hold.Opus
				}
				if generated {
					keys[i].SuccessfulGenerations++
					keys[i].SuccessfulImages += int64(cost.Samples)
					keys[i].FormulaAnlas += cost.FormulaAnlas
				}
				break
			}
		}
		return keys, nil
	})
	if err == nil && refund {
		h.quotaMu.Lock()
		if cached := h.quotas[selectedAccount.ID]; cached != nil {
			updated := cloneQuotaSnapshot(cached)
			if !updated.LocalBudgetOnly && !updated.UnknownBalance {
				updated.Fixed += hold.Fixed
				updated.Purchased += hold.Purchased
			}
			if projectedOpus != nil {
				v := *projectedOpus
				updated.OpusProjected = &v
			} else if cost.V5 {
				updated.OpusJobsSinceRefresh -= hold.Opus
			}
			h.quotas[selectedAccount.ID] = updated
		}
		h.quotaMu.Unlock()
	}
	if err != nil {
		slog.Error("generation accounting unavailable", "key_id", key.ID, "route", selected.path, "error", err)
		if trace != nil {
			trace.entry.Outcome, trace.entry.BillingState, trace.entry.ErrorSource, trace.entry.Error = "uncertain", "accounting_failed", "accounting", "accounting settlement failed"
		}
	}
	if err == nil && generated {
		if saveErr := h.db.recordGeneration(time.Now(), cost.Samples); saveErr != nil {
			slog.Warn("generation activity unavailable", "error", saveErr)
		}
	}
	if err == nil && !refund && tracked.status >= 200 && tracked.status < 300 && selectedAccount.provider() == providerPlana {
		reqID := ""
		if trace != nil {
			reqID = trace.entry.RequestID
		}
		h.planaPoints.noteGeneration(selectedAccount.ID, int64(cost.Samples), hold.Opus, hold.Fixed+hold.Purchased, cost.FormulaAnlas, current.Name, selected.path, cost.Model, reqID, planaRespHeaders)
		h.schedulePlanaPointsRefresh(selectedAccount.ID)
	}
}

func serveImageResponse(proxy *httputil.ReverseProxy, w http.ResponseWriter, r *http.Request) (aborted bool) {
	defer func() {
		if value := recover(); value != nil {
			if value != http.ErrAbortHandler {
				panic(value)
			}
			aborted = true
		}
	}()
	proxy.ServeHTTP(w, r)
	return false
}

func projectedUsage(q *quotaSnapshot, opusImages int64) json.RawMessage {
	if opusImages == 0 {
		return nil
	}
	if q.PlanaOpus && (len(q.Official.Usage) == 0 || !q.Official.OpusKnown || (!q.Official.Active && !q.Official.Grace) || q.Official.Tier < 3 || q.Official.OpusNegative || q.projectedOpusPercent() < 5) {
		value := float64(100)
		if opusImages > 0 && opusImages != math.MaxInt64 {
			// Keep synthesized Plana V5 usage >= 5% while images remain so clients treat free sizes as 0 Anlas.
			value = max(5, min(value, float64(opusImages)*100/opusFullImages))
		}
		data, err := json.Marshal(map[string]any{
			"percent":    value,
			"isNegative": false,
		})
		if err == nil {
			return data
		}
		return nil
	}
	if len(q.Official.Usage) == 0 {
		return nil
	}
	var usage map[string]json.RawMessage
	if err := json.Unmarshal(q.Official.Usage, &usage); err != nil || !q.Official.OpusKnown {
		return q.Official.Usage
	}
	value := q.projectedOpusPercent()
	if opusImages > 0 {
		value = min(value, float64(opusImages)*100/opusFullImages)
	}
	percent, _ := json.Marshal(value)
	usage["percent"] = percent
	if value == 0 && q.Official.OpusPurchasedPercent <= 0 {
		usage["isNegative"] = json.RawMessage("true")
	}
	if q.OpusPredicted {
		delete(usage, "timeUntilNextPercent")
	} else if !q.OpusNextPercentAt.IsZero() {
		remaining := max(0, int64(math.Ceil(time.Until(q.OpusNextPercentAt).Seconds())))
		countdown, _ := json.Marshal(remaining)
		usage["timeUntilNextPercent"] = countdown
	}
	data, err := json.Marshal(usage)
	if err != nil {
		return q.Official.Usage
	}
	return data
}

func hexHash(raw string) string {
	hash := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(hash[:])
}
