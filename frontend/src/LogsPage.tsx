import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import { Button } from '@astryxdesign/core/Button'
import { Dialog } from '@astryxdesign/core/Dialog'
import { AlertCircle, Copy, Download, Eye, RefreshCw, Search, Trash2, X } from 'lucide-react'
import { api, ApiError, type Account, type ClientKey, type RequestLog, type RequestLogList, type RequestLogStats } from './api'
import { useAutoRefresh } from './useAutoRefresh'
import type { UpdateParams } from './navigation'

type Filters = { key: string; account: string; route: string; status: string; query: string; from: string; to: string; errors: boolean }
const emptyFilters: Filters = { key: '', account: '', route: '', status: '', query: '', from: '', to: '', errors: false }
const filterNames = { key: 'key_id', account: 'account_id', route: 'route', status: 'status', query: 'q', from: 'from', to: 'to' } as const
function readFilters(params: URLSearchParams): Filters {
  const filters = { ...emptyFilters, errors: params.get('errors_only') === 'true' }
  for (const [name, param] of Object.entries(filterNames)) filters[name as keyof typeof filterNames] = params.get(param) ?? ''
  for (const name of ['from', 'to'] as const) if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(?::\d{2})?$/.test(filters[name]) || !Number.isFinite(new Date(filters[name]).getTime())) filters[name] = ''
  return filters
}
function filterParams(filters: Filters) {
  const params = new URLSearchParams()
  for (const [name, param] of Object.entries(filterNames)) if (filters[name as keyof typeof filterNames]) params.set(param, filters[name as keyof typeof filterNames])
  if (filters.errors) params.set('errors_only', 'true')
  return params
}
const outcomeNames: Record<string, string> = { success: '成功', rejected: '拒绝', uncertain: '结果未确认' }
const billingNames: Record<string, string> = { not_reserved: '未预留', pending: '待核对', charged: '计入预算', charged_uncertain: '未确认 · 已计费', refunded: '已退还预留', accounting_failed: '记账失败' }
const sourceNames: Record<string, string> = { proxy: '代理', upstream: '上游', accounting: '记账' }
const remaining = (value: number) => value === -1 ? '不限' : String(value)

async function copyDetails(entry: RequestLog) {
  const text = JSON.stringify(entry, null, 2)
  if (navigator.clipboard) { await navigator.clipboard.writeText(text); return }
  const field = document.createElement('textarea')
  field.value = text
  field.style.position = 'fixed'
  field.style.opacity = '0'
  document.body.appendChild(field)
  try { field.select(); if (!document.execCommand('copy')) throw new Error('Copy unavailable') }
  finally { field.remove() }
}

function exportLogs(items: RequestLog[]) {
  const url = URL.createObjectURL(new Blob([JSON.stringify(items, null, 2)], { type: 'application/json' }))
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = `request-logs-${new Date().toISOString().replaceAll(':', '-')}.json`
  anchor.click()
  URL.revokeObjectURL(url)
}

