import test from 'node:test'
import assert from 'node:assert/strict'
import { mergeTaskSummary } from './task-state-sync.js'

test('task detail terminal state replaces the stale list summary', () => {
  const items = [
    { ID: 'task-install', Status: 'failed', ProgressPercent: 80, CurrentStep: 'install_pt_tools' },
    { ID: 'task-other', Status: 'running', ProgressPercent: 50 }
  ]
  const detail = {
    task: {
      ID: 'task-install',
      Status: 'success',
      ProgressPercent: 100,
      CurrentStep: 'setup_agent_collect_config',
      FinishedAt: '2026-07-28T07:40:48Z'
    }
  }

  const updated = mergeTaskSummary(items, detail)

  assert.deepEqual(updated[0], {
    ID: 'task-install',
    Status: 'success',
    ProgressPercent: 100,
    CurrentStep: 'setup_agent_collect_config',
    FinishedAt: '2026-07-28T07:40:48Z'
  })
  assert.equal(updated[1], items[1])
})

import { taskPageAfterLoad, taskTiming } from './task-state-sync.js'

test('task paging tracks the last existing page after cleanup', () => {
  assert.equal(taskPageAfterLoad(4, 20, 40), 2)
  assert.equal(taskPageAfterLoad(2, 20, 0), 1)
  assert.equal(taskPageAfterLoad(1, 20, 23), 1)
})

test('queued jobs show wait time and completed jobs never keep counting', () => {
  const now = Date.parse('2026-12-23T12:01:00Z')
  const job = { created_at: '2026-12-23T12:00:00Z', status: 'pending' }
  assert.equal(taskTiming(job, now), '已等待 1 分 0 秒')
  assert.equal(taskTiming({ ...job, status:'failed' }, now), '—')
  assert.equal(taskTiming({ ...job, status:'failed', finished_at:'2026-12-23T12:00:03Z' }, now), '3 秒')
})
