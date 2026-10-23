import { useCallback, useEffect, useState } from 'react'

export const viewLabels = { overview: '概览', queue: '任务队列', accounts: '账号管理', keys: '密钥管理', usage: '用量统计', archive: '生成图库', logs: '请求日志', settings: '配置' }
export type View = keyof typeof viewLabels
export type UpdateParams = (params: URLSearchParams, replace?: boolean) => void

export function routeHref(view: View, params = new URLSearchParams()) {
  const query = params.toString()
  return `#/${view}${query ? `?${query}` : ''}`
}

function readRoute() {
  const [path, query = ''] = window.location.hash.slice(1).split('?')
  const name = path.replace(/^\//, '')
  const view: View = Object.hasOwn(viewLabels, name) ? name as View : 'overview'
  return { view, params: new URLSearchParams(query) }
}

// Hash routes work for both the Go-served console and static hosting, without
// requiring the static host to rewrite application paths.
export function useRoute() {
  const [route, setRoute] = useState(readRoute)
  useEffect(() => {
    if (!window.location.hash) window.history.replaceState(null, '', routeHref('overview'))
    const update = () => setRoute(readRoute())
    window.addEventListener('hashchange', update)
    return () => { window.removeEventListener('hashchange', update) }
  }, [])
  const navigate = useCallback((view: View) => {
    const href = routeHref(view)
    if (window.location.hash !== href) window.history.pushState(null, '', href)
    setRoute(readRoute())
  }, [])
  const updateParams: UpdateParams = useCallback((params, replace = false) => {
    const href = routeHref(readRoute().view, params)
    if (window.location.hash !== href) {
      if (replace) window.history.replaceState(null, '', href)
      else window.history.pushState(null, '', href)
      setRoute(readRoute())
    }
  }, [])
  return { ...route, navigate, updateParams }
}
