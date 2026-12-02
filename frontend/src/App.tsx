import { useCallback, useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { Button } from '@astryxdesign/core/Button'
import {
  AlertCircle, ArrowRight, BarChart3, Check, Clock3, Copy, CreditCard,
  Eye, EyeOff, FileText, Images, Info, KeyRound, LayoutDashboard, Link2, ListOrdered,
  LockKeyhole, LogOut, Pencil, Plus, RefreshCw, RotateCw, Search, Settings,
  ShieldAlert, ShieldCheck, SlidersHorizontal, Trash2, Users, X, Zap,
} from 'lucide-react'
import { api, apiAddress, ApiError, type Account, type AccountInput, type AccountQuota, type AdminQuota, type AdminSettings, type ArchiveStats, type ClientKey, type KeyPolicy } from './api'
import { QueuePage } from './QueuePage'
import { ArchivePage } from './ArchivePage'
import { LogsPage } from './LogsPage'
import { UsageHeatmap } from './UsageHeatmap'
import { PlanaPointsPanel } from './PlanaPointsPanel'
import { NumberInput } from './NumberInput'
import { useAutoRefresh } from './useAutoRefresh'
import { DataState, type ResourceState } from './DataState'
import { routeHref, useRoute, viewLabels, type UpdateParams, type View } from './navigation'

type DialogState =
  | { type: 'create' }
  | { type: 'edit'; key: ClientKey }
  | { type: 'reconcile'; key: ClientKey }
  | { type: 'revoke'; key: ClientKey }
  | { type: 'rotate'; key: ClientKey }
  | { type: 'reveal'; key: string; name: string }
  | { type: 'account-create' }
  | { type: 'account-edit'; account: Account }
  | { type: 'account-delete'; account: Account }
  | { type: 'charge-pending' }
  | null

type DataResource = 'keys' | 'quota' | 'settings' | 'accounts' | 'archive'
const dataResources: DataResource[] = ['keys', 'quota', 'settings', 'accounts', 'archive']
const emptyDataStates = () => Object.fromEntries(dataResources.map((name) => [name, { ready: false, loading: false, error: null }])) as Record<DataResource, ResourceState>
const zeroRequests = () => ({ keys: 0, quota: 0, settings: 0, accounts: 0, archive: 0 })

function shouldRedirectAdminPath(currentPath: string) {
  return new URL(apiAddress, window.location.href).origin === window.location.origin && window.location.pathname.replace(/\/$/, '') === currentPath
}

const sessionKey = 'novelai-proxy-admin-key'
const number = new Intl.NumberFormat('zh-CN')
const fmt = (value: number) => number.format(Math.max(0, value))
const fmtLimit = (value: number) => value === -1 ? '不限' : fmt(value)
const fmtPoints = (value: number) => {
  const rounded = Math.round(value * 10) / 10
  return number.format(rounded)
}
const fmtYuanFen = (fen: number) => {
  const abs = (Math.abs(fen) / 100).toFixed(2)
  return fen < 0 ? `-¥${abs}` : `¥${abs}`
}
const isRelayProvider = (provider?: Account['provider'] | string) => provider === 'new_api' || provider === 'plana'
const opusLimit = (key: ClientKey) => key.opus_limit_mode === 'percent' ? `${fmt(key.opus_effective_limit_images)} 次容量` : fmtLimit(key.opus_limit_images)
const opusShown = (key: ClientKey) => key.opus_limit_mode === 'percent' ? key.opus_remaining_images : key.opus_used_images
const committedAnlas = (key: ClientKey) => Math.max(0, key.spent_anlas - key.pending_anlas)
const newAPIModelOptions = [
  ['nai-diffusion-4-5-full', '4.5 Full'],
  ['nai-diffusion-4-5-curated', '4.5 Curated'],
  ['nai-diffusion-5-full', '5 Full'],
  ['nai-diffusion-5-curated', '5 Curated'],
] as const
const modelLabel = (model: string) => newAPIModelOptions.find(([id]) => id === model)?.[1] ?? model
const committedOpus = (key: ClientKey) => Math.max(0, key.opus_used_images - key.opus_pending_images)
const clampPercent = (used: number, limit: number) => limit > 0 ? Math.min(100, Math.max(0, used / limit * 100)) : 0

function describeError(error: unknown) {
  return error instanceof Error ? error.message : '操作失败，请重试。'
}

function IconAction({ label, icon, onClick, danger = false, disabled = false }: { label: string; icon: ReactNode; onClick: () => void; danger?: boolean; disabled?: boolean }) {
  return <button type="button" className={`icon-action ${danger ? 'danger' : ''}`} title={label} aria-label={label} onClick={onClick} disabled={disabled}>{icon}</button>
}

function Brand() {
  return <div className="brand"><span className="brand-mark"><img src={`${import.meta.env.BASE_URL}favicon.svg`} alt="" /></span><span className="brand-text">NovelAI <strong>Proxy</strong><small>ADMIN CONSOLE</small></span></div>
}

function Modal({ title, subtitle, children, onClose, width = 'normal' }: { title: string; subtitle?: string; children: ReactNode; onClose: () => void; width?: 'normal' | 'wide' }) {
  const ref = useRef<HTMLDialogElement>(null)
  const titleID = useId()
  useEffect(() => {
    const node = ref.current
    const previous = document.activeElement instanceof HTMLElement ? document.activeElement : null
    node?.showModal()
    return () => {
      node?.close()
      if (previous?.isConnected && !previous.hasAttribute('disabled')) previous.focus({ preventScroll: true })
      else document.getElementById('main-content')?.focus({ preventScroll: true })
    }
  }, [])
  return <dialog ref={ref} aria-labelledby={titleID} className={`modal modal-${width}`} onCancel={(event) => { event.preventDefault(); onClose() }} onClick={(event) => { if (event.target === event.currentTarget) onClose() }}>
    <div className="modal-head">
      <div className="modal-title-wrap">
        <h2 id={titleID}>{title}</h2>
        {subtitle && <small>{subtitle}</small>}
      </div>
      <IconAction label="关闭" icon={<X size={18} />} onClick={onClose} />
    </div>
    {children}
  </dialog>
}

function Login({ onConnect, busy, error }: { onConnect: (key: string) => Promise<void>; busy: boolean; error: string | null }) {
  const [value, setValue] = useState('')
  const [showKey, setShowKey] = useState(false)
  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (value.trim()) void onConnect(value.trim())
  }
  return <div className="login-screen">
    <div className="login-top"><Brand /><span className="login-security"><ShieldCheck size={15} /> 管理端</span></div>
    <main className="login-main">
      <div className="login-card">
        <div className="login-icon"><LockKeyhole size={24} /></div>
        <h1>连接管理面板</h1>
        <p className="login-subtitle">输入服务端配置的管理员密钥以管理账号、额度与分发密钥</p>
        <form onSubmit={submit} className="login-form">
          <label htmlFor="admin-key">管理员密钥</label>
          <div className="password-field">
            <input id="admin-key" type={showKey ? 'text' : 'password'} value={value} onChange={(event) => setValue(event.target.value)} placeholder="输入 PROXY_ADMIN_KEY" autoComplete="off" autoFocus required />
            <button type="button" className="password-toggle" aria-label={showKey ? '隐藏密钥' : '显示密钥'} title={showKey ? '隐藏密钥' : '显示密钥'} onClick={() => setShowKey((current) => !current)}>
              {showKey ? <EyeOff size={16} /> : <Eye size={16} />}
            </button>
          </div>
          {error && <div className="form-error" role="alert">{error}</div>}
          <Button label="进入控制台" variant="primary" type="submit" width="100%" isLoading={busy} endContent={<ArrowRight size={16} />} />
        </form>
        <div className="login-endpoint"><span>API 端点</span><code>{apiAddress}</code></div>
      </div>
    </main>
    <div className="login-bottom">NovelAI Proxy Admin Console</div>
  </div>
}

function Sidebar({ view, quota, accounts, pendingKeysCount, showArchive, onLogout }: { view: View; quota: AdminQuota | null; accounts: Account[]; pendingKeysCount: number; showArchive: boolean; onLogout: () => void }) {
  const groups: { label: string; items: { id: View; label: string; icon: ReactNode; badge?: number; badgeTone?: 'info' | 'warn' }[] }[] = [
    {
      label: '监控',
      items: [
        { id: 'overview', label: '概览', icon: <LayoutDashboard size={17} /> },
        { id: 'queue', label: '任务队列', icon: <ListOrdered size={17} />, badge: quota?.queue_length ?? 0, badgeTone: 'info' },
      ],
    },
    {
      label: '资源',
      items: [
        { id: 'accounts', label: '账号管理', icon: <Users size={17} /> },
        { id: 'keys', label: '密钥管理', icon: <KeyRound size={17} />, badge: pendingKeysCount, badgeTone: 'warn' },
      ],
    },
    {
      label: '分析',
      items: [
        { id: 'usage', label: '用量统计', icon: <BarChart3 size={17} /> },
        ...(showArchive ? [{ id: 'archive' as View, label: '生成图库', icon: <Images size={17} /> }] : []),
        { id: 'logs', label: '请求日志', icon: <FileText size={17} /> },
      ],
    },
    {
      label: '系统',
      items: [
        { id: 'settings', label: '配置', icon: <Settings size={17} /> },
      ],
    },
  ]

  const enabledCount = accounts.filter((account) => account.enabled).length
  const hasErrors = (quota?.account_errors?.length ?? 0) > 0
  const accountSummary = accounts.length > 0
    ? `${enabledCount} / ${accounts.length} 个账号启用`
    : quota ? `${quota.account_quotas?.length ?? 0} 个服务账号` : '服务账户'

  return <aside className="sidebar">
    <Brand />
    <div className="side-groups">
      {groups.map((group) => (
        <div className="side-group" key={group.label}>
          <div className="side-label">{group.label}</div>
          <nav aria-label={group.label} className="side-nav">
            {group.items.map((item) => (
              <a
                href={routeHref(item.id)}
                key={item.id}
                className={view === item.id ? 'active' : ''}
                aria-current={view === item.id ? 'page' : undefined}
                title={item.label}
                aria-label={item.label}
              >
                {item.icon}
                <span className="nav-text">{item.label}</span>
                {(item.badge ?? 0) > 0 && <span className={`nav-badge ${item.badgeTone ?? 'info'}`}>{item.badge}</span>}
              </a>
            ))}
          </nav>
        </div>
      ))}
    </div>
    <div className="side-spacer" />
    <div className="side-account">
      <span className={`status-dot ${hasErrors ? 'warn' : ''}`} />
      <span>{accountSummary}</span>
    </div>
    <button type="button" className="logout" onClick={onLogout}><LogOut size={16} /> 退出管理</button>
  </aside>
}

function Metric({ icon, label, value, detail, tone }: { icon: ReactNode; label: string; value: string; detail: ReactNode; tone: string }) {
  return <div className="metric"><div className="metric-top"><span className={`metric-icon ${tone}`}>{icon}</span><span className="metric-label">{label}</span></div><strong>{value}</strong><span className="metric-detail">{detail}</span></div>
}

