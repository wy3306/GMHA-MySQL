const navigationPermissions = { overview: 'overview.view', machines: 'resources.manage', agents: 'resources.manage', clusters: 'clusters.manage', automation: 'clusters.manage', mysql: 'database.manage', packages: 'database.manage', alerts: 'alerts.manage', 'ai-automation': 'automation.manage', tasks: 'tasks.manage', manager: 'platform.manage', manual: 'overview.view', 'api-docs': 'overview.view', accounts: 'accounts.manage' }

export function canOpenPage(id, user) {
  if (!Object.hasOwn(navigationPermissions, id)) return false
  if (user?.role === 'admin') return true
  if (id === 'accounts') return false
  return !!user?.permissions?.some(permission =>
    permission === '*' || permission === navigationPermissions[id])
}

// Apply both access checks before matching titles, labels or English identifiers.
export function filterNavigation(groups, query, isAdmin, canNavigate) {
  const term = query.trim().toLowerCase()
  return groups.map(group => ({
    ...group,
    items: group.items.filter(item =>
      (!item.adminOnly || isAdmin) && canNavigate(item.id) &&
      [group.title, item.label, item.id].some(text => text.toLowerCase().includes(term)))
  })).filter(group => group.items.length)
}
