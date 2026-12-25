import { computed, ref, watch } from 'vue/dist/vue.esm-bundler.js'

export default {
  props: ['overview', 'component', 'request', 'compare'],
  setup(props) {
    const server = ref('')
    const busy = ref('')
    const message = ref('')
    const failed = ref(false)
    const source = computed(() => props.overview.release || {})
    watch(() => source.value.server, value => { server.value = value || '' }, { immediate: true })
    const items = computed(() => (source.value.catalog?.items || []).filter(a =>
      a.component === props.component && (a.component === 'agent' || a.os + '/' + a.arch === source.value.platform)
    ).map(a => {
      const local = props.overview[a.component + '_packages']?.find(p => p.name === a.name)
      const count = (props.overview.agent_versions || []).reduce((n, v) => n + (props.compare(v.version, a.version) === -1 ? v.count : 0), 0)
      const relation = props.compare(props.overview.manager_version, a.version)
      const status = a.component === 'agent' ? count + ' 台版本较低' : ({ '-1': '可升级', 0: '已是最新', 1: '本机版本更高' }[relation] || '版本未知')
      return { ...a, status, local, disabled: !!local || (a.component === 'manager' && relation !== -1) }
    }))
    async function run(action, name = '') {
      busy.value = name || action
      message.value = ''
      failed.value = false
      try {
        await props.request({ action, server: server.value, name })
        message.value = action === 'download' ? '校验通过，已选中安装包。请在下方确认升级。' : action === 'configure' ? '已保存更新源' : '已检查最新版本'
      } catch (e) {
        failed.value = true
        message.value = e.message
      } finally { busy.value = '' }
    }
    return { server, busy, message, failed, source, items, run }
  },
  template: `
    <section class="release-feed" v-if="source.server">
      <div class="release-line">
        <strong>在线版本</strong>
        <span>{{ source.push ? '推送已连接' : '推送未连接' }} · 每 4 小时检查</span>
        <span v-if="source.checked">上次成功 {{ new Date(source.checked).toLocaleString() }}</span>
        <button type="button" class="secondary" :disabled="!!busy" @click="run('check')">{{ busy === 'check' ? '检查中…' : '检查更新' }}</button>
      </div>
      <details><summary>更新源 · {{ source.server }}</summary>
        <form class="release-line" @submit.prevent="run('configure')">
          <input v-model.trim="server" aria-label="更新服务地址" placeholder="IP 或域名，留空恢复默认地址">
          <button class="secondary" :disabled="!!busy">保存地址</button>
        </form>
      </details>
      <p v-if="source.error" role="alert">检查失败，保留上次成功结果。{{ source.error }}</p>
      <p v-if="source.checked && !items.length">暂无匹配平台的版本</p>
      <div class="release-line" v-for="a in items" :key="a.name">
        <b>{{ a.version }}</b><span>{{ a.os }} / {{ a.arch }}</span><span>{{ (a.size / 1048576).toFixed(1) }} MB</span>
        <span>{{ a.status }}</span>
        <button type="button" class="secondary" :disabled="!!busy || a.disabled" @click="run('download', a.name)">
          {{ a.local ? (a.local.sha256 === a.sha256 ? '已入库' : '同名文件校验值不同') : busy === a.name ? '下载校验中…' : '下载并选用' }}
        </button>
      </div>
      <p v-if="message" :role="failed ? 'alert' : 'status'">{{ message }}</p>
    </section>`
}