function QuotaBand({ quota, error, onRefresh, refreshing }: { quota: AdminQuota | null; error: string | null; onRefresh: () => void; refreshing: boolean }) {
  const known = (quota?.known_account_count ?? 0) > 0
  const hasPlana = (quota?.plana_account_count ?? 0) > 0
  const planaKnown = (quota?.plana_known_account_count ?? 0) > 0
  const planaWalletKnown = (quota?.plana_wallet_known_account_count ?? 0) > 0
  const planaOwing = planaWalletKnown && (quota?.plana_wallet_fen_total ?? 0) < 0
  const rows = [
    { label: '订阅点数', projected: quota?.projected_fixed_anlas ?? 0, allocated: quota?.allocated_fixed_anlas ?? 0, available: quota?.unallocated_fixed_anlas ?? 0, unlimited: quota?.unlimited_fixed_keys ?? 0, tone: 'blue' },
    { label: '付费购入点数', projected: quota?.projected_purchased_anlas ?? 0, allocated: quota?.allocated_purchased_anlas ?? 0, available: quota?.unallocated_purchased_anlas ?? 0, unlimited: quota?.unlimited_purchased_keys ?? 0, tone: 'orange' },
  ]
  return <section className="page-section quota-section">
    <div className="section-heading"><div><span className="eyebrow">UPSTREAM QUOTA</span><h2>官方与中转额度</h2></div><Button label="刷新上游额度" variant="secondary" size="sm" icon={<RefreshCw size={15} />} onClick={onRefresh} isLoading={refreshing} /></div>
    {error && <div className="inline-alert error" role="alert"><span className="alert-body"><AlertCircle size={15} /><span>{error}</span></span></div>}
    {!quota && !error && <p className="muted-status" role="status">正在读取上游额度…</p>}
    {quota && (quota.account_errors?.length ?? 0) > 0 && <div className="inline-alert error" role="alert"><span className="alert-body"><AlertCircle size={15} /><span>{quota.account_errors?.map((item) => item.name).join('、')} 的上游额度暂不可用</span></span></div>}
    {quota && quota.unknown_balance_account_count > 0 && <div className="inline-alert info"><span className="alert-body"><Info size={15} /><span>{quota.unknown_balance_account_count} 个中转站账号的实际余额不可查询；上方官方汇总仅统计官方账号。</span></span></div>}

    <div className="quota-group-label">官方账号汇总</div>
    <div className="quota-grid">
      {rows.map((row) => <div className="quota-column" key={row.label}>
        <div className="quota-name"><span className={`legend-dot ${row.tone}`} />{row.label}</div>
        <strong>{known ? fmt(row.projected) : '—'}</strong>
        <span className="quota-caption">{known ? '预计可用' : '余额未知'}</span>
        <div className="quota-track"><span className={row.tone} style={{ width: `${known ? clampPercent(row.allocated, row.projected) : 0}%` }} /></div>
        {row.unlimited > 0 && known && <div className="quota-caption subtle">{fmt(row.unlimited)} 把不限额度密钥共享余额</div>}
        <div className="quota-spacer" />
        <div className="quota-meta"><span>有限分配 <b>{known ? fmt(row.allocated) : '—'}</b></span><span>未预留 <b>{known ? fmt(row.available) : '—'}</b></span></div>
      </div>)}
      <div className="quota-column opus-column">
        <div className="quota-name"><span className="legend-dot purple" />Opus 配额</div>
        <strong>{known ? quota!.known_account_count > 1 ? `${quota!.known_account_count} 个账号` : `${Math.max(0, quota!.projected_opus_percent).toFixed(1)}%` : '—'}</strong>
        <span className="quota-caption">{known ? ((quota?.upstream_opus_purchased_percent ?? 0) > 0 ? `预计剩余 · 含 +${fmtPoints(quota!.upstream_opus_purchased_percent!)}% 加购` : '预计剩余') : '余额未知'}</span>
        <div className="opus-meter"><span style={{ width: `${known ? Math.min(100, Math.max(0, quota!.projected_opus_percent)) : 0}%` }} /></div>
        <div className="quota-spacer" />
        <div className="quota-meta"><span>{known ? `Tier ${quota!.tier}` : '无官方账号'}</span><span>{known ? quota!.active ? '订阅有效' : quota!.isGracePeriod ? '宽限期' : '订阅未激活' : '—'}</span></div>
      </div>
    </div>

    {hasPlana && <>
      <div className="quota-group-label plana">Plana 中转汇总</div>
      <div className="quota-grid plana-quota-grid">
        <div className="quota-column">
          <div className="quota-name"><span className="legend-dot green" />Plana 上游点数</div>
          <strong>{planaKnown ? fmtPoints(quota?.plana_points_total ?? 0) : '—'}</strong>
          <span className="quota-caption">已同步 {fmt(quota?.plana_known_account_count ?? 0)} / {fmt(quota?.plana_account_count ?? 0)} 个 Plana 账号</span>
          <div className="quota-spacer" />
          <div className="quota-meta"><span>仅用于展示</span><span>本地预算独立计费</span></div>
        </div>
        <div className="quota-column">
          <div className="quota-name"><span className="legend-dot orange" />Plana 钱包余额</div>
          <strong className={planaOwing ? 'owing' : undefined}>{planaWalletKnown ? fmtYuanFen(quota?.plana_wallet_fen_total ?? 0) : '—'}</strong>
          <span className="quota-caption">{!planaWalletKnown ? '待生图响应头同步（/user/subscription 仅返回点数）' : planaOwing ? '当前钱包欠费 · 按中转规则扣费' : '上游钱包余额，不阻断本地分配'}</span>
          <div className="quota-spacer" />
          <div className="quota-meta"><span>其它中转分配 <b>{fmt(quota?.relay_allocated_anlas ?? 0)}</b></span><span>全局已分配 <b>{fmt(quota?.total_allocated_anlas ?? 0)}</b></span></div>
        </div>
        <div className="quota-column opus-column">
          <div className="quota-name"><span className="legend-dot blue" />Plana 本地分配（对标点数 / Opus）</div>
          <strong>{fmt(quota?.plana_allocated_anlas ?? 0)} <small>点</small></strong>
          <span className="quota-caption">Opus 已分配 {fmt(quota?.plana_allocated_opus_images ?? 0)} 张{(quota?.plana_unlimited_opus_keys ?? 0) > 0 ? ` + ${fmt(quota!.plana_unlimited_opus_keys!)} 把不限` : ''}</span>
          <div className="quota-spacer" />
          <div className="quota-meta"><span>账号池未归属 <b>{fmt((quota?.unattributed_pool_fixed_anlas ?? 0) + (quota?.unattributed_pool_purchased_anlas ?? 0))}</b></span><span>官方分配 <b>{fmt(quota?.allocated_remaining_anlas ?? 0)}</b></span></div>
        </div>
      </div>
    </>}
  </section>
}

function KeyIdentity({ item }: { item: ClientKey }) {
  const accountLabel = item.account_name ?? (item.account_id === 'pool' ? '账号池' : item.account_id === 'default' ? '默认账号' : item.account_id)
  return <div className="key-identity"><span className={`key-avatar ${item.revoked ? 'muted' : ''}`}>{item.name.slice(0, 1).toUpperCase()}</span><span className="key-ident-text"><strong>{item.name}</strong><small>{item.id} · {accountLabel}{item.opus_share_warning ? ' · 比例超额，已按比例调整' : ''}</small></span></div>
}

function UsageBars({ keys, metric = 'formula', limit = 6 }: { keys: ClientKey[]; metric?: 'formula' | 'generations' | 'anlas' | 'fixed' | 'purchased' | 'opus'; limit?: number }) {
  const getValue = (key: ClientKey) => metric === 'fixed'
    ? Math.max(0, key.fixed_anlas_spent - key.fixed_anlas_pending)
    : metric === 'purchased'
      ? Math.max(0, key.purchased_anlas_spent - key.purchased_anlas_pending)
      : metric === 'opus' ? committedOpus(key) : metric === 'generations' ? key.successful_generations : metric === 'formula' ? key.formula_anlas : committedAnlas(key)
  const ordered = [...keys].sort((a, b) => getValue(b) - getValue(a)).slice(0, limit)
  const maximum = Math.max(1, ...ordered.map(getValue))
  const total = Math.max(1, ordered.reduce((sum, key) => sum + getValue(key), 0))
  if (!ordered.length) return <div className="surface-card empty-state">暂无密钥用量</div>
  return <div className="surface-card card-pad">
    <div className="usage-bars">
      {ordered.map((key, index) => {
        const val = getValue(key)
        const share = ((val / total) * 100).toFixed(1)
        return <div className="usage-bar-row" key={key.id}>
          <div className="usage-bar-identity">
            <span className={`rank-badge ${index < 3 ? 'top' : ''}`}>{index + 1}</span>
            <div className="usage-bar-name"><span>{key.name}</span><small>{key.revoked ? `${key.id} · 已撤销` : key.id}</small></div>
          </div>
          <div className="usage-bar-track"><span className={`usage-fill ${metric}`} style={{ width: `${val / maximum * 100}%` }} /></div>
          <div className="usage-bar-value"><strong>{fmt(val)}</strong><small>{share}%</small></div>
        </div>
      })}
    </div>
  </div>
}

function Overview({ keysState, onRetryKeys, keys, quota, quotaError, onRefreshQuota, refreshingQuota, setView, onCreate }: { keysState: ResourceState; onRetryKeys: () => void; keys: ClientKey[]; quota: AdminQuota | null; quotaError: string | null; onRefreshQuota: () => void; refreshingQuota: boolean; setView: (view: View) => void; onCreate: () => void }) {
  const active = keys.filter((key) => !key.revoked).length
  const totalFormula = keys.reduce((sum, key) => sum + key.formula_anlas, 0)
  const totalGenerations = keys.reduce((sum, key) => sum + key.successful_generations, 0)
  const pending = keys.reduce((sum, key) => sum + key.pending_anlas + key.opus_pending_images, 0)
  return <>
    <div className="page-intro"><div><span className="eyebrow">DASHBOARD</span><h1>概览</h1><p>服务账户与分发密钥</p></div><Button label="签发密钥" variant="primary" icon={<Plus size={17} />} onClick={onCreate} /></div>
    <DataState state={keysState} label="密钥统计" onRetry={onRetryKeys}><div className="metric-grid">
      <Metric icon={<KeyRound size={18} />} label="有效密钥" value={fmt(active)} detail={`共 ${fmt(keys.length)} 把`} tone="blue" />
      <Metric icon={<Images size={18} />} label="成功生成" value={fmt(totalGenerations)} detail="所有密钥累计请求" tone="purple" />
      <Metric icon={<CreditCard size={18} />} label="公式参考点数" value={fmt(totalFormula)} detail="未扣除免费额度" tone="orange" />
      <Metric
        icon={<Clock3 size={18} />}
        label="待核对"
        value={fmt(pending)}
        detail={pending > 0 ? <button type="button" className="text-link inline-link" onClick={() => setView('keys')}>前往核对 <ArrowRight size={13} /></button> : '暂无待核对预留'}
        tone={pending > 0 ? 'orange' : 'green'}
      />
    </div></DataState>
    <QuotaBand quota={quota} error={quotaError} onRefresh={onRefreshQuota} refreshing={refreshingQuota} />
    {keysState.ready && <section className="page-section overview-usage"><div className="section-heading"><div><span className="eyebrow">KEY CONSUMPTION</span><h2>密钥用量排行</h2></div><button className="text-link" type="button" onClick={() => setView('usage')}>查看全部 <ArrowRight size={16} /></button></div><UsageBars keys={keys} /></section>}
  </>
}

