import type { ReactNode } from 'react'

export type ResourceState = { ready: boolean; loading: boolean; error: string | null }

export function DataState({ state, label, onRetry, children }: { state: ResourceState; label: string; onRetry: () => void; children: ReactNode }) {
  return <>
    {state.error && <div className="inline-alert page-alert" role="alert">{label}加载失败：{state.error}{state.ready && '（保留上次成功的数据）'}<button type="button" className="text-link" onClick={onRetry}>重试</button></div>}
    {state.ready ? children : !state.error && <div className="empty-state" role="status">正在加载{label}…</div>}
  </>
}
