import type { ReactNode } from 'react'
import { AlertCircle, Loader2 } from 'lucide-react'
import { Button } from '@astryxdesign/core/Button'

export type ResourceState = { ready: boolean; loading: boolean; error: string | null }

export function DataState({ state, label, onRetry, children }: { state: ResourceState; label: string; onRetry: () => void; children: ReactNode }) {
  return <>
    {state.error && (
      <div className="inline-alert error page-alert" role="alert">
        <span className="alert-body"><AlertCircle size={15} aria-hidden="true" /><span>{label}加载失败：{state.error}{state.ready && '（保留上次成功的数据）'}</span></span>
        <Button label="重试" variant="secondary" size="sm" onClick={onRetry} />
      </div>
    )}
    {state.ready ? children : !state.error && (
      <div className="surface-card empty-state loading-state" role="status">
        <Loader2 size={18} className="spin" aria-hidden="true" />
        <span>正在加载{label}…</span>
      </div>
    )}
  </>
}