function AccountsPage({ accounts, keys, quota, busy, onCreate, onEdit, onDelete, onRefresh }: { accounts: Account[]; keys: ClientKey[]; quota: AdminQuota | null; busy: boolean; onCreate: () => void; onEdit: (account: Account) => void; onDelete: (account: Account) => void; onRefresh: (account: Account) => void }) {
  const quotas = new Map((quota?.account_quotas ?? []).map((item) => [item.account_id, item]))
  const errors = new Set((quota?.account_errors ?? []).map((item) => item.account_id))
  return <>
    <div className="page-intro"><div><span className="eyebrow">UPSTREAM ACCOUNTS</span><h1>账号管理</h1><p>{fmt(accounts.filter((item) => item.enabled).length)} / {fmt(accounts.length)} 个已启用账号</p></div><Button label="添加账号" variant="primary" icon={<Plus size={17} />} onClick={onCreate} /></div>
    <section className="page-section">
      <div className="section-heading"><div><span className="eyebrow">POOL & PROVIDERS</span><h2>上游账号</h2></div></div>
      <div className="account-grid">{accounts.map((account) => {
        const item: AccountQuota | undefined = quotas.get(account.id)
        const relay = isRelayProvider(account.provider)
        const providerTitle = account.provider === 'plana' ? 'Plana 中转站' : account.provider === 'new_api' ? 'New API 中转站' : 'NovelAI 官方'
        const providerTone = account.provider === 'plana' ? 'plana' : account.provider === 'new_api' ? 'newapi' : 'official'
        const fallbackName = account.fallback_account_id ? (accounts.find((other) => other.id === account.fallback_account_id)?.name ?? '账号不可用') : ''
        const stateText = !account.token_configured
          ? '上游凭据无法解密'
          : account.provider === 'plana'
            ? (errors.has(account.id) ? '上游额度暂不可用' : item?.upstream_balance_known ? `${item.snapshot_age_seconds} 秒前更新${item.plana_last_price_yuan != null ? ` · 上次 ¥${item.plana_last_price_yuan.toFixed(3)}` : ''}` : account.enabled ? '等待额度同步' : '已暂停使用')
            : account.provider === 'new_api'
              ? `实际余额不可查询${item ? ` · 本地已分配 ${fmt(item.allocated_anlas ?? (item.allocated_fixed_anlas + item.allocated_purchased_anlas))}` : ''}`
              : errors.has(account.id)
                ? '官方额度暂不可用'
                : item ? `Tier ${item.tier} · ${item.snapshot_age_seconds} 秒前更新${item.opus_predicted ? ' · 含预测回充' : ''}` : account.enabled ? '等待额度同步' : '已暂停使用'

        return <article className={`surface-card account-card ${account.enabled ? '' : 'disabled'}`} key={account.id}>
          <div className="account-card-head">
            <div className="account-card-title">
              <div className="account-badges">
                <span className={`provider-badge ${providerTone}`}>{providerTitle}</span>
                <span className={`status-badge ${account.enabled ? 'active' : 'revoked'}`}>{account.enabled ? '已启用' : '已停用'}</span>
              </div>
              <strong>{account.name}</strong>
            </div>
            <div className="row-actions">
              <IconAction label={`刷新 ${account.name} 额度`} icon={<RefreshCw size={16} />} onClick={() => onRefresh(account)} disabled={!account.enabled || busy || account.provider === 'new_api'} />
              <IconAction label={`编辑 ${account.name}`} icon={<Pencil size={16} />} onClick={() => onEdit(account)} />
              <IconAction label={`删除 ${account.name}`} icon={<Trash2 size={16} />} onClick={() => onDelete(account)} disabled={account.key_count > 0 || account.fallback_reference_count > 0 || (accounts.length === 1 && keys.some((key) => !key.revoked && key.account_id === 'pool'))} danger />
            </div>
          </div>

          {account.provider === 'plana' ? (
            <div className="account-metrics cols-4">
              <div><span>上游点数</span><b>{item?.plana_points != null ? fmtPoints(item.plana_points) : '—'}</b></div>
              <div><span>钱包余额</span><b className={(item?.plana_wallet_fen ?? 0) < 0 ? 'owing' : undefined}>{item?.plana_wallet_fen != null ? fmtYuanFen(item.plana_wallet_fen) : '—'}</b></div>
              <div><span>Opus 分配张数</span><b>{item ? ((item.unlimited_opus_keys ?? 0) > 0 && (item.allocated_opus_images ?? 0) === 0 ? `${fmt(item.unlimited_opus_keys!)} 把不限` : `${fmt(item.allocated_opus_images ?? 0)}${(item.unlimited_opus_keys ?? 0) > 0 ? ` + ${fmt(item.unlimited_opus_keys!)}不限` : ''}`) : '—'}</b></div>
              <div><span>对标点数分配</span><b>{item ? fmt(item.allocated_anlas ?? (item.allocated_fixed_anlas + item.allocated_purchased_anlas)) : '—'}</b></div>
            </div>
          ) : account.provider === 'new_api' ? (
            <div className="account-metrics cols-2">
              <div><span>本地已分配点数</span><b>{item ? fmt(item.allocated_anlas ?? (item.allocated_fixed_anlas + item.allocated_purchased_anlas)) : '—'}</b></div>
              <div><span>上游余额</span><b>不可查询</b></div>
            </div>
          ) : (
            <div className="account-metrics cols-4">
              <div><span>订阅点数</span><b>{item?.projected_fixed_anlas != null ? fmt(item.projected_fixed_anlas) : '—'}</b></div>
              <div><span>付费购入</span><b>{item?.projected_purchased_anlas != null ? fmt(item.projected_purchased_anlas) : '—'}</b></div>
              <div><span>Opus 配额</span><b>{item?.projected_opus_percent != null ? `${item.projected_opus_percent.toFixed(1)}%` : '—'}</b></div>
              <div><span>Opus 分配 / 余</span><b>{item?.unallocated_opus_images != null ? `${fmt(item.allocated_opus_images)} / ${fmt(item.unallocated_opus_images)}` : '—'}</b></div>
            </div>
          )}

          <div className="account-meta-tags">
            <span className="meta-pill">固定密钥 {fmt(account.key_count)} 把</span>
            {relay && <span className="meta-pill">并发上限 {fmt(account.max_concurrency)}</span>}
            {relay && <span className="meta-pill">图生图/重绘：{account.relay_image_operations ? '中转站' : '备用官方'}</span>}
            {fallbackName && <span className="meta-pill">备用：{fallbackName}</span>}
            {relay && account.fallback_high_steps && <span className="meta-pill accent">&gt;28 steps 官方补充</span>}
            {relay && (account.enabled_models ?? []).map((model) => <span className="model-chip" key={model}>{modelLabel(model)}</span>)}
          </div>

          <div className="account-card-foot">
            {account.origin ? <code className="account-origin">{account.origin}</code> : <span className="muted-text">official api.novelai.net</span>}
            <span className={`account-state-text ${errors.has(account.id) || !account.token_configured ? 'owing' : ''}`}>{stateText}</span>
          </div>
        </article>
      })}</div>
      {!accounts.length && <div className="surface-card empty-state">尚未添加账号</div>}
    </section>
  </>
}

function KeyActions({ item, onEdit, onReconcile, onRevoke, onReveal, onRotate }: { item: ClientKey; onEdit: () => void; onReconcile: () => void; onRevoke: () => void; onReveal: () => void; onRotate: () => void }) {
  if (item.revoked) return <span className="muted-text">—</span>
  return <div className="row-actions">{item.key_revealable && <IconAction label={`查看 ${item.name} 的密钥`} icon={<Eye size={16} />} onClick={onReveal} />}<IconAction label={`轮换 ${item.name} 的密钥`} icon={<RotateCw size={16} />} onClick={onRotate} /><IconAction label={`编辑 ${item.name}`} icon={<Pencil size={16} />} onClick={onEdit} />{item.pending_anlas + item.opus_pending_images > 0 && <IconAction label={`核对 ${item.name}`} icon={<SlidersHorizontal size={16} />} onClick={onReconcile} />}<IconAction label={`撤销 ${item.name}`} icon={<Trash2 size={16} />} onClick={onRevoke} danger /></div>
}

function KeysPage({ params, updateParams, keys, onCreate, onEdit, onReconcile, onRevoke, onReveal, onRotate }: { params: URLSearchParams; updateParams: UpdateParams; keys: ClientKey[]; onCreate: () => void; onEdit: (key: ClientKey) => void; onReconcile: (key: ClientKey) => void; onRevoke: (key: ClientKey) => void; onReveal: (key: ClientKey) => void; onRotate: (key: ClientKey) => void }) {
  const search = params.get('q') ?? ''
  const status = params.get('status')
  const filter = status === 'all' || status === 'revoked' ? status : 'active'
  const changeFilter = (name: string, value: string, replace = false) => {
    const next = new URLSearchParams(params)
    if (value) next.set(name, value)
    else next.delete(name)
    updateParams(next, replace)
  }
  const visible = useMemo(() => keys.filter((item) => (filter === 'all' || (filter === 'active' ? !item.revoked : item.revoked)) && `${item.name} ${item.id}`.toLowerCase().includes(search.toLowerCase())).sort((a, b) => a.name.localeCompare(b.name, 'zh-CN')), [keys, search, filter])
  return <>
    <div className="page-intro"><div><span className="eyebrow">ACCESS CONTROL</span><h1>密钥管理</h1><p>{fmt(keys.filter((key) => !key.revoked).length)} 把有效密钥</p></div><Button label="签发密钥" variant="primary" icon={<Plus size={17} />} onClick={onCreate} /></div>
    <section className="page-section key-section"><div className="section-heading key-heading"><div><h2>分发密钥</h2></div><div className="table-tools"><label className="search-field"><Search size={16} /><input aria-label="搜索密钥" placeholder="搜索名称或 ID" value={search} onChange={(event) => changeFilter('q', event.target.value, true)} /></label><select aria-label="筛选密钥状态" value={filter} onChange={(event) => changeFilter('status', event.target.value === 'active' ? '' : event.target.value)}><option value="active">有效</option><option value="all">全部</option><option value="revoked">已撤销</option></select></div></div>
      <div className="surface-card table-card">
        <div className="table-scroll"><table className="data-table key-table"><thead><tr><th>密钥</th><th>状态</th><th>订阅点数</th><th>付费购入点数</th><th>已分配 / 剩余</th><th>Opus 配额</th><th>成功生成</th><th className="num">并发 / 排队上限</th><th className="num">待核对</th><th className="actions-head">操作</th></tr></thead><tbody>{visible.map((item) => {
          const pendingTotal = item.pending_anlas + item.opus_pending_images
          return <tr key={item.id}>
            <td><KeyIdentity item={item} /></td>
            <td><span className={`status-badge ${item.revoked ? 'revoked' : 'active'}`}>{item.revoked ? '已撤销' : '有效'}</span></td>
            <td><div className="table-number">{fmt(item.fixed_anlas_spent)} <small>/ {fmtLimit(item.fixed_anlas_limit)}</small></div><div className="mini-track"><span className="blue" style={{ width: `${clampPercent(item.fixed_anlas_spent, item.fixed_anlas_limit)}%` }} /></div></td>
            <td><div className="table-number">{fmt(item.purchased_anlas_spent)} <small>/ {fmtLimit(item.purchased_anlas_limit)}</small></div><div className="mini-track"><span className="orange" style={{ width: `${clampPercent(item.purchased_anlas_spent, item.purchased_anlas_limit)}%` }} /></div></td>
            <td><div className="table-number">{fmtLimit(item.allocated_anlas)} <small>/ {fmtLimit(item.remaining_anlas)}</small></div></td>
            <td><div className="table-number" title={item.opus_limit_mode === 'percent' ? `累计已生成 ${fmt(item.opus_used_images)} 次` : undefined}>{fmt(opusShown(item))} <small>/ {opusLimit(item)}</small></div><div className="mini-track"><span className="purple" style={{ width: `${clampPercent(opusShown(item), item.opus_effective_limit_images)}%` }} /></div>{item.opus_limit_mode === 'percent' && <small>{item.opus_limit_percent}% 回充 · 累计 {fmt(committedOpus(item))}{item.opus_predicted ? ' · 含预测' : ''}</small>}</td>
            <td><div className="table-number">{fmt(item.successful_generations)} <small>次</small></div><small>{fmt(item.successful_images)} 张</small></td>
            <td className="num">{fmtLimit(item.concurrency_limit)} / {fmtLimit(item.queue_limit)}</td>
            <td className="num">{pendingTotal > 0 && !item.revoked ? <button type="button" className="pending-pill" onClick={() => onReconcile(item)} title={`核对 ${item.name}`}>{fmt(pendingTotal)}</button> : <span className="muted-text">{pendingTotal > 0 ? fmt(pendingTotal) : '—'}</span>}</td>
            <td className="actions-col"><KeyActions item={item} onEdit={() => onEdit(item)} onReconcile={() => onReconcile(item)} onRevoke={() => onRevoke(item)} onReveal={() => onReveal(item)} onRotate={() => onRotate(item)} /></td>
          </tr>
        })}</tbody></table></div>
        {!visible.length && <div className="empty-state desktop-only-empty">没有匹配的密钥</div>}
      </div>
      <div className="mobile-key-list">{visible.map((item) => {
        const pendingTotal = item.pending_anlas + item.opus_pending_images
        return <article className="surface-card mobile-key" key={item.id}>
          <div className="mobile-key-head"><KeyIdentity item={item} /><span className={`status-badge ${item.revoked ? 'revoked' : 'active'}`}>{item.revoked ? '已撤销' : '有效'}</span></div>
          <div className="mobile-key-stats">
            <span>订阅点数 <b>{fmt(item.fixed_anlas_spent)} / {fmtLimit(item.fixed_anlas_limit)}</b></span>
            <span>付费购入点数 <b>{fmt(item.purchased_anlas_spent)} / {fmtLimit(item.purchased_anlas_limit)}</b></span>
            <span>已分配 / 剩余 <b>{fmtLimit(item.allocated_anlas)} / {fmtLimit(item.remaining_anlas)}</b></span>
            <span>Opus {item.opus_limit_mode === 'percent' ? '当前可用' : '累计使用'} <b>{fmt(opusShown(item))} / {opusLimit(item)}</b></span>
            <span>成功生成 <b>{fmt(item.successful_generations)} 次 · {fmt(item.successful_images)} 张</b></span>
            <span>并发 / 排队上限 <b>{fmtLimit(item.concurrency_limit)} / {fmtLimit(item.queue_limit)}</b></span>
          </div>
          <div className="mobile-key-foot">
            <div>{pendingTotal > 0 && !item.revoked ? <button type="button" className="pending-pill" onClick={() => onReconcile(item)}>待核对 {fmt(pendingTotal)}</button> : <span className="muted-text">无待核对</span>}</div>
            <KeyActions item={item} onEdit={() => onEdit(item)} onReconcile={() => onReconcile(item)} onRevoke={() => onRevoke(item)} onReveal={() => onReveal(item)} onRotate={() => onRotate(item)} />
          </div>
        </article>
      })}</div>
      {!visible.length && <div className="surface-card empty-state mobile-only-empty">没有匹配的密钥</div>}
      <div className="table-footer">显示 {fmt(visible.length)} / {fmt(keys.length)} 把密钥</div>
    </section>
  </>
}