function LogDetails({ entry, onClose }: { entry: RequestLog; onClose: () => void }) {
  const [copyError, setCopyError] = useState('')
  const [copied, setCopied] = useState(false)
  const sections: { title: string; items: [string, string][] }[] = [
    {
      title: '基础与路由信息',
      items: [
        ['请求 ID', entry.request_id],
        ['时间', new Date(entry.created_at).toLocaleString('zh-CN')],
        ['密钥', `${entry.key_name} (${entry.key_id})`],
        ['客户端 IP', entry.client_ip || '—'],
        ['绑定账号', entry.source_account_id],
        ['实际账号', entry.account_name ? `${entry.account_name} (${entry.account_id})` : '未选择'],
        ['请求路径', entry.route],
        ['上游主机', entry.upstream_host || '未转发'],
      ],
    },
    {
      title: '生成参数与状态',
      items: [
        ['模型 / 操作', `${entry.model || '—'} / ${entry.upscaled_enhance ? 'Enhance Max' : entry.action || '—'}`],
        ['尺寸 / steps / 张数', `${entry.width || '—'} × ${entry.height || '—'} / ${entry.steps || '—'} / ${entry.n_samples || '—'}`],
        ['传输方式', `${entry.stream ? '流式' : '普通'} / ${entry.multipart ? 'multipart' : 'JSON'}`],
        ['HTTP / 流内错误', `${entry.status} / ${entry.stream_error_code || '无'}`],
        ['错误来源', entry.error_source ? sourceNames[entry.error_source] || entry.error_source : '无'],
        ['耗时 / 排队', `${(entry.duration_ms / 1000).toFixed(2)} 秒 / ${(entry.queue_ms / 1000).toFixed(2)} 秒`],
      ],
    },
    {
      title: '预算与额度快照',
      items: [
        ['预算处理', billingNames[entry.billing_state] || entry.billing_state],
        ['预留 / 公式参考', `${entry.reserved_anlas} 点 + ${entry.reserved_opus} 次 Opus / ${entry.formula_anlas} 点`],
        ['请求时 key 剩余额度', `订阅 ${remaining(entry.key_fixed_remaining)} / 购入 ${remaining(entry.key_purchased_remaining)} / Opus ${remaining(entry.key_opus_remaining)}`],
        ...(entry.plana_points_before !== undefined || entry.plana_header_points !== undefined || entry.plana_wallet_yuan !== undefined || entry.plana_price_yuan !== undefined
          ? [[
              'Plana 上游账务',
              [
                entry.plana_points_before !== undefined ? `请求前点数 ${entry.plana_points_before}` : '',
                entry.plana_header_points !== undefined ? `响应头点数 ${entry.plana_header_points}` : '',
                entry.plana_price_yuan !== undefined ? `单价 ¥${entry.plana_price_yuan.toFixed(2)}` : '',
                entry.plana_wallet_yuan !== undefined ? `钱包 ¥${entry.plana_wallet_yuan.toFixed(2)}` : '',
              ].filter(Boolean).join(' · '),
            ] as [string, string]]
          : []),
      ],
    },
  ]

  return <Dialog isOpen onOpenChange={(open) => { if (!open) onClose() }} width="min(96vw, 880px)" maxHeight="92dvh" padding={0} aria-label="请求日志详情">
    <div className="log-details-dialog">
      <div className="modal-head">
        <div className="log-modal-title">
          <h2>请求日志详情</h2>
          <span className={`status-pill ${entry.outcome}`}>{entry.status} · {outcomeNames[entry.outcome] || entry.outcome}</span>
        </div>
        <button type="button" className="icon-action" aria-label="关闭详情" onClick={onClose}><X size={18} /></button>
      </div>
      <div className="modal-scroll log-details">
        {entry.error && <div className="log-error"><strong><AlertCircle size={14} aria-hidden="true" /> 错误信息</strong><pre>{entry.error}</pre></div>}
        {sections.map((section) => (
          <div className="log-detail-group" key={section.title}>
            <div className="form-group-label">{section.title}</div>
            <dl>{section.items.map(([name, value]) => <div key={name}><dt>{name}</dt><dd>{value}</dd></div>)}</dl>
          </div>
        ))}
        <details><summary>完整脱敏记录</summary><pre className="log-json">{JSON.stringify(entry, null, 2)}</pre></details>
        {copyError && <p role="alert" className="form-error">{copyError}</p>}
      </div>
      <div className="modal-footer">
        <Button label={copied ? '已复制' : '复制详情'} variant="secondary" icon={<Copy size={16} />} onClick={() => { void copyDetails(entry).then(() => { setCopied(true); setCopyError('') }).catch(() => setCopyError('复制失败，可以使用“导出当前页”。')) }} />
        <Button label="关闭" variant="primary" onClick={onClose} />
      </div>
    </div>
  </Dialog>
}

