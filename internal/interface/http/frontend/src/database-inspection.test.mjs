import test from 'node:test'
import assert from 'node:assert/strict'
import { inspectionHistoryDataURL, inspectionHistoryRecordFromTasks, inspectionSummary } from './database-inspection.js'

test('builds an Excel export URL for a retained inspection record', () => {
  assert.equal(
    inspectionHistoryDataURL({ task_ids: ['inspection-1', 'inspection-2'] }),
    '/api/v1/tasks/database-inspection/data?task_ids=inspection-1%2Cinspection-2'
  )
})

test('rebuilds retained inspection history from legacy task detail APIs', () => {
  const record = inspectionHistoryRecordFromTasks(
    {
      ID: 'batch-1', Type: 'batch_operation', Status: 'success', ProgressPercent: 100,
      SpecJSON: { operation: 'cluster_automation', target: 'Demo01' }, CreatedAt: '2026-08-05T10:00:00Z'
    },
    [{ ID: 'inspection-1', Type: 'exec', SpecJSON: { operation: 'database_deep_inspection' } }],
    { ready: true, failed: 0, targets: [{ cluster: 'Demo01', status: 'success', score: 92, passed: 10, warnings: 2, critical: 1 }] }
  )
  assert.equal(record.id, 'batch-1')
  assert.equal(record.level, 'deep')
  assert.deepEqual(record.task_ids, ['inspection-1'])
  assert.equal(record.average_score, 92)
  assert.equal(record.warnings, 2)
  assert.deepEqual(record.clusters, ['Demo01'])
})

test('cluster summary excludes failed instances from the average and aggregates checks', () => {
  assert.deepEqual(inspectionSummary([
    { status: 'success', score: 80, passed: 5, warnings: 2 },
    { status: 'success', score: 94, passed: 7, critical: 1 },
    { status: 'failed', score: 100 }
  ]), { completed: 2, score: 87, pass: 12, warning: 2, critical: 1, information: 0 })
  assert.equal(inspectionSummary([{ status: 'failed' }]).score, '—')
})

import { matchesInspection, inspectionHistoryReportURL } from './database-inspection.js'
test('retained Word report and combined filters cover secondary targets',()=>{
 const rec={ready:true,created_at:'2026-12-25T12:00:00',level:'deep',critical:2,task_ids:['a','b'],targets:[{machine:'DB1'},{machine:'DB2',ip:'10.2.0.2',port:3306}]}
 assert.equal(inspectionHistoryReportURL(rec),'/api/v1/tasks/database-inspection/report?task_ids=a%2Cb')
 assert.ok(matchesInspection(rec,{keyword:'db2',risk:'critical',status:'success',from:'2026-12-25',to:'2026-12-25'}))
 for(const f of [{from:'2026-12-26'},{to:'2026-12-24'},{level:'standard'},{risk:'warnings'},{status:'failed'}])assert.ok(!matchesInspection(rec,f))
})