function UsagePage({ keys, accounts, adminKey, onAuthFailure }: { keys: ClientKey[]; accounts: Account[]; adminKey: string; onAuthFailure: () => void }) {
  const [metric, setMetric] = useState<'formula' | 'generations' | 'anlas' | 'fixed' | 'purchased' | 'opus'>('formula')
  const [includeRevoked, setIncludeRevoked] = useState(true)
  const hasPlana = accounts.some((account) => account.provider === 'plana')
  const visible = keys.filter((key) => includeRevoked || !key.revoked).sort((a, b) => b.formula_anlas - a.formula_anlas)
  const totalGenerations = keys.reduce((sum, key) => sum + key.successful_generations, 0)
  const totalImages = keys.reduce((sum, key) => sum + key.successful_images, 0)
  const totalFormula = keys.reduce((sum, key) => sum + key.formula_anlas, 0)
  const totalFixed = keys.reduce((sum, key) => sum + Math.max(0, key.fixed_anlas_spent - key.fixed_anlas_pending), 0)
  const totalPurchased = keys.reduce((sum, key) => sum + Math.max(0, key.purchased_anlas_spent - key.purchased_anlas_pending), 0)
  const totalOpus = keys.reduce((sum, key) => sum + committedOpus(key), 0)
  return <>
    <div className="page-intro"><div><span className="eyebrow">USAGE ANALYTICS</span><h1>用量统计</h1><p>按设备密钥累计</p></div></div>
    <div className="metric-grid"><Metric icon={<Images size={18} />} label="成功生成" value={fmt(totalGenerations)} detail={`${fmt(totalImages)} 张图片 · 包括付费生成`} tone="blue" /><Metric icon={<CreditCard size={18} />} label="公式参考点数" value={fmt(totalFormula)} detail="未扣除免费额度" tone="orange" /><Metric icon={<CreditCard size={18} />} label="本地预算扣减" value={fmt(totalFixed + totalPurchased)} detail="包括保守预留" tone="green" /><Metric icon={<Zap size={18} />} label="Opus 生成" value={fmt(totalOpus)} detail="已计入次数" tone="purple" /></div>
    <UsageHeatmap adminKey={adminKey} />
    <section className="page-section"><div className="section-heading"><div><span className="eyebrow">DISTRIBUTION</span><h2>密钥用量分布</h2></div><div className="segmented" role="group" aria-label="用量类型">{([['formula', '公式参考点数'], ['generations', '成功次数'], ['anlas', '预算扣减'], ['fixed', '订阅点数'], ['purchased', '购入点数'], ['opus', 'Opus']] as const).map(([id, label]) => <button type="button" key={id} aria-pressed={metric === id} className={metric === id ? 'active' : ''} onClick={() => setMetric(id)}>{label}</button>)}</div></div><UsageBars keys={visible} metric={metric} limit={10} /></section>
    <section className="page-section usage-list">
      <div className="section-heading"><div><span className="eyebrow">PER KEY</span><h2>逐密钥明细</h2></div><label className="check-line"><input type="checkbox" checked={includeRevoked} onChange={(event) => setIncludeRevoked(event.target.checked)} /> 包含已撤销</label></div>
      <div className="surface-card table-card">
        <div className="table-scroll"><table className="data-table"><thead><tr><th>密钥</th><th className="num">成功次数</th><th className="num">图片张数</th><th className="num">公式参考点数</th><th className="num">本地剩余预算</th><th className="num">订阅预算扣减</th><th className="num">购入预算扣减</th><th className="num">Opus 次数</th><th className="num">待核对 Anlas</th></tr></thead><tbody>{visible.map((item) => <tr key={item.id}><td><KeyIdentity item={item} /></td><td className="num">{fmt(item.successful_generations)} 次</td><td className="num">{fmt(item.successful_images)} 张</td><td className="num"><strong>{fmt(item.formula_anlas)}</strong></td><td className="num">{fmtLimit(item.remaining_anlas)}</td><td className="num">{fmt(Math.max(0, item.fixed_anlas_spent - item.fixed_anlas_pending))}</td><td className="num">{fmt(Math.max(0, item.purchased_anlas_spent - item.purchased_anlas_pending))}</td><td className="num">{fmt(committedOpus(item))}</td><td className="num">{item.pending_anlas > 0 ? <span className="pending-text">{fmt(item.pending_anlas)}</span> : <span className="muted-text">0</span>}</td></tr>)}</tbody></table></div>
        {!visible.length && <div className="empty-state">暂无密钥用量</div>}
      </div>
    </section>
    {hasPlana && <PlanaPointsPanel adminKey={adminKey} accounts={accounts} onAuthFailure={onAuthFailure} />}
  </>
}