export function LogsPage({ params, updateParams, adminKey, keys, accounts, onAuthFailure }: { params: URLSearchParams; updateParams: UpdateParams; adminKey: string; keys: ClientKey[]; accounts: Account[]; onAuthFailure: () => void }) {
  const filters = useMemo(() => readFilters(params), [params])
  const [draft, setDraft] = useState(filters)
  const [cursors, setCursors] = useState<string[]>([''])
  const [page, setPage] = useState(0)
  const [list, setList] = useState<RequestLogList | null>(null)
  const [stats, setStats] = useState<RequestLogStats | null>(null)
  const [selected, setSelected] = useState<RequestLog | null>(null)
  const [error, setError] = useState('')
  const [statsError, setStatsError] = useState('')
  const [loading, setLoading] = useState(false)
  const [clearing, setClearing] = useState(false)
  const requestNumber = useRef(0)
  const inFlight = useRef(0)
  const cursor = cursors[page] || ''

  const load = useCallback(async (background = false) => {
    if (background && inFlight.current > 0) return
    const request = ++requestNumber.current
    ++inFlight.current
    if (!background) setLoading(true)
    try {
      const params = new URLSearchParams({ limit: '50', errors_only: String(filters.errors) })
      if (cursor) params.set('before', cursor)
      for (const [name, value] of [['key_id', filters.key], ['account_id', filters.account], ['route', filters.route], ['status', filters.status], ['q', filters.query]]) if (value) params.set(name, value)
      if (filters.from) params.set('from', new Date(filters.from).toISOString())
      if (filters.to) params.set('to', new Date(filters.to).toISOString())
      await Promise.all([
        api.logs(adminKey, params).then((logs) => {
          if (request !== requestNumber.current) return
          setList(logs)
          setError('')
        }).catch((cause) => {
          if (request !== requestNumber.current) return
          if (cause instanceof ApiError && cause.status === 401) onAuthFailure()
          else setError(cause instanceof Error ? cause.message : '日志加载失败')
        }),
        api.logStats(adminKey).then((info) => {
          if (request !== requestNumber.current) return
          setStats(info)
          setStatsError('')
        }).catch((cause) => {
          if (request !== requestNumber.current) return
          if (cause instanceof ApiError && cause.status === 401) onAuthFailure()
          else setStatsError(cause instanceof Error ? cause.message : '日志保留策略加载失败')
        }),
      ])
    } catch (cause) {
      if (request === requestNumber.current) setError(cause instanceof Error ? cause.message : '日志加载失败')
    } finally {
      --inFlight.current
      if (request === requestNumber.current) setLoading(false)
    }
  }, [adminKey, cursor, filters, onAuthFailure])

  useEffect(() => {
    setDraft(filters)
    setError('')
    setPage(0)
    setCursors([''])
    setList(null)
  }, [filters])

  useEffect(() => { void load(); return () => { ++requestNumber.current } }, [load])
  const refresh = useCallback(() => load(true), [load])
  useAutoRefresh(refresh, page === 0 && !selected && !clearing, 5000, false)

  const apply = (event: FormEvent) => {
    event.preventDefault()
    if (draft.from && draft.to && new Date(draft.from) > new Date(draft.to)) { setError('结束时间不能早于开始时间'); return }
    setPage(0)
    setCursors([''])
    updateParams(filterParams(draft))
  }
  const reset = () => { setDraft(emptyFilters); updateParams(new URLSearchParams()); setPage(0); setCursors(['']) }
  const hasFilters = Object.values(filters).some(Boolean)
  const clear = async () => {
    setClearing(true)
    try { await api.clearLogs(adminKey); setPage(0); setCursors(['']); setList({ items: [] }); await load() }
    catch (cause) { if (cause instanceof ApiError && cause.status === 401) onAuthFailure(); else setError(cause instanceof Error ? cause.message : '清空日志失败') }
    finally { setClearing(false) }
  }
  const storagePct = stats && stats.max_bytes > 0 ? Math.min(100, Math.round(stats.bytes / stats.max_bytes * 100)) : 0

  return <>
    <div className="page-intro"><div><span className="eyebrow">REQUEST LOGS</span><h1>请求日志</h1><p>查看参数、账号、错误来源和预算处理；详情可直接复制用于排查。</p></div><Button label="刷新日志" variant="secondary" icon={<RefreshCw size={17} />} isLoading={loading} onClick={() => { setPage(0); setCursors(['']); if (page === 0) void load() }} /></div>
    <section className="page-section">
      <div className="surface-card filter-card">
        <div className="log-storage">
          <div className="log-storage-meta">
            {stats ? (
              <>
                <span className={`status-badge ${stats.enabled ? 'active' : 'revoked'}`}>{stats.enabled ? '记录已开启' : '记录已关闭'}</span>
                <span className="log-storage-text">{(stats.bytes / 1048576).toFixed(2)} / {(stats.max_bytes / 1048576).toFixed(0)} MiB</span>
                <div className="mini-track log-capacity-track"><span className="blue" style={{ width: `${storagePct}%` }} /></div>
                <span className="log-storage-text">{stats.retention_days === -1 ? '不限日期' : `保留 ${stats.retention_days} 天`}</span>
              </>
            ) : <span>{statsError ? '保留策略暂不可用' : '正在加载保留策略…'}</span>}
          </div>
          <div className="log-storage-actions">
            <Button label="导出当前页" variant="secondary" size="sm" icon={<Download size={15} />} isDisabled={!list?.items.length} onClick={() => exportLogs(list?.items ?? [])} />
            <Button label="清空日志" variant="secondary" size="sm" icon={<Trash2 size={15} />} isLoading={clearing} onClick={() => { if (window.confirm('清空全部请求日志？此操作无法恢复，用量统计不会受影响。')) void clear() }} />
          </div>
        </div>
        {statsError && <p className="form-error" role="alert">保留策略加载失败：{statsError}</p>}
        {stats?.last_error && <p className="form-error" role="alert">日志写入或清理失败（{stats.failures} 次）：{stats.last_error}</p>}
        <form className="log-filters" onSubmit={apply}>
          <label>密钥<select value={draft.key} onChange={(event) => setDraft({ ...draft, key: event.target.value })}><option value="">全部密钥</option>{keys.map((key) => <option key={key.id} value={key.id}>{key.name}</option>)}</select></label>
          <label>实际账号<select value={draft.account} onChange={(event) => setDraft({ ...draft, account: event.target.value })}><option value="">全部账号</option>{accounts.map((account) => <option key={account.id} value={account.id}>{account.name}</option>)}</select></label>
          <label>HTTP 状态<select value={draft.status} onChange={(event) => setDraft({ ...draft, status: event.target.value })}><option value="">全部状态</option>{[200, 400, 402, 413, 429, 499, 500, 502, 503, 504].map((status) => <option key={status} value={status}>{status}</option>)}</select></label>
          <label>请求路径<input value={draft.route} maxLength={200} placeholder="例如 /ai/generate-image" onChange={(event) => setDraft({ ...draft, route: event.target.value })} /></label>
          <label>错误、模型或请求 ID<input value={draft.query} maxLength={200} placeholder="例如 Required: 18" onChange={(event) => setDraft({ ...draft, query: event.target.value })} /></label>
          <label>开始时间<input type="datetime-local" value={draft.from} onChange={(event) => setDraft({ ...draft, from: event.target.value })} /></label>
          <label>结束时间<input type="datetime-local" value={draft.to} onChange={(event) => setDraft({ ...draft, to: event.target.value })} /></label>
          <div className="log-filter-actions">
            <label className="check-line"><input type="checkbox" checked={draft.errors} onChange={(event) => setDraft({ ...draft, errors: event.target.checked })} />只看失败和未确认</label>
            <div className="log-filter-buttons">
              <Button label="应用筛选" type="submit" variant="primary" size="sm" icon={<Search size={14} />} />
              <Button label="重置" type="button" variant="secondary" size="sm" onClick={reset} isDisabled={!hasFilters && !Object.values(draft).some(Boolean)} />
            </div>
          </div>
        </form>
      </div>
    </section>

    {error && <div role="alert" className="inline-alert error page-alert"><span className="alert-body"><AlertCircle size={15} /><span>{error}{list && '（保留上次成功的数据）'}</span></span><button type="button" className="text-link" onClick={() => void load()}>重试</button></div>}
    {!list && !error && <div className="surface-card empty-state" role="status">正在加载请求日志…</div>}

    <section className="page-section">
      <div className="surface-card table-card">
        <div className="table-scroll">
          <table className="data-table log-table">
            <thead><tr><th>时间 / 密钥</th><th>请求 / 参数</th><th>实际账号</th><th>结果</th><th>预算 / 耗时</th><th className="actions-head">详情</th></tr></thead>
            <tbody>{list?.items.map((entry) => (
              <tr key={entry.id} className="clickable-row" onClick={(event) => { if ((event.target as HTMLElement).closest('button, a')) return; setSelected(entry) }}>
                <td><strong>{entry.key_name}</strong><small>{new Date(entry.created_at).toLocaleString('zh-CN')}</small></td>
                <td><code>{entry.route}</code><small>{entry.model || '图片工具'} · {entry.upscaled_enhance ? 'Enhance Max' : entry.action || '—'}</small><small>{entry.width && entry.height ? `${entry.width} × ${entry.height}` : '—'}{entry.steps ? ` · ${entry.steps} steps` : ''}{entry.n_samples ? ` · ${entry.n_samples} 张` : ''} · {entry.stream ? '流式' : '普通'}</small></td>
                <td><strong>{entry.account_name || '未转发'}</strong><small>{entry.upstream_host || entry.source_account_id}</small></td>
                <td>
                  <span className={`status-pill ${entry.outcome}`}>{entry.status}{entry.stream_error_code ? ` / 流内 ${entry.stream_error_code}` : ''} · {outcomeNames[entry.outcome] || entry.outcome}</span>
                  <small className="log-error-summary" title={entry.error}>{entry.error_source ? `${sourceNames[entry.error_source] || entry.error_source}：` : ''}{entry.error || '—'}</small>
                </td>
                <td>
                  <span className={entry.billing_state === 'pending' ? 'pending-text' : undefined}>{billingNames[entry.billing_state] || entry.billing_state}</span>
                  <small>
                    {entry.reserved_anlas > 0 && entry.reserved_opus > 0
                      ? `预留 ${entry.reserved_anlas} 点 + ${entry.reserved_opus} 次 Opus`
                      : entry.reserved_opus > 0
                        ? `预留 ${entry.reserved_opus} 次 Opus`
                        : `预留 ${entry.reserved_anlas} 点`}
                    {' · '}{(entry.duration_ms / 1000).toFixed(2)} 秒
                  </small>
                </td>
                <td className="actions-col"><button type="button" className="text-link" aria-label={`查看 ${entry.key_name} 的请求详情`} onClick={() => setSelected(entry)}><Eye size={15} />查看</button></td>
              </tr>
            ))}</tbody>
          </table>
        </div>
        {!error && list?.items.length === 0 && <div className="empty-state">{hasFilters ? <>没有符合当前筛选条件的日志。<button type="button" className="text-link" onClick={reset}>重置筛选</button></> : stats?.enabled === false ? '当前没有日志，记录功能已关闭。可在配置页开启请求日志。' : '暂无日志，新的生成和图片工具请求将显示在这里。'}</div>}
      </div>
      <div className="log-pagination"><button type="button" disabled={page === 0 || loading} onClick={() => setPage(page - 1)}>较新</button><span>第 {page + 1} 页{page === 0 && !selected ? ' · 自动刷新' : ''}</span><button type="button" disabled={!list?.next_cursor || loading} onClick={() => { if (list?.next_cursor) { setCursors([...cursors.slice(0, page + 1), list.next_cursor]); setPage(page + 1) } }}>较早</button></div>
    </section>
    {selected && <LogDetails key={selected.id} entry={selected} onClose={() => setSelected(null)} />}
  </>
}
