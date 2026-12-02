import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Button } from '@astryxdesign/core/Button'
import { Activity, AlertCircle, Download, RefreshCw, Trash2, TrendingDown, TrendingUp } from 'lucide-react'
import { api, ApiError, type Account, type PlanaPointsHistory, type PlanaPointsRecord } from './api'
import { useAutoRefresh } from './useAutoRefresh'

type DirectionFilter = 'all' | 'increase' | 'decrease' | 'changed'

const triggerLabels: Record<string, string> = {
  baseline: '初始基线',
  post_generation: '生图后采样',
  poll: '面板轮询',
  manual: '手动刷新',
  request: '请求刷新',
}

function fmtPoints(value: number) {
  return Number.isInteger(value) ? String(value) : value.toFixed(3).replace(/\.?0+$/, '')
}

function fmtSignedPoints(value: number) {
  if (value > 0) return `+${fmtPoints(value)}`
  if (value < 0) return `-${fmtPoints(Math.abs(value))}`
  return '0'
}

function fmtSignedYuan(value: number) {
  if (value > 0) return `+¥${value.toFixed(2)}`
  if (value < 0) return `-¥${Math.abs(value).toFixed(2)}`
  return '¥0.00'
}

function csvCell(value: string | number | undefined) {
  const text = value === undefined ? '' : String(value)
  return /[",\n\r]/.test(text) ? `"${text.replaceAll('"', '""')}"` : text
}

function exportPlanaJSON(history: PlanaPointsHistory) {
  const url = URL.createObjectURL(new Blob([JSON.stringify(history, null, 2)], { type: 'application/json' }))
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = `plana-points-history-${new Date().toISOString().replaceAll(':', '-')}.json`
  anchor.click()
  URL.revokeObjectURL(url)
}

function exportPlanaCSV(items: PlanaPointsRecord[]) {
  const header = [
    'recorded_at', 'account_name', 'trigger', 'points_before', 'points_after', 'points_delta',
    'wallet_before', 'wallet_after', 'wallet_delta',
    'generations_since', 'images_since', 'opus_since', 'anlas_since', 'formula_since',
    'last_key_name', 'last_route', 'last_model', 'last_header_points', 'last_price_yuan', 'last_request_id',
  ]
  const rows = items.map((item) => [
    item.recorded_at, item.account_name, item.trigger,
    item.points_before, item.points_after, item.points_delta,
    item.wallet_before, item.wallet_after, item.wallet_delta,
    item.generations_since, item.images_since, item.opus_since, item.anlas_since, item.formula_since,
    item.last_key_name, item.last_route, item.last_model, item.last_header_points, item.last_price_yuan, item.last_request_id,
  ].map(csvCell).join(','))
  const csv = '\ufeff' + [header.join(','), ...rows].join('\n')
  const url = URL.createObjectURL(new Blob([csv], { type: 'text/csv;charset=utf-8' }))
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = `plana-points-history-${new Date().toISOString().replaceAll(':', '-')}.csv`
  anchor.click()
  URL.revokeObjectURL(url)
}

export function PlanaPointsPanel({ adminKey, accounts, onAuthFailure }: { adminKey: string; accounts: Account[]; onAuthFailure: () => void }) {
  const planaAccounts = useMemo(() => accounts.filter((account) => account.provider === 'plana'), [accounts])
  const [accountID, setAccountID] = useState('')
  const [direction, setDirection] = useState<DirectionFilter>('all')
  const [history, setHistory] = useState<PlanaPointsHistory | null>(null)
  const [loading, setLoading] = useState(false)
  const [clearing, setClearing] = useState(false)
  const [error, setError] = useState('')
  const requestNumber = useRef(0)
  const inFlight = useRef(0)

  const load = useCallback(async (background = false) => {
    if (background && inFlight.current > 0) return
    const request = ++requestNumber.current
    ++inFlight.current
    if (!background) setLoading(true)
    try {
      const params = new URLSearchParams({ direction, limit: '200' })
      if (accountID) params.set('account_id', accountID)
      const result = await api.planaPoints(adminKey, params)
      if (request !== requestNumber.current) return
      setHistory(result)
      setError('')
    } catch (cause) {
      if (request !== requestNumber.current) return
      if (cause instanceof ApiError && cause.status === 401) onAuthFailure()
      else setError(cause instanceof Error ? cause.message : 'Plana 点数记录加载失败')
    } finally {
      --inFlight.current
      if (request === requestNumber.current) setLoading(false)
    }
  }, [accountID, adminKey, direction, onAuthFailure])

  useEffect(() => {
    void load()
    return () => { ++requestNumber.current }
  }, [load])

  const refresh = useCallback(() => load(true), [load])
  useAutoRefresh(refresh, !clearing, 10000, false)

  const clear = async () => {
    setClearing(true)
    try {
      await api.clearPlanaPoints(adminKey)
      await load()
    } catch (cause) {
      if (cause instanceof ApiError && cause.status === 401) onAuthFailure()
      else setError(cause instanceof Error ? cause.message : '清空 Plana 点数记录失败')
    } finally {
      setClearing(false)
    }
  }

  const summary = history?.summary
  const items = history?.items ?? []

  return <section className="page-section">
    <div className="section-heading">
      <div>
        <span className="eyebrow">PLANA POINTS LOG</span>
        <h2>Plana 上游点数波动统计</h2>
      </div>
      <div className="plana-points-toolbar">
        {planaAccounts.length > 1 && (
          <select aria-label="筛选 Plana 账号" className="plana-account-select" value={accountID} onChange={(event) => setAccountID(event.target.value)}>
            <option value="">全部 Plana 账号</option>
            {planaAccounts.map((account) => <option key={account.id} value={account.id}>{account.name}</option>)}
          </select>
        )}
        <div className="segmented" role="group" aria-label="变化方向">
          {([['all', '全部'], ['increase', '仅增长'], ['decrease', '仅减少'], ['changed', '仅有变化']] as const).map(([id, label]) => (
            <button type="button" key={id} aria-pressed={direction === id} className={direction === id ? 'active' : ''} onClick={() => setDirection(id)}>{label}</button>
          ))}
        </div>
        <Button label="刷新" variant="secondary" size="sm" icon={<RefreshCw size={14} />} isLoading={loading} onClick={() => void load()} />
        <Button label="导出 JSON" variant="secondary" size="sm" icon={<Download size={14} />} isDisabled={!history || !items.length} onClick={() => history && exportPlanaJSON(history)} />
        <Button label="导出 CSV" variant="secondary" size="sm" icon={<Download size={14} />} isDisabled={!items.length} onClick={() => exportPlanaCSV(items)} />
        <Button label="清空记录" variant="secondary" size="sm" icon={<Trash2 size={14} />} isLoading={clearing} isDisabled={!summary?.total_records} onClick={() => { if (window.confirm('清空 Plana 点数波动历史记录？不会影响本地密钥用量统计。')) void clear() }} />
      </div>
    </div>

    {error && <div role="alert" className="inline-alert error"><span className="alert-body"><AlertCircle size={15} /><span>{error}</span></span></div>}

    {summary && (
      <div className="metric-grid plana-points-metrics">
        <div className="metric">
          <div className="metric-top"><span className="metric-icon green"><TrendingUp size={18} /></span><span className="metric-label">累计增长点数</span></div>
          <strong>{summary.increase_count > 0 ? `+${fmtPoints(summary.total_increase_points)}` : '0'}</strong>
          <span className="metric-detail">
            {summary.increase_count} 次增长
            {summary.increase_count > 0 ? ` · 均 +${fmtPoints(summary.avg_increase_points)}${summary.min_increase_points !== undefined && summary.max_increase_points !== undefined ? `（+${fmtPoints(summary.min_increase_points)} ~ +${fmtPoints(summary.max_increase_points)}）` : ''}` : ''}
            {summary.idle_increase_count > 0 ? ` · 无生图增长 ${summary.idle_increase_count} 次 (+${fmtPoints(summary.idle_increase_points)})` : ''}
          </span>
        </div>
        <div className="metric">
          <div className="metric-top"><span className="metric-icon orange"><TrendingDown size={18} /></span><span className="metric-label">累计消耗 / 减少</span></div>
          <strong>{summary.decrease_count > 0 ? `-${fmtPoints(summary.total_decrease_points)}` : '0'}</strong>
          <span className="metric-detail">
            {summary.decrease_count} 次减少
            {summary.decrease_count > 0 ? ` · 均 -${fmtPoints(summary.avg_decrease_points)}` : ''}
            {summary.total_wallet_delta_yuan !== 0 ? ` · 钱包净变 ${fmtSignedYuan(summary.total_wallet_delta_yuan)}` : ''}
          </span>
        </div>
        <div className="metric">
          <div className="metric-top"><span className="metric-icon blue"><Activity size={18} /></span><span className="metric-label">净变化 / 最新快照</span></div>
          <strong>{fmtSignedPoints(summary.net_delta_points)}</strong>
          <span className="metric-detail">
            {summary.latest_points !== undefined ? `最新 ${fmtPoints(summary.latest_points)} 点` : '暂无快照'}
            {' · '}共 {summary.total_records} 条（基线 {summary.baseline_count}）
          </span>
        </div>
        <div className="metric">
          <div className="metric-top"><span className="metric-icon purple"><Activity size={18} /></span><span className="metric-label">期间关联生成</span></div>
          <strong>{summary.total_generations_observed} 次</strong>
          <span className="metric-detail">{summary.total_images_observed} 张图片 · Opus {summary.total_opus_observed} 次 · 预算 {summary.total_anlas_observed} 点</span>
        </div>
      </div>
    )}

    <div className="surface-card table-card">
      <div className="table-scroll">
        <table className="data-table">
          <thead>
            <tr>
              <th>时间 / 触发</th>
              <th>账号 / 最近关联请求</th>
              <th>点数变化</th>
              <th>期间生成</th>
              <th>钱包与响应头</th>
            </tr>
          </thead>
          <tbody>
            {items.map((item) => {
              const deltaClass = item.points_before === undefined ? 'delta-zero' : item.points_delta > 0 ? 'delta-pos' : item.points_delta < 0 ? 'delta-neg' : 'delta-zero'
              return (
                <tr key={item.id}>
                  <td>
                    <strong>{new Date(item.recorded_at).toLocaleString('zh-CN')}</strong>
                    <small>{triggerLabels[item.trigger] || item.trigger}</small>
                  </td>
                  <td>
                    <strong>{item.account_name}</strong>
                    <small>{item.last_key_name ? `${item.last_key_name} · ${item.last_model || item.last_route || ''}` : '期间无代理生成请求'}</small>
                  </td>
                  <td>
                    <span className={`plana-delta-pill ${deltaClass}`}>
                      {item.points_before === undefined ? '基线' : fmtSignedPoints(item.points_delta)}
                    </span>
                    <small>
                      {item.points_before === undefined
                        ? `当前 ${fmtPoints(item.points_after)} 点`
                        : `${fmtPoints(item.points_before)} → ${fmtPoints(item.points_after)} 点`}
                    </small>
                  </td>
                  <td>
                    <strong>{item.generations_since > 0 ? `${item.generations_since} 次 / ${item.images_since} 张` : '0 次'}</strong>
                    <small>Opus {item.opus_since} · 预算 {item.anlas_since} · 公式 {item.formula_since}</small>
                  </td>
                  <td>
                    <strong>{item.wallet_after !== undefined ? `¥${item.wallet_after.toFixed(2)}` : '—'}{item.wallet_delta !== undefined && item.wallet_delta !== 0 ? ` (${fmtSignedYuan(item.wallet_delta)})` : ''}</strong>
                    <small>
                      {item.last_header_points !== undefined ? `头点数 ${fmtPoints(item.last_header_points)}` : '无头点数'}
                      {item.last_price_yuan !== undefined ? ` · 单价 ¥${item.last_price_yuan.toFixed(2)}` : ''}
                    </small>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
      {!items.length && (
        <div className="empty-state">
          {loading ? '正在加载 Plana 点数记录…' : '暂无 Plana 点数变化记录；Plana 账号生图或刷新额度后会自动统计并写入变化流水。'}
        </div>
      )}
    </div>
  </section>
}