function SettingsPage({ settings, busy, onChange, onSaveAdminPath, onConfirmChargePending }: { settings: AdminSettings | null; busy: boolean; onChange: (changes: Partial<AdminSettings>) => void; onSaveAdminPath: (path: string) => Promise<void>; onConfirmChargePending: () => void }) {
  const [days, setDays] = useSettingsDraft(settings?.archive_retention_days, 30)
  const [capacity, setCapacity] = useSettingsDraft(settings ? settings.archive_max_bytes / 1073741824 : undefined, 20)
  const [adminPath, setAdminPath] = useSettingsDraft(settings?.admin_ui_path, '/console')
  const [logDays, setLogDays] = useSettingsDraft(settings?.log_retention_days, 7)
  const [logCapacity, setLogCapacity] = useSettingsDraft(settings ? settings.log_max_bytes / 1048576 : undefined, 100)
  const validAdminPath = adminPath.length <= 128 && /^\/[A-Za-z0-9_-]+(?:\/[A-Za-z0-9_-]+)*$/.test(adminPath) && !['admin', 'ai', 'image', 'user', 'quota', 'healthz', 'jobs'].includes(adminPath.split('/')[1])
  return <>
    <div className="page-intro"><div><span className="eyebrow">CONFIGURATION</span><h1>配置</h1><p>管理控制台入口、生成权限、计费与存储保留策略</p></div></div>
    <div className="settings-stack">
      <section className="surface-card settings-card">
        <div className="settings-card-head"><span className="metric-icon blue"><Link2 size={16} /></span><div><h2>管理页面入口</h2><small>设置服务端托管控制台的 URL 路径前缀</small></div></div>
        <form className="admin-path-settings" onSubmit={(event) => { event.preventDefault(); if (validAdminPath) void onSaveAdminPath(adminPath) }}>
          <label htmlFor="admin-ui-path">访问路径</label>
          <div className="admin-path-controls">
            <input id="admin-ui-path" value={adminPath} maxLength={128} spellCheck={false} autoCapitalize="off" autoComplete="off" disabled={!settings || busy} onChange={(event) => setAdminPath(event.target.value)} placeholder="/console" required />
            <Button label={settings && shouldRedirectAdminPath(settings.admin_ui_path) ? '保存并前往新地址' : '保存服务端入口'} variant="secondary" size="sm" type="submit" isDisabled={!settings || busy || !validAdminPath || adminPath === settings.admin_ui_path} />
          </div>
          <small>以 / 开头且不以 / 结尾，仅使用字母、数字、-、_ 和 /；不能占用 API 首段，管理 API 仍在 {'/admin/*'}。{settings && !shouldRedirectAdminPath(settings.admin_ui_path) && '当前独立部署的前端地址不变。'}</small>
        </form>
      </section>

      <section className="surface-card settings-card">
        <div className="settings-card-head"><span className="metric-icon purple"><Zap size={16} /></span><div><h2>生成权限</h2><small>控制多图生成等全局能力上限</small></div></div>
        <div className="policy-row clean"><div className="policy-row-top"><div><strong>允许分配单次多图</strong><small>开启后可在单个密钥中单独授权；多图请求全部消耗点数，不使用 Opus 配额</small></div><label className="switch"><input type="checkbox" checked={settings?.allow_multi_image ?? false} disabled={!settings || busy} onChange={(event) => onChange({ allow_multi_image: event.target.checked })} aria-label="允许分配单次多图" /><span /></label></div></div>
      </section>

      <section className="surface-card settings-card">
        <div className="settings-card-head"><span className="metric-icon orange"><ShieldAlert size={16} /></span><div><h2>计费核对</h2><small>决定连接中断或结果未确认请求的预算处理方式</small></div></div>
        <div className="policy-row clean"><div className="policy-row-top"><div><strong>待核对预留全部计费</strong><small>开启时立即将已有待核对预留计入本地预算，之后未确认的请求也按预留计费；不会重复扣减或增加成功次数。关闭后仅影响之后的请求。</small></div><label className="switch"><input type="checkbox" checked={settings?.charge_pending_as_spent ?? false} disabled={!settings || busy} onChange={(event) => { if (event.target.checked) onConfirmChargePending(); else onChange({ charge_pending_as_spent: false }) }} aria-label="待核对预留全部计费" /><span /></label></div></div>
      </section>

      <section className="surface-card settings-card">
        <div className="settings-card-head"><span className="metric-icon blue"><FileText size={16} /></span><div><h2>请求日志</h2><small>记录接口诊断元信息与存储配额</small></div></div>
        <div className="policy-row clean"><div className="policy-row-top"><div><strong>记录生成和图片工具请求</strong><small>记录参数、账号、错误原因和预算处理；不保存 key、提示词或图片内容</small></div><label className="switch"><input type="checkbox" checked={settings?.logs_enabled ?? true} disabled={!settings || busy} onChange={(event) => onChange({ logs_enabled: event.target.checked })} aria-label="开启请求日志" /><span /></label></div></div>
        <div className="settings-divider" />
        <form className="archive-settings" onSubmit={(event) => { event.preventDefault(); onChange({ log_retention_days: logDays, log_max_bytes: Math.round(logCapacity * 1048576) }) }}>
          <label>保留天数（-1 不限）<NumberInput min="-1" max="36500" step="1" value={logDays} disabled={!settings || busy} onChange={setLogDays} required /></label>
          <label>容量上限（MiB）<NumberInput min="1" max="1024" step="1" value={logCapacity} disabled={!settings || busy} onChange={setLogCapacity} required /></label>
          <div className="settings-save-wrap"><Button label="保存日志策略" variant="secondary" size="sm" type="submit" isDisabled={!settings || busy || logDays === 0} /></div>
        </form>
      </section>

      <section className="surface-card settings-card">
        <div className="settings-card-head"><span className="metric-icon green"><Images size={16} /></span><div><h2>图片归档</h2><small>本地图片归档开关与磁盘配额上限</small></div></div>
        <div className="policy-row clean"><div className="policy-row-top"><div><strong>归档成功生成的图片</strong><small>保存原始 PNG 与小于 100 KiB 的 JPEG 缩略图</small></div><label className="switch"><input type="checkbox" checked={settings?.archive_enabled ?? false} disabled={!settings || busy} onChange={(event) => onChange({ archive_enabled: event.target.checked })} aria-label="开启图片归档" /><span /></label></div></div>
        <div className="settings-divider" />
        <form className="archive-settings" onSubmit={(event) => { event.preventDefault(); onChange({ archive_retention_days: days, archive_max_bytes: Math.round(capacity * 1073741824) }) }}>
          <label>保留天数（-1 不限）<NumberInput min="-1" max="36500" step="1" value={days} disabled={!settings || busy} onChange={(value) => setDays(value)} /></label>
          <label>容量上限（GiB）<NumberInput min="0.001" max="1024" step="0.1" value={capacity} disabled={!settings || busy} onChange={(value) => setCapacity(value)} /></label>
          <div className="settings-save-wrap"><Button label="保存保留策略" variant="secondary" size="sm" type="submit" isDisabled={!settings || busy} /></div>
        </form>
      </section>
    </div>
  </>
}

function useSettingsDraft<T extends string | number>(source: T | undefined, fallback: T) {
  const [draft, setDraft] = useState(source ?? fallback)
  const previous = useRef(source ?? fallback)
  useEffect(() => {
    if (source === undefined) return
    const old = previous.current
    setDraft((current) => Object.is(current, old) ? source : current)
    previous.current = source
  }, [source])
  return [draft, setDraft] as const
}

const emptyPolicy: KeyPolicy = { name: '', account_id: 'pool', allow_fixed_anlas: false, fixed_anlas_limit: 0, allow_purchased_anlas: false, purchased_anlas_limit: 0, allow_opus: false, opus_limit_mode: 'images', opus_limit_percent: 0, opus_limit_images: 0, allow_multi_image: false, allow_fallback_high_steps: false, archive_enabled: true, queue_limit: -1, concurrency_limit: -1 }

function KeyForm({ existing, accounts, multiImageAvailable, busy, error, onSave, onClose }: { existing?: ClientKey; accounts: Account[]; multiImageAvailable: boolean; busy: boolean; error: string | null; onSave: (policy: KeyPolicy) => Promise<void>; onClose: () => void }) {
  const [policy, setPolicy] = useState<KeyPolicy>(existing ? {
    name: existing.name, account_id: existing.account_id, allow_fixed_anlas: existing.allow_fixed_anlas, fixed_anlas_limit: existing.fixed_anlas_limit,
    allow_purchased_anlas: existing.allow_purchased_anlas, purchased_anlas_limit: existing.purchased_anlas_limit,
    allow_opus: existing.allow_opus, opus_limit_mode: existing.opus_limit_mode, opus_limit_percent: existing.opus_limit_percent, opus_limit_images: existing.opus_limit_images, allow_multi_image: existing.allow_multi_image, allow_fallback_high_steps: existing.allow_fallback_high_steps ?? false, archive_enabled: existing.archive_enabled, queue_limit: existing.queue_limit, concurrency_limit: existing.concurrency_limit ?? -1,
  } : emptyPolicy)
  const update = <K extends keyof KeyPolicy>(key: K, value: KeyPolicy[K]) => setPolicy((previous) => ({ ...previous, [key]: value }))
  const accountChangeBlockedReason = existing?.account_change_blocked_reason ?? (existing && (existing.pending_anlas > 0 || existing.opus_pending_images > 0 || Object.values(existing.opus_pending_by_account ?? {}).some((pending) => pending > 0)) ? 'pending_reservations' : undefined)
  const selectedAccount = accounts.find((account) => account.id === policy.account_id)
  const selectedPlana = selectedAccount?.provider === 'plana'
  const selectedNewAPIOnly = selectedAccount?.provider === 'new_api'
  const selectedNewAPI = isRelayProvider(selectedAccount?.provider)
  const fallbackAccount = accounts.find((account) => account.id === selectedAccount?.fallback_account_id)
  const opusAvailable = !selectedNewAPIOnly || Boolean(fallbackAccount)
  const highStepFallbackApplies = selectedNewAPI || policy.account_id === 'pool'
  const highStepFallbackReady = accounts.some((account) => isRelayProvider(account.provider) && account.enabled && account.fallback_high_steps && (policy.account_id === 'pool' || account.id === policy.account_id) && accounts.some((fallback) => fallback.id === account.fallback_account_id && fallback.provider === 'novelai' && fallback.enabled))
  const invalidConcurrency = !Number.isInteger(policy.concurrency_limit) || policy.concurrency_limit === 0 || policy.concurrency_limit < -1 || policy.concurrency_limit > 64
  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (invalidConcurrency) return
    void onSave(selectedPlana && policy.opus_limit_mode !== 'images' ? { ...policy, opus_limit_mode: 'images' } : policy)
  }
  return <form className="modal-form" onSubmit={submit}>
    <div className="modal-scroll">
      <div className="form-group-label">基础配置</div>
      <div className="field"><label htmlFor="key-name">名称</label><input id="key-name" value={policy.name} maxLength={80} onChange={(event) => update('name', event.target.value)} placeholder="例如：生产环境" required autoFocus /></div>
      <div className="field"><label htmlFor="key-account">上游账号</label><select id="key-account" name="account_id" autoComplete="off" value={policy.account_id} onChange={(event) => { const accountID = event.target.value; const account = accounts.find((item) => item.id === accountID); setPolicy((previous) => ({ ...previous, account_id: accountID, allow_opus: account?.provider === 'new_api' && !account?.fallback_account_id ? false : previous.allow_opus, opus_limit_mode: account?.provider === 'plana' ? 'images' : previous.opus_limit_mode })) }} disabled={busy || Boolean(accountChangeBlockedReason)} aria-describedby="key-account-hint"><option value="pool">已启用账号轮询</option>{accounts.map((account) => <option key={account.id} value={account.id} disabled={!account.enabled && policy.account_id !== account.id}>{account.name}{account.enabled ? '' : '（已停用）'}</option>)}</select><small id="key-account-hint" role="status">{accountChangeBlockedReason === 'unfinished_requests' ? '此密钥有未完成请求，请等待完成或取消排队任务后再切换。' : accountChangeBlockedReason === 'pending_reservations' ? '请先核对待处理额度，再切换上游账号。' : '切换影响之后的请求，保留此密钥及累计用量；目标账号会重新校验剩余预算和 Opus 份额。'}</small></div>
      {selectedNewAPI && fallbackAccount && <p className="modal-note">{selectedAccount?.relay_image_operations ? (selectedAccount?.provider === 'plana' ? '文生图、图生图、重绘、V5 超分和 Vibe 编码使用 Plana 中转站；Enhance 和导演工具交给 ' : '图生图和重绘使用中转站；Enhance 和图片工具交给 ') : '图生图、重绘、Enhance 和图片工具交给 '}{fallbackAccount.name}，仍计入此密钥用量，并使用以下点数和 Opus 权限。</p>}
      <div className="field"><label htmlFor="queue-limit">最多等待请求（-1 不限，0 不排队）</label><NumberInput id="queue-limit" min="-1" max="10000" step="1" value={policy.queue_limit} onChange={(value) => update('queue_limit', value)} required /></div>
      <div className="field"><label htmlFor="concurrency-limit">最大并发数（-1 不限，1–64）</label><NumberInput id="concurrency-limit" min="-1" max="64" step="1" value={policy.concurrency_limit} onChange={(value) => update('concurrency_limit', value)} required />{invalidConcurrency ? <small className="form-error" role="alert">并发上限不能为 0，请填写 -1（不限）或 1–64。</small> : <small>-1 表示不单独限制此密钥，与其他密钥共享上游账号的并发槽。</small>}</div>

      <div className="form-group-label">额度与预算</div>
      <div className="policy-row"><div className="policy-row-top"><div><strong>{selectedPlana ? '对标官方点数预算' : selectedNewAPI ? '本地点数预算' : '订阅点数'}</strong><small>{selectedPlana ? '仅扣减官方需付点数的部分（大图、>28 步、多图、>4 张 Vibe、Director 参考、超分、Vibe 编码）；上游点数和钱包仅在管理端展示' : selectedNewAPI ? '按公式参考点数扣减；上游实际余额未知' : '订阅获得的 Anlas'}</small></div><label className="switch"><input type="checkbox" checked={policy.allow_fixed_anlas} onChange={(event) => update('allow_fixed_anlas', event.target.checked)} aria-label={selectedPlana ? '允许使用对标官方点数预算' : selectedNewAPI ? '允许使用本地点数预算' : '允许使用订阅点数'} /><span /></label></div><div className="field inline"><label htmlFor="fixed-limit">累计上限（-1 为不限）</label><NumberInput id="fixed-limit" min="-1" max="1000000000" step="1" value={policy.fixed_anlas_limit} onChange={(value) => update('fixed_anlas_limit', value)} /></div></div>
      <div className="policy-row"><div className="policy-row-top"><div><strong>付费购入点数</strong><small>另行购买的 Anlas</small></div><label className="switch"><input type="checkbox" checked={policy.allow_purchased_anlas} onChange={(event) => update('allow_purchased_anlas', event.target.checked)} aria-label="允许使用付费购入点数" /><span /></label></div><div className="field inline"><label htmlFor="purchased-limit">累计上限（-1 为不限）</label><NumberInput id="purchased-limit" min="-1" max="1000000000" step="1" value={policy.purchased_anlas_limit} onChange={(value) => update('purchased_anlas_limit', value)} /></div></div>
      <div className="policy-row"><div className="policy-row-top"><div><strong>{selectedPlana ? 'Opus 免费配额（张数）' : selectedNewAPI && fallbackAccount ? '备用账号 Opus 配额' : 'Opus 配额'}</strong><small>{selectedPlana ? '符合官方免费尺寸（≤1024×1024、≤28 步、单张）的生成按张数扣减；未开启或用完将拒绝免费尺寸请求' : selectedNewAPI ? fallbackAccount ? `仅用于 ${fallbackAccount.name}，中转站仍使用点数预算` : '选择备用官方账号后可授权其 Opus 配额' : '此密钥可用的免费生成次数'}</small></div><label className="switch"><input type="checkbox" checked={policy.allow_opus} disabled={!opusAvailable} onChange={(event) => update('allow_opus', event.target.checked)} aria-label="允许使用 Opus 配额" /><span /></label></div>{opusAvailable && <>{selectedPlana ? <div className="segmented policy-segmented" role="group" aria-label="Opus 限制方式"><button type="button" aria-pressed="true" className="active" onClick={() => update('opus_limit_mode', 'images')}>按张数（Plana 专用）</button></div> : <div className="segmented policy-segmented" role="group" aria-label="Opus 限制方式"><button type="button" aria-pressed={policy.opus_limit_mode === 'images'} className={policy.opus_limit_mode === 'images' ? 'active' : ''} onClick={() => update('opus_limit_mode', 'images')}>按次数</button><button type="button" aria-pressed={policy.opus_limit_mode === 'percent'} className={policy.opus_limit_mode === 'percent' ? 'active' : ''} onClick={() => update('opus_limit_mode', 'percent')}>按比例自动回充</button></div>}{(selectedPlana || policy.opus_limit_mode === 'images') ? <div className="field inline"><label htmlFor="opus-limit">{selectedPlana ? 'Opus 免费配额张数（-1 为不限）' : '累计上限（-1 为不限）'}</label><NumberInput id="opus-limit" min="-1" max="10000000" step="1" value={policy.opus_limit_images} onChange={(value) => update('opus_limit_images', value)} /></div> : <div className="field inline"><label htmlFor="opus-percent">满额占比（额度条约 {fmt(Math.floor(policy.opus_limit_percent * 1730 / 100))} 次）</label><NumberInput id="opus-percent" min="0" max="100" step="0.1" value={policy.opus_limit_percent} onChange={(value) => update('opus_limit_percent', value)} /></div>}</>}</div>

      <div className="form-group-label">功能权限</div>
      {highStepFallbackApplies && <div className="policy-row"><div className="policy-row-top"><div><strong>允许此密钥使用官方账号补充超过 28 steps</strong><small>还需中转账号开启同项总开关；29–50 steps 使用备用官方账号，消耗此密钥的点数预算。未授权时，交给中转站的请求继续使用中转站。</small>{!highStepFallbackReady && <small>需在中转账号中指定启用的备用官方账号并开启总开关；可先保存此密钥的权限。</small>}{policy.account_id === 'pool' && <small>此权限只作用于池中的中转账号，直接使用官方账号按原权限生成。</small>}</div><label className="switch"><input type="checkbox" checked={policy.allow_fallback_high_steps} disabled={busy} onChange={(event) => update('allow_fallback_high_steps', event.target.checked)} aria-label="允许此密钥使用官方账号补充超过 28 steps" /><span /></label></div></div>}
      <div className="policy-row"><div className="policy-row-top"><div><strong>单次多图</strong><small>{multiImageAvailable ? '允许一次生成 2–4 张；全部消耗点数，不使用 Opus 配额' : '全局功能已关闭；请先在配置页开启'}</small></div><label className="switch"><input type="checkbox" checked={policy.allow_multi_image} disabled={!multiImageAvailable} onChange={(event) => update('allow_multi_image', event.target.checked)} aria-label="允许此密钥单次多图" /><span /></label></div></div>
      <div className="policy-row"><div className="policy-row-top"><div><strong>参与图片归档</strong><small>只影响之后成功生成的图片</small></div><label className="switch"><input type="checkbox" checked={policy.archive_enabled} onChange={(event) => update('archive_enabled', event.target.checked)} aria-label="允许此密钥参与归档" /><span /></label></div></div>
      {error && <div className="form-error" role="alert">{error}</div>}
    </div>
    <div className="modal-footer"><Button label="取消" variant="secondary" onClick={onClose} /><Button label={existing ? '保存更改' : '签发密钥'} variant="primary" type="submit" isLoading={busy} isDisabled={invalidConcurrency} /></div>
  </form>
}

