export function taskSummaryFromDetail(detail) {
  return detail?.task || detail?.Task || null
}

export function mergeTaskSummary(items, detail) {
  const task = taskSummaryFromDetail(detail)
  const taskID = task?.ID || task?.id
  if (!taskID || !Array.isArray(items)) return Array.isArray(items) ? items : []
  return items.map(item => {
    const itemID = item?.ID || item?.id
    return itemID === taskID ? { ...item, ...task } : item
  })
}

export function taskTiming(item, now) {
  const created = Date.parse(item.CreatedAt || item.created_at)
  const start = Date.parse(item.StartedAt || item.started_at)
  const finish = Date.parse(item.FinishedAt || item.finished_at)
  const pending = (item.Status || item.status) === 'pending'
  const end = Number.isFinite(finish) ? finish : ['pending', 'sent', 'running'].includes(item.Status || item.status) ? now : NaN
  const ms = end - (Number.isFinite(start) ? start : created)
  if (!Number.isFinite(ms) || ms < 0) return '—'
  const seconds = Math.floor(ms / 1000)
  const value = seconds < 1 ? '< 1 秒' : seconds < 60 ? seconds + ' 秒' :
    seconds < 3600 ? Math.floor(seconds / 60) + ' 分 ' + seconds % 60 + ' 秒' :
    seconds < 86400 ? Math.floor(seconds / 3600) + ' 时 ' + Math.floor(seconds % 3600 / 60) + ' 分' :
    Math.floor(seconds / 86400) + ' 天 ' + Math.floor(seconds % 86400 / 3600) + ' 时'
  return (pending ? '已等待 ' : '') + value
}

export function taskPageAfterLoad(page, size, total) {
  return Math.max(1, Math.min(page, Math.ceil(total / size)))
}
