import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
const source = readFileSync(new URL('./main.js', import.meta.url), 'utf8')
const start = source.indexOf('function upgradeAgentSelectable(agent)')
const end = source.indexOf('function upgradeCurrentPageSelected()', start)
const select = new Function('upgradeAgentRelation', 'state', `${source.slice(start,end)};return upgradeAgentSelectable`)(a => a.relation, x => String(x || '').toLowerCase())
test('SSH upgrades accept offline and degraded agents but reject busy and non-upgrade targets', () => {
  for (const heartbeat of ['OFFLINE', 'DEGRADED', 'ONLINE']) assert.equal(select({relation:'upgrade', install_state:'error', heartbeat_state:heartbeat}), true)
  assert.equal(select({relation:'upgrade', install_state:'installing'}), false)
  assert.equal(select({relation:'upgrade', install_state:'-'}), false)
  for (const relation of ['current','downgrade','unknown']) assert.equal(select({relation,install_state:'online'}), false)
})

import {compatibleAgentPackage,installationSources} from './agent-packages.js'
test('architecture, pinned new installs and available package are independent',()=>{
 const a={arch:'amd64',version:'V1',name:'old',sha256:'x'},b={...a,version:'V2',name:'new'},c={...b,arch:'arm64',name:'arm'}
 const cmp=(a,b)=>a.localeCompare(b)
 assert.equal(compatibleAgentPackage({arch:'aarch64'},b,[a,b]),false)
 assert.equal(compatibleAgentPackage({arch:'aarch64'},b,[a,b,c]),c)
 assert.equal(compatibleAgentPackage({},b,[a,b,c]),null)
 assert.equal(installationSources([a,b],{},cmp)[0].pkg,b)
 assert.equal(installationSources([a,b],{x86_64:a},cmp)[0].pkg,a)
 assert.ok(installationSources([b],{x86_64:a},cmp)[0].missing)
})