function AccountForm({ existing, accounts, busy, error, onSave, onClose }: { existing?: Account; accounts: Account[]; busy: boolean; error: string | null; onSave: (input: AccountInput) => Promise<void>; onClose: () => void }) {
  const [name, setName] = useState(existing?.name ?? '')
  const [token, setToken] = useState('')
  const [enabled, setEnabled] = useState(existing?.enabled ?? true)
  const [provider, setProvider] = useState<Account['provider']>(existing?.provider ?? 'novelai')
  const [origin, setOrigin] = useState(existing?.origin ?? '')
  const [models, setModels] = useState<string[]>(existing?.enabled_models ?? newAPIModelOptions.map(([id]) => id))
  const [fallbackAccountID, setFallbackAccountID] = useState(existing?.fallback_account_id ?? '')
  const [relayImageOperations, setRelayImageOperations] = useState(existing?.relay_image_operations ?? false)
  const [fallbackHighSteps, setFallbackHighSteps] = useState(existing?.fallback_high_steps ?? false)
  const [maxConcurrency, setMaxConcurrency] = useState(existing?.max_concurrency ?? (provider === 'plana' ? 4 : 1))
  const relay = isRelayProvider(provider)
  const handleProviderChange = (next: Account['provider']) => {
    setProvider(next)
    if (next === 'plana') {
      if (!origin.trim()) setOrigin('https://nai.sora214.top')
      if (!existing) setRelayImageOperations(true)
      if (!existing || (existing.provider === 'new_api' && maxConcurrency === 1)) setMaxConcurrency(4)
    } else if (!existing) {
      setMaxConcurrency(1)
    }
  }
  return <form className="modal-form" onSubmit={(event) => { event.preventDefault(); void onSave({ name: name.trim(), token: token.trim(), enabled, provider, ...(relay ? { origin: origin.trim(), enabled_models: models, relay_image_operations: relayImageOperations, fallback_account_id: fallbackAccountID, fallback_high_steps: fallbackHighSteps, max_concurrency: maxConcurrency } : {}) }) }}>
    <div className="modal-scroll">
      <div className="form-group-label">身份与接入</div>
      <div className="field"><label htmlFor="account-name">账号名称</label><input id="account-name" value={name} maxLength={80} onChange={(event) => setName(event.target.value)} required autoFocus /></div>
      <div className="field"><label htmlFor="account-provider">账号类型</label><select id="account-provider" value={provider} disabled={existing?.provider === 'novelai'} onChange={(event) => handleProviderChange(event.target.value as Account['provider'])}><option value="novelai" disabled={Boolean(existing && isRelayProvider(existing.provider))}>NovelAI 官方</option><option value="plana">Plana 中转站</option><option value="new_api">New API 中转站</option></select></div>
      {relay && <><div className="field"><label htmlFor="account-origin">中转站地址</label><input id="account-origin" type="url" value={origin} placeholder={provider === 'plana' ? 'https://nai.sora214.top' : 'https://relay.example.com'} aria-describedby="account-origin-hint" autoComplete="off" spellCheck={false} onChange={(event) => setOrigin(event.target.value)} required /><small id="account-origin-hint">{provider === 'plana' ? '填写 Plana 后端根地址（如 https://nai.sora214.top），代理会自动通过 /user/subscription 与响应头读取上游点数和钱包余额。' : '填写你使用的中转站 HTTP(S) 根地址，不含路径或密钥。'}</small></div>
      <div className="form-group-label">模型与路由策略</div>
      <fieldset className="model-options"><legend>启用模型</legend>{newAPIModelOptions.map(([id, label]) => <label key={id}><input type="checkbox" checked={models.includes(id)} onChange={(event) => setModels((current) => event.target.checked ? [...current, id] : current.filter((model) => model !== id))} />{label}</label>)}</fieldset>{provider === 'plana' ? <p className="modal-note">Plana 支持文生图、图生图、重绘、V5 超分与 Vibe 编码，并同步展示上游点数与钱包余额。</p> : <p className="modal-note">4.5 Full 的流式请求可能返回上游 402。</p>}
      <div className="policy-row"><div className="policy-row-top"><div><strong><label htmlFor="account-relay-images">图生图和重绘使用中转站</label></strong><small id="account-relay-images-hint">{provider === 'plana' ? 'Plana 原生支持图生图和重绘，建议保持开启；按此密钥的本地点数预算计费。Enhance 和导演工具仍使用备用官方账号。' : '仅在中转站支持时开启，例如 nai.sora214.top。按此密钥的本地点数预算计费，模型权限照常生效；关闭时使用备用官方账号。Enhance 和图片工具仍使用备用账号。'}</small></div><label className="switch"><input id="account-relay-images" name="relay_image_operations" type="checkbox" checked={relayImageOperations} disabled={busy} onChange={(event) => setRelayImageOperations(event.target.checked)} aria-label="图生图和重绘使用中转站" aria-describedby="account-relay-images-hint" /><span /></label></div></div>
      <div className="field" style={{ marginTop: '14px' }}><label htmlFor="account-concurrency">最大并发数（1–64）</label><NumberInput id="account-concurrency" min="1" max="64" step="1" value={maxConcurrency} disabled={busy} onChange={setMaxConcurrency} required /><small>同一时刻允许向该中转站并发发送的请求数（Plana 默认 4）；官方账号与回退到官方的请求仍固定为单并发。</small></div>
      <div className="field" style={{ marginTop: '14px' }}><label htmlFor="account-fallback">备用官方账号</label><select id="account-fallback" value={fallbackAccountID} onChange={(event) => { setFallbackAccountID(event.target.value); if (!event.target.value) setFallbackHighSteps(false) }}><option value="">不使用备用账号</option>{accounts.filter((account) => account.provider === 'novelai').map((account) => <option key={account.id} value={account.id} disabled={!account.enabled && account.id !== fallbackAccountID}>{account.name}{account.enabled ? '' : '（已停用）'}</option>)}</select></div><p className="modal-note">{provider === 'plana' ? (relayImageOperations ? 'Enhance 和导演增强工具使用备用账号；V5 超分与 Vibe 编码直接走 Plana。' : '图生图、重绘、Enhance 和导演增强工具使用备用账号；V5 超分与 Vibe 编码直接走 Plana。') : (relayImageOperations ? 'Enhance、超分、Vibe 编码和导演工具使用备用账号。' : '图生图、重绘、Enhance、超分、Vibe 编码和导演工具使用备用账号。')}请在设备密钥中授权所需点数或 Opus；修改备用账号前需关闭绑定密钥的 Opus 并处理其待核对量。</p><div className="policy-row"><div className="policy-row-top"><div><strong>允许备用官方账号补充超过 28 steps</strong><small>账号总开关；开启后，还需在各密钥中单独授权，29–50 steps 才使用备用官方账号。关闭时，交给中转站的请求继续走中转站；使用备用账号的图生图、重绘和 Enhance 最多 28 steps。</small></div><label className="switch"><input type="checkbox" checked={fallbackHighSteps} disabled={busy || !fallbackAccountID || (!fallbackHighSteps && !accounts.find((account) => account.id === fallbackAccountID)?.enabled)} onChange={(event) => setFallbackHighSteps(event.target.checked)} aria-label="允许备用官方账号补充超过 28 steps" /><span /></label></div></div></>}

      <div className="form-group-label">凭据与状态</div>
      <div className="field"><label htmlFor="account-token">{provider === 'plana' ? (existing ? '替换 Plana API 密钥（可选）' : 'Plana API 密钥（pk-...）') : provider === 'new_api' ? (existing ? '替换中转站 Key（可选）' : '中转站 Key') : (existing ? '替换 NovelAI Token（可选）' : 'NovelAI Token')}</label><input id="account-token" type="password" value={token} minLength={16} onChange={(event) => setToken(event.target.value)} autoComplete="off" required={!existing} /></div>
      <div className="policy-row"><div className="policy-row-top"><strong>启用账号</strong><label className="switch"><input type="checkbox" checked={enabled} onChange={(event) => setEnabled(event.target.checked)} aria-label="启用账号" /><span /></label></div></div>
      {error && <div className="form-error" role="alert">{error}</div>}
    </div>
    <div className="modal-footer"><Button label="取消" variant="secondary" onClick={onClose} /><Button label={existing ? '保存更改' : '添加账号'} variant="primary" type="submit" isLoading={busy} isDisabled={relay && models.length === 0} /></div>
  </form>
}

