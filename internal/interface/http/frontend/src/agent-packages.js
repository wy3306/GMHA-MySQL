import {ref,computed} from 'vue/dist/vue.esm-bundler.js'

export function archName(value) {
  return ({amd64:'x86_64',arm64:'aarch64'})[value] || value
}
export function compatibleAgentPackage(agent,pkg,packages){
  const arch=archName(agent.arch)
  if(!pkg||!arch||arch==='未识别') return null
  if(archName(pkg.arch)===arch)return pkg
  return packages.find(p=>p.version===pkg.version&&archName(p.arch)===arch)||false
}
export function installationSources(packages,pins,compare){
  return ['x86_64','aarch64'].map(arch=>{
    const pin=pins?.[arch]
    const list=packages.filter(p=>archName(p.arch)===arch&&compare(p.version,p.version)===0)
    const best=list.reduce((a,b)=>!a||compare(a.version,b.version)<0?b:a,null)
    const pkg=pin?list.find(p=>p.name===pin.name&&p.version===pin.version&&p.sha256===pin.sha256):best
    return {arch,pin,pkg,missing:!!pin&&!pkg}
  })
}

export default {
  name:'AgentPackages',
  props:['overview','target','online','compare','request','manage'],
  emits:['updated','online','build','library'],
  setup(props,{emit}){
    const show=ref(false),busy=ref(false),failure=ref(''),message=ref(''),form=ref(null)
    const arch=ref('x86_64'),version=ref(''),file=ref(null)
    const sources=computed(()=>installationSources(props.overview.agent_packages||[],props.overview.agent_defaults,props.compare))
    function choose(e){
      file.value=e.target.files?.[0]
      const name=file.value?.name||''
      version.value=name.match(/v?\d+\.\d+\.\d+(?:\.\d+)?/i)?.[0]||''
      arch.value=/arm64|aarch64/i.test(name)?'aarch64':'x86_64'
    }
    async function save(fn){
      if(busy.value)return
      busy.value=true; failure.value=''; message.value=''
      try{await fn()}catch(e){failure.value=e.message}finally{busy.value=false}
    }
    function upload(){
      return save(async()=>{
        if(!file.value||!/^v?\d+\.\d+\.\d+(?:\.\d+)?$/i.test(version.value))throw Error('请选择 Agent 二进制，并填写版本号，例如 V0.3.4')
        const data=new FormData()
        data.set('file',file.value);data.set('category','gmha-agent');data.set('arch',arch.value)
        data.set('version','V'+version.value.replace(/^v/i,''))
        const response=await fetch('/api/v1/packages',{method:'POST',body:data})
        const result=await response.json().catch(()=>({}))
        if(!response.ok||!result.name)throw Error(result.error||'上传失败，请核对文件及权限')
        message.value='已上传并选中 '+result.name+'。请核对新机器的安装规则。'
        form.value.reset();file.value=null;version.value='';show.value=false
        emit('updated',result.name)
      })
    }
    function setDefault(cpu,pkg){
      const text=pkg?'固定使用 '+pkg.version+' · '+pkg.name:'恢复自动选用同架构本地最高版本'
      if(!confirm('新纳管的 '+cpu+' 机器将'+text+'。已安装的机器保持不变。确认继续？'))return
      return save(async()=>{
        await props.request('/upgrades/agent/default',{method:'POST',body:JSON.stringify({arch:cpu,package_name:pkg?.name||''})})
        message.value=cpu+' 新机器已'+text
        emit('updated')
      })
    }
    return {sources,show,busy,failure,message,arch,version,form,choose,upload,setDefault,archName}
  },
  template:`
    <section class="agent-sources">
      <header><b>Agent 安装包</b><template v-if="manage">
        <button class="primary" @click="show=!show" :aria-expanded="show">{{show?'收起上传':'＋ 上传本地安装包'}}</button>
        <button class="secondary" @click="$emit('online')">检查与下载</button>
        <button class="text-button" @click="$emit('build')">构建发布</button>
        <button class="text-button" @click="$emit('library')">管理安装包</button>
      </template></header>
      <form v-if="manage && show" ref="form" @submit.prevent="upload">
        <label>Linux Agent 可执行文件<input type="file" required @change="choose"></label>
        <label>实际版本<input v-model.trim="version" required placeholder="V0.3.4"></label>
        <label>CPU 架构<select v-model="arch"><option value="x86_64">x86_64 / AMD64</option><option value="aarch64">aarch64 / ARM64</option></select></label>
        <button class="primary" :disabled="busy">{{busy?'正在上传…':'上传并选中'}}</button>
        <small>请使用可信来源的 agentd 或 .bin 文件。上传不会变更现有机器，自动安装规则会纳入新包。</small>
      </form>
      <p v-if="failure" role="alert">{{failure}}</p><p v-else-if="message" role="status">{{message}}</p>
      <div class="agent-versions">
        <div><span>已部署最高</span><b>{{overview.agent_running_latest_version||'未知'}}</b><small>现有机器中最高的 Agent 版本</small></div>
        <div><span>本地最高</span><b>{{overview.agent_latest_version||'暂无'}}</b><small>Manager 安装包库内的最高版本，含上传和下载</small></div>
        <div v-if="manage"><span>在线最高</span><b>{{online||'待检查'}}</b><small>版本服务器上次检查结果，下载后才可选用</small></div>
      </div>
      <div class="agent-policy" v-if="manage">
        <b>新机器默认安装</b><small>未固定时自动选用同架构本地最高版本。仅首次安装生效。</small>
        <div v-for="s in sources" :key="s.arch" class="agent-source-row">
          <strong>{{s.arch}}</strong><span :class="{pinned:s.pin}">{{s.pin?'已固定':'自动'}}</span>
          <b>{{s.pkg?.version || (s.missing?'固定包不可用':overview.agent_packages.length?'暂无适配包':'源码或内置包')}}</b>
          <code :title="s.pkg?.name||s.pin?.name">{{s.pkg?.name||s.pin?.name}}</code>
          <button v-if="s.pin" class="text-button" :disabled="busy" @click="setDefault(s.arch,null)">恢复自动</button>
        </div>
      </div>
      <div class="agent-current-target" v-if="manage"><b>现有机器版本变更</b><span>选择安装包后，按下方每台机器的当前版本及架构判断。</span>
        <button v-if="target && ['x86_64','aarch64'].includes(archName(target.arch))" class="text-button" :disabled="busy||overview.agent_defaults?.[archName(target.arch)]?.name===target.name" @click="setDefault(archName(target.arch),target)">将 {{target.version}} 固定为 {{target.arch}} 新机默认包</button>
      </div>
    </section>`
}
