import test from 'node:test'
import assert from 'node:assert/strict'
import { canOpenPage, filterNavigation } from './console-navigation.js'

const groups = [
  { title: '资源与集群', items: [{ id: 'machines', label: '机器与凭证' }, { id: 'agents', label: 'Agent 管理' }] },
  { title: '平台管理', items: [{ id: 'accounts', label: '平台账号', adminOnly: true }] }
]
const ids = (query, admin = false, allowed = () => true) =>
  filterNavigation(groups, query, admin, allowed).flatMap(group => group.items.map(item => item.id))

test('menu search matches group, label and English identifier without mutating navigation', () => {
  assert.deepEqual(ids(' 集群 '), ['machines', 'agents'])
  assert.deepEqual(ids('凭证'), ['machines'])
  assert.deepEqual(ids('AGENTS'), ['agents'])
  assert.deepEqual(ids('unknown'), [])
  assert.deepEqual(ids('', true), ['machines', 'agents', 'accounts'])
})

test('menu search preserves account and permission restrictions even for exact matches', () => {
  assert.deepEqual(ids('平台账号'), [])
  assert.deepEqual(ids('accounts', true, () => false), [])
  assert.deepEqual(ids('资源', false, id => id === 'agents'), ['agents'])
})

test('manual links require the target permission, including pages outside the sidebar', () => {
  const reader = { permissions: ['overview.view', 'accounts.manage'] }
  assert.equal(canOpenPage('manual', reader), true)
  for (const id of ['mysql', 'machines', 'accounts', 'manager']) {
    assert.equal(canOpenPage(id, reader), false)
  }
  assert.equal(canOpenPage('mysql', { permissions: ['database.manage'] }), true)
  assert.equal(canOpenPage('accounts', { permissions: ['*'] }), false)
  assert.equal(canOpenPage('accounts', { role: 'admin' }), true)
  assert.equal(canOpenPage('unknown', { role: 'admin' }), false)
})

test('rendered manual hides machine onboarding for an overview-only account', async () => {
  const { createSSRApp } = await import('vue')
  const { renderToString } = await import('vue/server-renderer')
  const { UserManual } = await import('./documentation.js')
  const render = permissions => renderToString(createSSRApp(UserManual, {
    canNavigate: id => canOpenPage(id, { permissions })
  }))
  assert.doesNotMatch(await render(['overview.view']), />开始纳管机器<\/button>/)
  assert.match(await render(['overview.view', 'resources.manage']), />开始纳管机器<\/button>/)
})