export function App() {
  const [adminKey, setAdminKey] = useState(() => sessionStorage.getItem(sessionKey) || '')
  const { view, params, navigate: setView, updateParams } = useRoute()
  const [keys, setKeys] = useState<ClientKey[]>([])
  const [accounts, setAccounts] = useState<Account[]>([])
  const [quota, setQuota] = useState<AdminQuota | null>(null)
  const [settings, setSettings] = useState<AdminSettings | null>(null)
  const [archiveStats, setArchiveStats] = useState<ArchiveStats | null>(null)
  const [dataStates, setDataStates] = useState(emptyDataStates)
  const quotaError = dataStates.quota.error
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const loading = Object.values(dataStates).some((state) => state.loading)
  const [refreshingQuota, setRefreshingQuota] = useState(false)
  const [updatedAt, setUpdatedAt] = useState<Date | null>(null)
  const [dialog, setDialog] = useState<DialogState>(null)
  const [notice, setNotice] = useState('')
  const loadNumber = useRef(0)
  const resourceNumber = useRef(zeroRequests())
  const loadsInFlight = useRef(zeroRequests())

  const logout = useCallback(() => {
    ++loadNumber.current
    setDataStates(emptyDataStates())
    sessionStorage.removeItem(sessionKey)
    setAdminKey('')
    setKeys([])
    setAccounts([])
    setQuota(null)
    setSettings(null)
    setArchiveStats(null)
    setError(null)
    setDialog(null)
    setNotice('')
  }, [])

  const load = useCallback(async (key: string, background = false, requested = dataResources) => {
    const epoch = loadNumber.current
    const resource = async <T,>(name: DataResource, fetchValue: () => Promise<T>, apply: (value: T) => void) => {
      if (!requested.includes(name) || (background && loadsInFlight.current[name] > 0)) return
      const request = ++resourceNumber.current[name]
      ++loadsInFlight.current[name]
      setDataStates((current) => ({ ...current, [name]: { ...current[name], loading: true } }))
      const isCurrent = () => epoch === loadNumber.current && request === resourceNumber.current[name]
      try {
        const value = await fetchValue()
        if (!isCurrent()) return
        apply(value)
        setDataStates((current) => ({ ...current, [name]: { ready: true, loading: false, error: null } }))
        setUpdatedAt(new Date())
      } catch (cause) {
        if (!isCurrent()) return
        if (cause instanceof ApiError && cause.status === 401) { logout(); return }
        setDataStates((current) => ({ ...current, [name]: { ...current[name], loading: false, error: describeError(cause) } }))
      } finally {
        --loadsInFlight.current[name]
      }
    }
    await Promise.all([
      resource('keys', () => api.keys(key), setKeys),
      resource('quota', () => api.quota(key), setQuota),
      resource('settings', () => api.settings(key), setSettings),
      resource('accounts', () => api.accounts(key), setAccounts),
      resource('archive', () => api.imageStats(key), setArchiveStats),
    ])
  }, [logout])

  useEffect(() => { if (adminKey) void load(adminKey) }, [adminKey, load])
  const refreshData = useCallback(() => load(adminKey, true), [adminKey, load])
  useAutoRefresh(refreshData, Boolean(adminKey) && !busy && !refreshingQuota, 5000, false)
  const showArchive = settings?.archive_enabled !== false || archiveStats === null || archiveStats.ever_archived || archiveStats.count > 0 || archiveStats.pending > 0
  useEffect(() => { if (!showArchive && view === 'archive') setView('usage') }, [showArchive, view, setView])
  useEffect(() => {
    if (!adminKey) return
    document.title = `${viewLabels[view]} · NovelAI Proxy`
    document.getElementById('main-content')?.focus({ preventScroll: true })
    setDialog(null)
    setNotice('')
  }, [view, adminKey])

  const connect = async (key: string) => {
    setBusy(true)
    setError(null)
    try {
      const list = await api.keys(key)
      sessionStorage.setItem(sessionKey, key)
      setKeys(list)
      setDataStates((current) => ({ ...current, keys: { ready: true, loading: false, error: null } }))
      setAdminKey(key)
    } catch (cause) {
      setError(describeError(cause))
    } finally {
      setBusy(false)
    }
  }

  const mutate = async (work: () => Promise<void>, invalidateData = true) => {
    if (invalidateData) {
      ++loadNumber.current
      setDataStates((current) => Object.fromEntries(dataResources.map((name) => [name, { ...current[name], loading: false }])) as Record<DataResource, ResourceState>)
    }
    setBusy(true)
    setError(null)
    try { await work() } catch (cause) { if (cause instanceof ApiError && cause.status === 401) logout(); else setError(describeError(cause)) } finally { setBusy(false) }
  }

  const refreshQuota = async () => {
    const request = ++resourceNumber.current.quota
    const epoch = loadNumber.current
    setRefreshingQuota(true)
    ++loadsInFlight.current.quota
    try {
      const value = await api.refreshQuota(adminKey)
      if (request !== resourceNumber.current.quota || epoch !== loadNumber.current) return
      setQuota(value)
      setDataStates((current) => ({ ...current, quota: { ready: true, loading: false, error: null } }))
    } catch (cause) {
      if (request !== resourceNumber.current.quota || epoch !== loadNumber.current) return
      if (cause instanceof ApiError && cause.status === 401) logout()
      else setDataStates((current) => ({ ...current, quota: { ...current.quota, loading: false, error: describeError(cause) } }))
    } finally {
      --loadsInFlight.current.quota
      setRefreshingQuota(false)
    }
  }

  const changeSettings = (changes: Partial<AdminSettings>) => mutate(async () => {
    const previous = settings
    setSettings((current) => current ? { ...current, ...changes } : current)
    try {
      setSettings(await api.updateSettings(adminKey, changes))
    } catch (cause) {
      setSettings(previous)
      throw cause
    }
    if (changes.charge_pending_as_spent) setDialog(null)
    await load(adminKey)
  })

  const changeAdminPath = async (path: string) => {
    ++loadNumber.current
    setDataStates((current) => Object.fromEntries(dataResources.map((name) => [name, { ...current[name], loading: false }])) as Record<DataResource, ResourceState>)
    setBusy(true)
    setError(null)
    try {
      const next = await api.updateSettings(adminKey, { admin_ui_path: path })
      setSettings(next)
      if (settings && shouldRedirectAdminPath(settings.admin_ui_path)) window.location.assign(`${next.admin_ui_path}/${window.location.hash}`)
      else setNotice('服务端管理入口已更新。当前前端地址无需更改。')
    } catch (cause) {
      setError(describeError(cause))
    } finally {
      setBusy(false)
    }
  }

  const startCreateKey = () => {
    if (!dataStates.accounts.ready) { setError('请先等待账号列表加载完成，或重试加载账号。'); return }
    if (accounts.some((account) => account.enabled)) setDialog({ type: 'create' })
    else setView('accounts')
  }

  const saveAccount = async (input: AccountInput) => mutate(async () => {
    if (dialog?.type === 'account-edit') await api.updateAccount(adminKey, dialog.account.id, input)
    else await api.createAccount(adminKey, input)
    setDialog(null)
    await load(adminKey)
  })

  const deleteAccount = (account: Account) => mutate(async () => {
    await api.deleteAccount(adminKey, account.id)
    setDialog(null)
    await load(adminKey)
  })

  const refreshAccount = (account: Account) => mutate(async () => {
    await api.refreshAccountQuota(adminKey, account.id)
    await load(adminKey)
  })

  const savePolicy = async (policy: KeyPolicy) => mutate(async () => {
    if (dialog?.type === 'edit') {
      await api.updateKey(adminKey, dialog.key.id, policy)
      setDialog(null)
      await load(adminKey)
    } else {
      const result = await api.createKey(adminKey, policy)
      setDialog({ type: 'reveal', key: result.key, name: result.client.name })
      await load(adminKey)
    }
  })

  const revoke = (key: ClientKey) => mutate(async () => {
    await api.revokeKey(adminKey, key.id)
    setDialog(null)
    await load(adminKey)
  })

  const rotate = (key: ClientKey) => mutate(async () => {
    const result = await api.rotateKey(adminKey, key.id)
    setDialog({ type: 'reveal', key: result.key, name: result.client.name })
    await load(adminKey)
  })

  const reveal = (key: ClientKey) => mutate(async () => {
    const result = await api.revealKey(adminKey, key.id)
    setDialog({ type: 'reveal', key: result.key, name: key.name })
  }, false)

  const reconcile = (key: ClientKey, charged: number, opus: number, byAccount?: Record<string, number>) => mutate(async () => {
    await api.reconcile(adminKey, key.id, charged, opus, byAccount)
    setDialog(null)
    await load(adminKey)
  })

  const pendingKeysCount = useMemo(() => keys.filter((key) => !key.revoked && key.pending_anlas + key.opus_pending_images > 0).length, [keys])

  if (!adminKey) return <Login onConnect={connect} busy={busy} error={error} />

  return <div className="app-shell">
    <a className="skip-link" href="#main-content" onClick={(event) => { event.preventDefault(); document.getElementById('main-content')?.focus() }}>跳到主要内容</a>
    <Sidebar view={view} quota={quota} accounts={accounts} pendingKeysCount={pendingKeysCount} showArchive={showArchive} onLogout={logout} />
    <div className="main-shell">
      <header className="topbar">
        <div className="breadcrumb">工作区 <span>/</span> <strong>{viewLabels[view]}</strong></div>
        <div className="topbar-right">
          <span className="sync-pill"><span className={`status-dot ${loading ? 'syncing' : ''}`} />{updatedAt ? `同步于 ${updatedAt.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' })}` : '正在连接'}</span>
          <IconAction label="刷新面板数据" icon={<RefreshCw size={16} className={loading ? 'spin' : ''} />} onClick={() => void load(adminKey)} disabled={loading} />
          <span className="topbar-separator" />
          <span className="admin-chip"><ShieldCheck size={15} /> 管理员</span>
        </div>
      </header>
      <main id="main-content" tabIndex={-1} className="content">
        {error && <div className="inline-alert error page-alert" role="alert"><span className="alert-body"><AlertCircle size={15} /><span>{error}</span></span><button type="button" onClick={() => setError(null)} aria-label="关闭错误"><X size={16} /></button></div>}
        {notice && <div className="inline-alert info page-alert" role="status"><span className="alert-body"><Info size={15} /><span>{notice}</span></span></div>}
        {view === 'accounts' && quotaError && <div className="inline-alert error" role="alert"><span className="alert-body"><AlertCircle size={15} /><span>额度加载失败：{quotaError}</span></span></div>}
        {view === 'overview' && <Overview keysState={dataStates.keys} onRetryKeys={() => void load(adminKey, false, ['keys'])} keys={keys} quota={quota} quotaError={quotaError} onRefreshQuota={() => void refreshQuota()} refreshingQuota={refreshingQuota} setView={setView} onCreate={startCreateKey} />}
        {view === 'queue' && <QueuePage adminKey={adminKey} keys={keys} onAuthFailure={logout} />}
        {view === 'accounts' && <DataState label="账号" state={dataStates.accounts} onRetry={() => void load(adminKey, false, ['accounts'])}><AccountsPage accounts={accounts} keys={keys} quota={quota} busy={busy || !dataStates.keys.ready} onCreate={() => setDialog({ type: 'account-create' })} onEdit={(account) => setDialog({ type: 'account-edit', account })} onDelete={(account) => setDialog({ type: 'account-delete', account })} onRefresh={(account) => void refreshAccount(account)} /></DataState>}
        {view === 'keys' && <DataState label="密钥" state={dataStates.keys} onRetry={() => void load(adminKey, false, ['keys'])}><KeysPage params={params} updateParams={updateParams} keys={keys} onCreate={startCreateKey} onEdit={(key) => setDialog({ type: 'edit', key })} onReconcile={(key) => setDialog({ type: 'reconcile', key })} onRevoke={(key) => setDialog({ type: 'revoke', key })} onReveal={(key) => void reveal(key)} onRotate={(key) => setDialog({ type: 'rotate', key })} /></DataState>}
        {view === 'usage' && <DataState label="用量统计" state={dataStates.keys} onRetry={() => void load(adminKey, false, ['keys'])}><UsagePage keys={keys} accounts={accounts} adminKey={adminKey} onAuthFailure={logout} /></DataState>}
        {view === 'archive' && showArchive && <ArchivePage params={params} updateParams={updateParams} adminKey={adminKey} keys={keys} onStatsChange={setArchiveStats} />}
        {view === 'logs' && <LogsPage params={params} updateParams={updateParams} adminKey={adminKey} keys={keys} accounts={accounts} onAuthFailure={logout} />}
        {view === 'settings' && <DataState label="配置" state={dataStates.settings} onRetry={() => void load(adminKey, false, ['settings'])}><SettingsPage settings={settings} busy={busy} onChange={(changes) => void changeSettings(changes)} onSaveAdminPath={changeAdminPath} onConfirmChargePending={() => { setError(null); setDialog({ type: 'charge-pending' }) }} /></DataState>}
      </main>
    </div>
    {(dialog?.type === 'create' || dialog?.type === 'edit') && <Modal title={dialog.type === 'create' ? '签发密钥' : `编辑 ${dialog.key.name}`} subtitle={dialog.type === 'edit' ? dialog.key.id : '为设备或客户端创建独立访问凭证'} onClose={() => setDialog(null)}><KeyForm existing={dialog.type === 'edit' ? keys.find((key) => key.id === dialog.key.id) ?? dialog.key : undefined} accounts={accounts} multiImageAvailable={settings?.allow_multi_image ?? false} busy={busy} error={error} onSave={savePolicy} onClose={() => setDialog(null)} /></Modal>}
    {(dialog?.type === 'account-create' || dialog?.type === 'account-edit') && <Modal title={dialog.type === 'account-create' ? '添加账号' : `编辑 ${dialog.account.name}`} subtitle={dialog.type === 'account-edit' ? dialog.account.id : '配置 NovelAI 官方或中转站上游凭证'} onClose={() => setDialog(null)}><AccountForm existing={dialog.type === 'account-edit' ? dialog.account : undefined} accounts={accounts} busy={busy} error={error} onSave={saveAccount} onClose={() => setDialog(null)} /></Modal>}
    {dialog?.type === 'account-delete' && <Modal title="删除账号" onClose={() => setDialog(null)}><div className="modal-scroll"><p>确认删除 <strong>{dialog.account.name}</strong>？上游凭据将从服务端移除。</p></div><div className="modal-footer"><Button label="取消" variant="secondary" onClick={() => setDialog(null)} /><Button label="删除账号" variant="destructive" isLoading={busy} onClick={() => void deleteAccount(dialog.account)} /></div></Modal>}
    {dialog?.type === 'revoke' && <Modal title="撤销密钥" onClose={() => setDialog(null)}><div className="modal-scroll"><p>确认撤销 <strong>{dialog.key.name}</strong>？该密钥将立即无法访问代理。</p></div><div className="modal-footer"><Button label="取消" variant="secondary" onClick={() => setDialog(null)} /><Button label="撤销密钥" variant="destructive" isLoading={busy} onClick={() => void revoke(dialog.key)} /></div></Modal>}
    {dialog?.type === 'rotate' && <Modal title="轮换密钥" onClose={() => setDialog(null)}><div className="modal-scroll"><p>确认轮换 <strong>{dialog.key.name}</strong>？旧密钥会立即失效；额度和累计用量保留。</p></div><div className="modal-footer"><Button label="取消" variant="secondary" onClick={() => setDialog(null)} /><Button label="轮换密钥" variant="primary" isLoading={busy} onClick={() => void rotate(dialog.key)} /></div></Modal>}
    {dialog?.type === 'reconcile' && <ReconcileModal item={dialog.key} accounts={accounts} busy={busy} error={error} onClose={() => setDialog(null)} onSave={(charged, opus, byAccount) => reconcile(dialog.key, charged, opus, byAccount)} />}
    {dialog?.type === 'charge-pending' && <Modal title="确认全部计费" onClose={() => { if (!busy) setDialog(null) }}><div className="modal-scroll"><p>开启后，所有密钥已有的待核对 Anlas 和 Opus 预留将立即提交为本地计费，之后未确认的请求也会按预留计费。</p><p><strong>已提交的待核对状态无法恢复，关闭此设置也不能撤销。</strong>如需核实实际扣费，请先在密钥管理中逐项核对。</p>{error && <div className="form-error" role="alert">{error}</div>}</div><div className="modal-footer"><Button label="取消" variant="secondary" isDisabled={busy} onClick={() => setDialog(null)} /><Button label="确认全部计费并开启" variant="destructive" isLoading={busy} onClick={() => void changeSettings({ charge_pending_as_spent: true })} /></div></Modal>}
    {dialog?.type === 'reveal' && <SecretDialog secret={dialog.key} name={dialog.name} onClose={() => setDialog(null)} />}
  </div>
}

function SecretDialog({ secret, name, onClose }: { secret: string; name: string; onClose: () => void }) {
  const [copied, setCopied] = useState(false)
  const [error, setError] = useState('')
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(secret)
      setCopied(true)
      setError('')
    } catch { setError('复制失败，请手动选择密钥。') }
  }
  return <Modal title="客户端密钥" onClose={onClose}><div className="modal-scroll"><p><strong>{name}</strong> 的客户端密钥</p><div className="secret-line"><code>{secret}</code><IconAction label={copied ? '已复制' : '复制密钥'} icon={copied ? <Check size={17} /> : <Copy size={17} />} onClick={() => void copy()} /></div>{error && <p className="form-error" role="alert">{error}</p>}</div><div className="modal-footer"><Button label="完成" variant="primary" onClick={onClose} /></div></Modal>
}

function ReconcileModal({ item, accounts, busy, error, onSave, onClose }: { item: ClientKey; accounts: Account[]; busy: boolean; error: string | null; onSave: (charged: number, opus: number, byAccount?: Record<string, number>) => Promise<void>; onClose: () => void }) {
  const [charged, setCharged] = useState(item.pending_anlas)
  const pendingByAccount = Object.entries(item.opus_pending_by_account ?? {})
  const unknownPending = Math.max(0, item.opus_pending_images - pendingByAccount.reduce((sum, [, count]) => sum + count, 0))
  const [byAccount, setByAccount] = useState<Record<string, number>>(item.opus_pending_by_account ?? {})
  const [unknownCharged, setUnknownCharged] = useState(unknownPending)
  const [legacyOpus, setLegacyOpus] = useState(item.opus_pending_images)
  const opus = pendingByAccount.length ? Object.values(byAccount).reduce((sum, count) => sum + count, 0) + unknownCharged : legacyOpus
  return <Modal title={`核对 ${item.name}`} subtitle="确认异常或中断请求的实际扣费" onClose={onClose}>
    <form className="modal-form" onSubmit={(event) => { event.preventDefault(); void onSave(charged, opus, pendingByAccount.length ? byAccount : undefined) }}>
      <div className="modal-scroll">
        <div className="reconcile-summary"><span>待核对 Anlas <strong>{fmt(item.pending_anlas)}</strong></span><span>待核对 Opus <strong>{fmt(item.opus_pending_images)}</strong></span></div>
        <div className="field"><label htmlFor="charged-anlas">实际计入 Anlas</label><NumberInput id="charged-anlas" min="0" max="1000000000" step="1" value={charged} onChange={(value) => setCharged(value)} required /></div>
        {pendingByAccount.length ? <>
          {pendingByAccount.map(([accountID, count]) => <div className="field" key={accountID}><label htmlFor={`charged-opus-${accountID}`}>{accounts.find((account) => account.id === accountID)?.name ?? accountID} 实际计入 Opus（待核对 {fmt(count)}）</label><NumberInput id={`charged-opus-${accountID}`} min="0" max={count} step="1" value={byAccount[accountID] ?? 0} onChange={(value) => setByAccount((current) => ({ ...current, [accountID]: value }))} required /></div>)}
          {unknownPending > 0 && <div className="field"><label htmlFor="charged-opus-unknown">旧记录实际计入 Opus（待核对 {fmt(unknownPending)}）</label><NumberInput id="charged-opus-unknown" min="0" max={unknownPending} step="1" value={unknownCharged} onChange={(value) => setUnknownCharged(value)} required /></div>}
        </> : <div className="field"><label htmlFor="charged-opus">实际计入 Opus 次数</label><NumberInput id="charged-opus" min="0" max="10000000" step="1" value={legacyOpus} onChange={(value) => setLegacyOpus(value)} required /></div>}
        {error && <div className="form-error" role="alert">{error}</div>}
      </div>
      <div className="modal-footer"><Button label="取消" variant="secondary" onClick={onClose} /><Button label="确认核对" variant="primary" type="submit" isLoading={busy} /></div>
    </form>
  </Modal>
}
