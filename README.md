# GMHA

GMHA（Go MySQL High Availability）是一套 Go 原生的 MySQL 高可用管理平台，覆盖机器纳管、Agent 部署、实例生命周期、性能诊断、备份恢复、告警、自动化任务以及主从/MGR 高可用运维。

## 项目入口

[在线版本发布与升级](docs/update-feed.md)涵盖更新源配置、版本推送、签名构建、部署与回退。

- [产品介绍网站](http://gmha.weiyaonas.club/)：功能概览、系统架构、产品截图与最新稳定版下载。
- [在线演示网站](http://demo.weiyaonas.club/)：免密进入 admin，只读体验完整 GMHA 控制台，不会执行真实运维操作。
- [GitHub Releases](https://github.com/wy3306/GMHA-MySQL/releases)：历史版本、Linux 安装包、独立升级制品与 SHA-256 校验文件。

实例管理控制台 14 项操作的完整 HTTP 契约、异步结果读取方式与安全约束见 [实例管理 API 手册](docs/instance-management-api.md)。
备份目标发现、策略管理、运行查询、批量备份以及物理恢复/时间点恢复/数据闪回的 HTTP 契约见 [备份恢复 API 手册](docs/backup-recovery-api.md)。

## AI 运维调查

Manager 内置 CloudWeGo Eino ADK。进入「AI 运维中心 → 模型接入」，配置支持工具调用的 OpenAI 兼容或 Anthropic 模型为默认模型。在「AI 运维助手」点击「核对主库状态」，或输入“仅诊断 Demo01，对比目标拓扑、实时读写状态、VIP 和最近告警，解释是否有可写主库”。展开回答下方的只读查询记录可核对工具、目标、状态与耗时。

- 对话、巡检与任务失败分析复用同一套只读工具。登录后访问 `GET /api/v1/ai/capabilities`，其中 `runtime.read_tools` 列出当前账号可用的工具。定时巡检由 Manager 执行。
- 实时角色检查使用 Manager 到已纳管 MySQL 的直连，单个集群最多 9 个实例。连接失败或无权限时需结合心跳和采样时间判断。工具不能执行自定义 SQL 或 Shell，变更仍走原有计划、预检和审批策略。
- 单次调查最多 8 轮模型请求、12 次只读查询，同一工具对同一目标最多查询两次。模型首轮明确拒绝工具时，自动按原有快照方式重试一次。授权错误和网络错误不会触发降级。
- 平台上下文及按需查询的结果会发给所配置的模型服务。请按数据出域要求选择模型。调查记录仅保存调用元数据，模型的最终回答可能包含取证结果。

## 版本更新记录

### V0.4.0（2026-12-25）

本次同时发布 **Manager 和 Agent**。以下内容覆盖 [V0.3.2 至 V0.4.0 的全部代码差异](https://github.com/wy3306/GMHA-MySQL/compare/V0.3.2...V0.4.0)，包括此前通过在线更新源分发的改动。

**建议先升级 Manager**。升级前做好备份，Manager 更新后先选一台数据库主机升级 Agent。确认新心跳、WebSocket 任务通道和实时 SQL 采集都正常后，再逐台升级其余 Agent。仅升级 Manager 无法为旧 Agent 增加本机 SQL 采集能力。

#### Bug 修复

##### SQL 诊断

| 触发条件与旧版现象 | V0.4.0 的处理 |
| --- | --- |
| Manager 到 MySQL 端口不通，出现 `no route to host`。即使 Agent 在线，实时 SQL 也可能采集失败。 | Manager 打开连接后若 Ping 失败且请求仍有效，会尝试让目标 Agent 使用本机监控配置采集。两条路径都失败时，同时列出直连错误和 Agent 错误。 |
| 只查看一个集群或实例时，其他实例的连接故障可能干扰当前查询。 | 实时采集按集群、机器和端口限定目标。错误摘要显示失败数和目标总数，并按 IP、端口列出原因。 |
| 自动刷新与手动查询重叠，先发出的请求晚返回，可能覆盖新结果。采集失败时，上一轮会话也可能被误读为当前数据。 | 只接收最新请求的响应。手动加载期间跳过后台刷新，失败时清空实时列表，保留本轮尝试时间、实例状态和错误详情，避免把失败显示成零条 SQL。 |

**如何排查采集失败**。如果页面显示“3/3 个 MySQL 实例采集失败”，先展开每个实例的错误。出现“任务通道未连接”时检查 WebSocket 和 `manager_http_addr`。出现“缺少本机 SQL 诊断能力”时升级对应 Agent。部分提示仍包含开发构建号 `V0.3.4`，本次正式安装包请选 **V0.4.0**。Agent 本机采集还需要匹配目标端口的监控配置和可用的 MySQL 监控账号。

**大结果集限制**。Agent 返回的采样数据达到 8 MiB 时，按需依次跳过历史事件、SQL 摘要和慢日志，并在结果中附上警告。如果仅实时会话仍达到上限，则明确报告超限。

##### Agent 回连、任务下发与升级

| 触发条件与旧版现象 | V0.4.0 的处理 |
| --- | --- |
| Manager 使用 DHCP 或多网卡，换 IP 后 Agent 仍连旧地址，或只有心跳恢复、任务仍下发失败。 | 自动地址模式重新核对本机网卡和目标网段，联动刷新 gRPC 与 HTTP 回连地址。保留显式配置的路由和域名。地址变更通知失败时仍可通过主动发现或 SSH 恢复。 |
| 自动监听模式下，对外公布的地址已经变化，Manager 自检可能误报服务不可用。 | 自检优先使用本机 HTTP 监听地址和端口，通配监听地址转换为本地回环地址。 |
| Agent 心跳正常，但 WebSocket 已断开。控制台显示在线，架构调整等操作却无法执行。 | 独立探测任务通道并提供中断告警。执行前检查通道，架构调整预检列出受影响节点和阻断原因。 |
| 手动拉起 Agent 后，旧心跳或仅收到新版本心跳就可能让用户以为恢复完成。 | 恢复流程要求收到新心跳，并确认在线状态和任务通道。升级后即使版本已更新，任务通道未恢复也会明确报错。 |
| 混合架构集群中，选中的版本缺少对应 CPU 架构的包，或重试安装时可能意外降级。 | 按目标架构检查制品，缺包时指出具体版本和架构。重试安装禁止降级，同一机器不能并行执行多个版本变更，替换前重新核对版本。 |

##### 任务中心、巡检与 AI 运维

- **恢复任务状态提前结束**。手动恢复在等待心跳期间保持运行中，任务中心跟踪实际恢复结果。排队任务显示等待时长，已结束任务的计时停止。
- **清理后页码越界，以及活跃子任务的删除保护**。清理后回到最后一个有效页，清除上一轮操作提示。父任务下仍有活跃子任务时拒绝删除，即使父任务已经失败。
- **任务统计与列表不一致**。用户任务统计排除内部任务，区分待派发和执行中。搜索支持机器名、IP、集群名和任务显示名，按字面匹配 `%` 与 `_`，不搜索私有命令正文。
- **集群巡检评分失真**。平均分只计算成功完成的实例。例如两台分别为 80、94 分，第三台采集失败，集群平均分为 87。全部失败时显示“—”。多实例记录可通过非首台机器检索，Word 报告按整组任务导出。
- **模型凭据失效时缺少定位信息**。切换 Manager 状态目录导致原 API Key 无法解密时，页面提示恢复原密钥或重新填写 API Key，便于与模型接口故障区分。

##### MySQL 高可用与兼容性

- **MySQL 8.4 的 MGR 配置兼容性**。生成配置时按版本处理 `binlog_transaction_dependency_tracking=WRITESET`。MySQL 8.0.44 保留该项，8.4.0 不再写入，避免因不支持的参数影响启动。
- **MGR 成员探测失败与全组离线容易混淆**。Manager 直连探测失败后可通过 Agent 复核。成员缺失、状态无效或与登记拓扑不一致时，报告探测异常并阻止全组自动恢复。

#### 新功能与行为变化

##### 在线更新与安装包管理

- **在线更新**。Manager 支持配置更新源、手动检查、每 4 小时自动检查和 SSE 版本通知。下载时校验签名清单及制品 SHA-256。收到通知不会自动替换程序。
- **安装版本选择**。Agent 管理页区分“已部署最高”“本地最高”“在线最高”。在线包下载后才能选用。可上传本地包，按架构固定新机器首次安装版本。未固定时选用同架构本地最高版本，已有机器不会随默认值变更。
- **受控降级**。降级需逐台确认当前版本和目标版本。相同版本、无法比较的版本或确认后版本关系发生变化的请求会被拒绝。版本和架构检查不保证旧 Agent 支持新版全部功能。

##### 故障切换与告警

- **异步复制**。主库不可达时触发告警，无法确认旧主隔离及最终 GTID 时禁止提升。从库自动提升仅面向已登记且明确授权的一主多从拓扑，要求旧主处于只读、超级只读和离线模式，并复核持久隔离、写事务、复制源、回放进度和 GTID 一致性。延迟复制、成员缺失或无法排除 VIP 冲突时停止切换。
- **MGR 全组恢复**。新增无可写主节点、在线成员不足多数、探测不完整和自动恢复失败告警。自动恢复要求已启用自动切换、成员匹配、全员 OFFLINE、双只读开启且本地与远端回放队列均为零。取得恢复锁后再次检查策略和成员，完成后验证唯一可写主节点及回放队列。

##### SQLite 存储与历史查询

- **减少重复写入**。正常性能趋势与仪表盘快照分别使用 32 MiB 和 8 MiB 的内存缓存。保留最新状态、异常出现前的正常报告及异常变化，持续相同的故障不重复归档。
- **调整 SQL 摘要落盘频率**。正常累计值变化至少间隔一分钟写入。首次采集、重启、计数回退、错误或警告计数变化时立即记录。短时间窗口中的部分增量可能归入下一次采样。
- **WAL 回收**。默认回收阈值为 256 MiB，可调整并在重启后保留。长读事务占用时稍后重试，阈值不代表文件大小硬上限。
- **升级影响**。Manager 重启会清空内存中的正常趋势，尚未写入的 SQL 摘要增量可能丢失。任务、审计、通知和异常历史仍会增长，升级不会自动压缩已有数据库。详见 [SQLite 存储审计与实测](https://github.com/wy3306/GMHA-MySQL/blob/V0.4.0/docs/sqlite-storage-audit.md)。

##### 控制台与日常运维

- 巡检历史支持按关键字、风险、状态、巡检级别和日期组合筛选，可从历史记录重新导出 Word 报告。
- AI 运维调查支持按权限调用只读工具。单次调查最多 8 轮模型请求、12 次只读查询，同一工具对同一目标最多查询两次。调查结果会发送至所配置的模型服务，接入前请确认数据出域要求。
- 主导航改为浅色，统一主菜单与集群菜单的选中样式。菜单可按分组、名称或英文标识搜索，搜索结果和手册入口遵循账号权限。

#### 下载、升级与验收

| 使用场景 | 选择的制品 |
| --- | --- |
| Linux x86_64 全新安装 | [完整安装包](https://github.com/wy3306/GMHA-MySQL/releases/download/V0.4.0/gmha-V0.4.0-linux-amd64.tar.gz)，内含 Manager 和两种 Linux 架构的 Agent |
| 单独更新 Manager | `gmha-manager-V0.4.0-<系统>-<架构>.bin`，系统为 Linux 或 macOS（darwin），架构为 amd64 或 arm64 |
| 单独更新 Agent | `gmha-agent-V0.4.0-linux-<架构>.bin`，x86_64 选 amd64，aarch64 选 arm64 |

1. 在 [发布附件](https://github.com/wy3306/GMHA-MySQL/releases/tag/V0.4.0) 下载对应文件和同名 `.sha256`，校验通过后再使用。确认没有活跃任务，备份程序、配置、状态目录及元数据库。
2. 升级 Manager。旧版没有在线更新入口时，先在 Manager 升级页上传匹配平台的单文件包。重启后检查版本、登录、集群列表和 Agent 连接。
3. 先升级一台 Agent，确认版本为 V0.4.0、心跳持续更新、WebSocket 可用，再对该实例执行一次实时 SQL 查询。验证通过后逐台升级其余节点。
4. 若启动或连接异常，暂停后续升级，按 [升级与回退说明](https://github.com/wy3306/GMHA-MySQL/blob/V0.4.0/docs/update-feed.md) 恢复旧程序并复核服务状态。

[产品介绍](http://gmha.weiyaonas.club/) · [只读演示](http://demo.weiyaonas.club/) · [Linux 兼容性检查](https://github.com/wy3306/GMHA-MySQL/actions/runs/51750949681)

### V0.3.2（2026-09-18）

更新内容：

- Agent 增加启动、心跳和任务通道独立重连；Manager 或网络短暂不可达时会持续恢复连接，不中断已执行任务。
- Agent 新增受控文件日志：启动早期即可记录诊断，单文件 10 MiB 自动轮转、gzip 压缩、最多保留 5 份且最长 7 天。
- 新增 Agent 版本构建与发布流程：可从 Manager 控制台或命令行生成 AMD64/ARM64 同版本制品，自动登记版本、架构与 SHA-256。
- 在线 Agent 升级优先通过任务通道自下载、校验并以 systemd 临时单元替换，不依赖 Manager 入站 SSH；离线时仍安全回退到 SSH。
- Manager 控制台加强 Agent/集群健康状态、升级错误说明、制品可用性和运行时版本展示。
- 官网升级为产品实景导览，增加核心场景轮播、24 个 4K 控制台截图、完整产品导览页和缓存策略。

Bug 修复：

- 修复 Agent 仅依赖单次启动连接，Manager 暂停、网络抖动或 WebSocket 断开后可能长期离线的问题。
- 修复在线升级在 SSH 端口不可达时无法推送、替换前未严格校验候选二进制版本的问题。
- 修复 Agent 启动失败、重启限流和恢复超时时缺少 journal/文件日志上下文的问题。
- 修复集群详情健康状态可能受分页或局部筛选影响，以及升级页无法清晰区分制品、架构和失败原因的问题。

### V0.2.2（2026-08-05）

更新内容：

- 数据库巡检新增持久化历史记录，可按集群查看已保留的标准/深度巡检、重新打开详情并导出 Excel；新增 `GET /api/v1/tasks/database-inspection/history`。
- MGR 管理状态改为并发探测成员，并在 PRIMARY 不可用时自动尝试其他 ONLINE 成员读取 AdminAPI 与 Router 元数据。
- 集群控制台可基于实时 Group Replication 拓扑恢复 MGR 管理入口，并在页面重连或重新可见后自动续接架构任务进度。
- 新增 MGR + Router 安全转换为异步主从/多主架构的完整流程，并在重复部署前幂等清理旧 Router 与复制组运行态。
- 新增供 Agent 架构任务只读下载已校验制品的接口，避免后台任务依赖浏览器登录 Cookie。

Bug 修复：

- 修复 AdminAPI 大型单行 JSON 可能超过 Agent 事件限制，导致健康的 MGR 被误报为管理组件不可用的问题。
- 修复旧 Router 服务、端口或 Group Replication 运行态残留，导致重新部署 MGR 时预检或启动失败的问题。
- 修复从 MGR 切换到异步复制时缺少冻结、追平、退出组、重建拓扑和恢复业务访问的安全闭环问题。
- 修复数据库巡检刷新页面后历史结果不可回看、无法继续观察运行中任务及导出入口不稳定的问题。

### V0.2.1（2026-08-05）

更新内容：

- 新增平台账号登录、角色与细粒度权限管理，支持管理员、运维、DBA、审计等角色以及两小时安全会话。
- 告警中心支持按平台用户和角色选择接收人，完善触发/恢复通知、事件上下文、渠道过滤和邮件内容展示。
- 新增集群拓扑自动恢复与实例运行状态识别，强化主从/MGR 架构调整、故障恢复、健康检查和执行后校验。
- 优化心跳历史与性能样本的有界清理、任务记录批量清理、MySQL 参数目录及控制台交互反馈。
- 演示环境支持通过 `GMHA_DEMO_AUTO_LOGIN_ADMIN=true` 免密进入 admin；正式环境默认关闭，演示站继续由反向代理强制只读。

Bug 修复：

- 修复告警重复触发、恢复状态缺失、通知目标不准确以及部分 MySQL 指标缺少实例上下文的问题。
- 修复心跳历史和任务记录长期增长、异常样本误清理、实例服务状态不同步及拓扑恢复记录不完整的问题。
- 修复 Manager/MGR 管理、集群自动化参数、实例健康展示和任务中心清理中的多项边界问题。

### V0.1.1（2026-08-04）

更新内容：

- Manager 控制台新增 SQLite WAL 空间维护页，展示主数据库、WAL、SHM 实际占用，并提供带确认的一键安全清理。
- 新增 `GET/POST /api/v1/manager/database/wal`，清理使用当前数据库连接执行 `wal_checkpoint(TRUNCATE)`，不会在 Manager 运行时直接删除 WAL/SHM 文件。
- Manager 本地状态目录支持通过 `GMHA_STATE_DIR` 隔离，包设置、升级任务、AI 密钥和运行时状态统一使用该目录。
- 官网增加最新稳定版直达下载、只读演示入口和六大核心能力实机截图；README 增加产品介绍网站与演示网站入口。
- 扩充 HTTP Router 全模块冒烟测试，并完成 SQLite WAL、MGR/Router 故障切换与恢复流程的发布验收。

Bug 修复：

- 修复 SQLite WAL 缺少安全维护入口，磁盘空间异常增长后只能停机或手工处理的问题。
- 修复活跃读取事务阻塞 checkpoint 时清理结果不明确的问题；现在会保留 WAL 并提示结束长事务后重试。
- 修复非 SQLite 元数据库的 WAL 状态接口可能错误解析并返回 MySQL/PostgreSQL DSN 路径、造成敏感连接信息泄露的问题。
- 修复测试或并行 Manager 实例共用 `~/.gmha` 状态文件、可能污染真实运行配置的问题。

### V0.1.0（2026-07-28）

更新内容：

- 新增 MGR 专属管理与 MySQL Router 路由能力，支持 MGR 状态、法定人数、成员角色、AdminAPI 与 Router 元数据检查，以及受控的成员维护操作。
- 新增任务中心统一口径和服务端控制能力，支持待执行任务跳过、失败 MySQL 安装修复后续跑、独立恢复重试，并展示父任务、执行节点、步骤和事件的聚合状态。
- 集群滚动升级扩展至 MGR 架构，增加成员状态、角色、Group Replication 信息和升级阶段预检。
- 新增 Linux 兼容矩阵与 GitHub Actions 兼容性流水线；Agent 同时提供 linux/amd64 与 linux/arm64 静态制品，并按目标机架构自动选择。
- 新增 MySQL 重启检测与分类，可区分平台内手动重启和意外重启；邮件告警明确支持 SMTP 465 SSL 与 587 STARTTLS。
- 完善 `server_id` 实例级管理、PT 离线依赖包校验、跨发行版安装、软件包兼容性检查和任务中心文档。

Bug 修复：

- 修复 Agent/MySQL 安装前未严格校验发行版、systemd、CPU 架构和 glibc，导致不兼容制品可能被下发的问题。
- 修复 Agent systemd 服务只启动但未可靠启用开机自启，以及安装后未同时验证 `is-enabled`/`is-active` 的问题。
- 修复 MGR 活跃成员仍可被重命名、删除或移出集群，以及首次转换前错误要求 Group Replication 插件已加载的问题。
- 修复 MGR 恢复账号轮换未要求所有成员在线、MySQL Shell 与 Server 系列不匹配及部分 AdminAPI 操作使用强制模式的问题。
- 修复任务列表状态落后于详情、失败安装续跑会重复成功步骤、运行中/子任务可能被错误跳过，以及恢复重试覆盖原失败记录的问题。
- 修复集群内 `server_id` 重复、修改后实例清单未同步，以及架构规划未自动修复冲突值的问题。
- 修复 SMTP 端口与加密方式不匹配、中文邮件主题编码不正确、地址校验不足和连接错误提示不明确的问题。
- 修复 MySQL 重启告警无法区分平台手动操作与异常重启，以及重复/乱序采样可能产生误报的问题。
- 修复 PT 离线包仅凭文件名判断依赖完整性、旧发行版依赖包名选择错误和任务日志可能泄露敏感命令内容的问题。

### V0.0.4（2026-07-27）

更新内容：

- AI 运维新增服务端模糊意图解析，可按正序/倒序序号、名称、IP 和经过验证的上下文代词定位机器或集群；即使模型未返回计划，也可基于当前平台对象生成受控计划。
- AI 会话升级为结构化滚动记忆，只携带最多 8 条近期消息，并同时限制字符数、Token 预算和单次输入大小；能力接口会公开这些上下文边界。
- 新增机器删除受控动作：默认仅从 GMHA 脱管，远端清理必须由用户明确表达；集群成员、依赖关系和审批条件由服务端预检。
- 补充 AI 上下文压缩、敏感信息清洗、模糊目标解析、机器删除安全边界等自动化测试和 API 文档。

Bug 修复：

- 修复长会话反复发送完整历史、超长单条消息或旧版记忆可能突破上下文窗口的问题。
- 修复历史消息中的密码、令牌、API Key 或私钥可能进入会话摘要和模型上下文的问题。
- 修复序号越界、目标重名或代词指向不明确时可能选错机器/集群的问题；现在会拒绝歧义目标。
- 修复机器脱管被意外扩大为远端卸载/清理、集群成员未移除即可删除，以及仅脱管仍错误要求 Agent 在线的问题。
- 修复已结束计划仍残留在会话“活动意图”中，影响后续指代解析的问题。

### V0.0.3（2026-07-24）

更新内容：

- AI 运维新增持久化会话、新建会话、会话选择、归档与恢复。
- 增加滚动摘要、服务端验证的活动意图、工作流检查点和执行恢复能力。
- 完善 AI 会话控制台、计划审批区域、能力发现接口、安全说明和测试覆盖。

Bug 修复：

- 修复高风险计划可能绕过确认、过期计划状态不清晰以及点击事件被误当作执行计划的问题。
- 修复不同会话上下文混用、VIP 追问丢失已确认参数或使用非规范对象 ID 的问题。
- 修复会话记忆允许保存敏感赋值，以及上下文压缩可能删除持久化会话记录的问题。
- 修复输入法组合输入、Enter 发送和多行输入之间的交互冲突。

### V0.0.2（2026-07-23）

更新内容：

- 新增 AI 运维工作流、性能监控、SQL 诊断、执行计划与 Binlog 分析。
- 新增索引、直方图、在线 DDL、数据归档、备份恢复和火焰图管理。
- 新增集群滚动升级、Manager 高可用、数据库巡检以及完整的控制台/API 文档。
- 扩展告警、拓扑、心跳历史、任务跟踪和离线工具包能力。

Bug 修复：

- 修复 MySQL 5.7 拓扑识别、配置模板和跨版本兼容判断问题。
- 修复主机内存指标、动态采集配置合并和性能样本统计不准确的问题。
- 修复长任务输出截断、任务进度展示及失败状态持久化不一致的问题。
- 修复 MySQL 安装/卸载、PT 工具准备、Agent 升级和软件包选择中的边界条件。
- 修复备份恢复预检、目标识别、恢复脚本参数和告警/心跳历史持久化问题。

### V0.0.1（2026-07-18）

更新内容：

- 首个版本化发布，提供 Manager、Agent、Web 启动器和 Linux amd64 完整安装包。
- 提供机器纳管、Agent 部署、MySQL 安装/卸载、集群拓扑、VIP、心跳监控和故障转移能力。
- 提供 Manager/Agent 在线升级、MySQL 用户管理、任务跟踪和 Web 控制台。

Bug 修复：

- 修复发布包校验文件在不同 Linux/macOS 工具环境下的兼容性。
- 修复 Manager/Agent 版本未正确嵌入、版本格式不统一和 Agent 无法直接查询版本的问题。
- 修复 SSH 执行、任务状态落库、心跳历史记录及部分安装卸载流程的稳定性问题。
- 修复前端构建产物引用、机器批量操作和实例管理中的若干状态同步问题。

## Web 启动器与 Release 程序包

Release 程序包提供独立的 `gmha-web` 启动器。执行 `./start-web.sh` 后访问 `http://服务器IP:8079`，在启动页点击“启动 Manager”，等待健康检查通过后即可进入完整 GMHA 控制台。程序包同时包含 Manager、内嵌前端和可部署到受管机器的 Agent，不要求目标机器安装 Go 或 Node.js。

本地构建 Linux x86_64 程序包：

```bash
./scripts/build-release.sh V0.4.0
```

构建结果位于 `dist/gmha-V0.4.0-linux-amd64.tar.gz`，并同时生成 SHA-256 校验文件。
完整包默认内置同版本的 Manager x86_64、Agent x86_64 与 Agent ARM64 安装包及
制品索引；控制台会把仓库中的最高版本自动作为默认目标。

在 macOS 上构建同时支持 Apple Silicon 与 Intel 的安装包：

```bash
./scripts/build-macos-release.sh V0.4.0
```

构建结果为 `dist/gmha-V0.4.0-macos-universal.pkg`，另提供可直接解压的 `.app.zip`
和对应 SHA-256 文件。macOS 版本用于运行 Manager 与控制台，受管数据库服务器仍需
使用受支持的 Linux/systemd 环境；详细安装说明见 `packaging/README-macos.md`。

## 数据库配置

Manager 的元数据存储默认使用 SQLite（无需额外安装服务），也可切换至 MySQL 或 PostgreSQL。三种数据库使用同一套表结构和仓储逻辑；切换前请使用新的空数据库，当前版本不自动迁移已有 SQLite 数据。

```bash
# 默认：SQLite，数据写入 ./data/manager.db
./gmha serve

# MySQL：--db-dsn 使用标准 MySQL DSN
./gmha serve --db-driver mysql --db-dsn 'gmha:password@tcp(127.0.0.1:3306)/gmha?charset=utf8mb4&parseTime=true'

# PostgreSQL：--db-dsn 使用 PostgreSQL URL
./gmha serve --db-driver postgres --db-dsn 'postgres://gmha:password@127.0.0.1:5432/gmha?sslmode=disable'
```

`--db` 保留为兼容参数：SQLite 时表示数据库文件路径；在 MySQL/PostgreSQL 模式下，如未提供 `--db-dsn`，它将作为连接串使用。

## 1. 项目概述

**GMHA**（Go MySQL High Availability）是一个用 Go 语言编写的 MySQL 高可用管理平台。它提供了完整的 MySQL 实例生命周期管理能力，包括机器纳管、Agent 部署、MySQL 安装/卸载、心跳监控、自动恢复和计划性故障转移等功能。

### 核心特性

- **机器纳管**：通过 SSH 连接测试、免密配置将服务器纳入管理
- **Agent 部署**：自动将 Agent 守护进程部署到被纳管机器
- **MySQL 管理**：模板化安装、配置计算、拓扑搭建
- **心跳监控**：gRPC 双向流实现毫秒级心跳检测
- **自动恢复**：Agent 离线时自动 SSH 恢复，支持冷却抑制
- **故障转移**：候选评分、Relay 回放、VIP 漂移、旧主隔离

---

## 2. 整体架构图

```mermaid
graph TB
    subgraph "用户交互层"
        CLI["CLI 命令行<br/>cmd/gmha"]
        WEB["Web 界面<br/>HTTP API"]
    end

    subgraph "接口适配层 (Interface)"
        CMD["CLI 子命令<br/>internal/interface/cli/command"]
        MENU["交互式菜单<br/>internal/interface/cli/menu"]
        HTTP["HTTP 路由 & 处理器<br/>internal/interface/http"]
        GRPC["gRPC 心跳服务<br/>internal/interface/grpc"]
    end

    subgraph "应用服务层 (App)"
        MS["机器服务<br/>MachineService"]
        AS["Agent 服务<br/>AgentService"]
        CS["集群服务<br/>ClusterService"]
        HS["心跳服务<br/>HeartbeatService"]
        RS["恢复服务<br/>RecoveryService"]
        HA["高可用服务<br/>HAService"]
        TS["任务服务<br/>TaskService"]
        MYSQL["MySQL 服务<br/>MySQLService"]
    end

    subgraph "用例层 (UseCase)"
        UC_MACHINE["机器用例<br/>Onboard / AssignCluster"]
        UC_AGENT["Agent 用例<br/>Install / Uninstall / Upgrade"]
        UC_TASK["任务用例<br/>CreateExec / CreateMySQLInstall / ..."]
    end

    subgraph "领域层 (Domain)"
        DOM_MACHINE["机器实体<br/>Machine / Status / Repository"]
        DOM_AGENT["Agent 实体<br/>Agent / State / Repository"]
        DOM_CLUSTER["集群实体<br/>Cluster / Repository"]
        DOM_HEART["心跳实体<br/>HeartbeatPayload / LatestStatus"]
        DOM_HA["HA 实体<br/>FailoverEvent / CandidateScore"]
        DOM_TASK["任务实体<br/>Task / Step / Event"]
        DOM_RECOVERY["恢复实体<br/>RecoveryTask / LatestState"]
        DOM_DYNAMIC["动态采集<br/>CollectTaskSpec / MetricResult"]
    end

    subgraph "基础设施层 (Infrastructure)"
        SQLITE["SQLite 仓储<br/>persistence/sqlite"]
        SSH_INFRA["SSH 基础设施<br/>client / trust / recovery"]
        RENDER["模板渲染<br/>render / engine"]
    end

    subgraph "外部系统"
        AGENT["Agent (agentd)<br/>部署在被纳管机器"]
        MYSQL_DB["MySQL 实例<br/>被管理的数据库"]
    end

    CLI --> CMD
    CLI --> MENU
    WEB --> HTTP

    CMD --> MS & AS & CS & HA & TS & MYSQL
    MENU --> MS & AS & CS & HA & TS & MYSQL
    HTTP --> MS & AS & TS & HA
    GRPC --> HS

    MS --> UC_MACHINE
    AS --> UC_AGENT
    TS --> UC_TASK

    UC_MACHINE --> DOM_MACHINE
    UC_AGENT --> DOM_AGENT
    UC_TASK --> DOM_TASK

    HS --> DOM_HEART & DOM_DYNAMIC
    RS --> DOM_RECOVERY
    HA --> DOM_HA

    DOM_MACHINE & DOM_AGENT & DOM_CLUSTER & DOM_TASK & DOM_RECOVERY & DOM_HA --> SQLITE
    MS & AS & RS --> SSH_INFRA
    MYSQL --> RENDER

    HS <-.->|"gRPC 双向流"| AGENT
    TS <-.->|"WebSocket"| AGENT
    AS <-.->|"SSH"| AGENT
    AGENT --> MYSQL_DB
```

---

## 3. 分层架构详解

项目采用**整洁架构（Clean Architecture）**设计，层次职责清晰，依赖方向单向（外层依赖内层）。

```
┌─────────────────────────────────────────────────────────┐
│                    cmd/ (入口层)                          │
│         gmha (管理端)    |    agent (Agent端)             │
├─────────────────────────────────────────────────────────┤
│               internal/interface/ (接口层)                │
│    CLI 命令  |  交互菜单  |  HTTP API  |  gRPC 服务        │
├─────────────────────────────────────────────────────────┤
│                 internal/app/ (应用服务层)                 │
│  Machine | Agent | Cluster | Heartbeat | Recovery | HA  │
├─────────────────────────────────────────────────────────┤
│               internal/usecase/ (用例层)                  │
│      机器用例  |  Agent用例  |  任务用例                    │
├─────────────────────────────────────────────────────────┤
│               internal/domain/ (领域层)                   │
│   Machine | Agent | Cluster | Heartbeat | HA | Task     │
├─────────────────────────────────────────────────────────┤
│            internal/infrastructure/ (基础设施层)           │
│       SQLite仓储  |  SSH客户端  |  模板渲染引擎            │
├─────────────────────────────────────────────────────────┤
│              internal/platform/ (平台层)                  │
│     配置管理  |  HTTP服务  |  SQLite存储  |  SSH客户端      │
└─────────────────────────────────────────────────────────┘
```

### 3.1 入口层 (cmd/)

| 入口 | 说明 |
|------|------|
| `cmd/gmha/main.go` | 管理端主入口，支持 CLI 菜单、Web 服务、子命令三种模式 |
| `cmd/agent/main.go` | Agent 端主入口，加载配置后启动 Agent 守护进程 |

### 3.2 接口层 (internal/interface/)

| 组件 | 说明 |
|------|------|
| `cli/command/` | CLI 子命令分发：machine、mysql、agent、task 等 |
| `cli/menu/` | 交互式 TUI 菜单：主菜单、机器管理、MySQL 管理等 |
| `http/` | HTTP REST API 路由和处理器 |
| `grpc/` | gRPC 心跳服务端，处理双向流心跳 |

### 3.3 应用服务层 (internal/app/)

| 服务 | 职责 |
|------|------|
| `MachineService` | 机器纳管、列表、更新、删除、集群分配 |
| `AgentService` | Agent 安装、升级、卸载、列表、重试安装 |
| `ClusterService` | 集群 CRUD 操作 |
| `HeartbeatService` | 心跳处理、状态转换、协调循环、动态采集配置管理 |
| `RecoveryService` | 自动恢复：扫描离线 Agent、SSH 检查、启动/重启服务 |
| `HAService` | 故障转移：候选评分、Relay 回放、VIP 漂移、旧主隔离 |
| `TaskService` | 任务创建、分发（WebSocket）、状态跟踪 |
| `MySQLService` | MySQL 实例管理 |

### 3.4 用例层 (internal/usecase/)

| 用例 | 说明 |
|------|------|
| `machine/onboard` | 机器纳管流程：SSH 测试 → 保存 → 免密配置 |
| `machine/assign_cluster` | 集群分配 |
| `agent/install_agent` | Agent 安装：上传二进制 → 配置 → 启动服务 |
| `agent/uninstall_agent` | Agent 卸载 |
| `agent/upgrade_agent` | Agent 升级 |
| `task/create_*` | 各类任务创建（exec、采集、MySQL安装/卸载/拓扑） |

### 3.5 领域层 (internal/domain/)

| 领域 | 核心实体 |
|------|----------|
| `machine/` | Machine（机器）、Status（状态机：pending→ssh_connected→ssh_trust_ready→agent_online） |
| `agent/` | Agent（代理）、State（状态：installing/online/offline/error） |
| `cluster/` | Cluster（集群） |
| `credential/` | SSHCredential（SSH凭据） |
| `heartbeat/` | HeartbeatPayload、LatestStatus、AgentState（INIT→ONLINE→SUSPECT→DEGRADED→OFFLINE） |
| `ha/` | ClusterInfo、VIPConfig、FailoverPolicy、FencingPolicy、FailoverEvent、CandidateScore |
| `task/` | Task、Step、Event、各种 Spec/Result |
| `recovery/` | RecoveryTask、LatestState |
| `dynamic/` | CollectTaskSpec、DynamicCollectConfig、MetricResult |

### 3.6 基础设施层 (internal/infrastructure/)

| 组件 | 说明 |
|------|------|
| `persistence/sqlite/` | 所有领域实体的 SQLite 仓储实现 |
| `ssh/` | SSH 客户端、免密信任服务、恢复执行器 |
| `render/` | Go 模板渲染引擎，生成 MySQL 配置、systemd 单元等 |

---

## 4. 双进程架构

GMHA 采用 Manager + Agent 双进程架构：

```mermaid
graph LR
    subgraph "管理节点"
        MGR["Manager (gmha)<br/>HTTP :8080<br/>gRPC :9100"]
        DB["SQLite<br/>manager.db"]
        MGR --- DB
    end

    subgraph "被纳管节点 1"
        AGT1["Agent (agentd)<br/>机器 1"]
        MYSQL1["MySQL 实例 1"]
        AGT1 --- MYSQL1
    end

    subgraph "被纳管节点 2"
        AGT2["Agent (agentd)<br/>机器 2"]
        MYSQL2["MySQL 实例 2"]
        AGT2 --- MYSQL2
    end

    MGR <-.->|"gRPC 双向流<br/>心跳 + 动态配置"| AGT1
    MGR <-.->|"gRPC 双向流<br/>心跳 + 动态配置"| AGT2
    MGR <-.->|"WebSocket<br/>任务分发"| AGT1
    MGR <-.->|"WebSocket<br/>任务分发"| AGT2
    MGR <-.->|"SSH<br/>安装/恢复"| AGT1
    MGR <-.->|"SSH<br/>安装/恢复"| AGT2
```

### 通信协议

| 通道 | 协议 | 用途 |
|------|------|------|
| 心跳 | gRPC 双向流 | Agent 上报心跳/指标，Manager 下发动态采集配置 |
| 任务 | WebSocket | Manager 分发任务给 Agent，Agent 上报执行进度 |
| 管理 | SSH | Manager 通过 SSH 安装/升级/恢复 Agent |
| API | HTTP REST | CLI 和 Web 界面调用 Manager API |

---

## 5. 核心数据流

### 5.1 机器纳管流程

```mermaid
sequenceDiagram
    participant U as 用户
    participant M as Manager
    participant S as SSH
    participant DB as SQLite

    U->>M: 机器纳管请求 (name, ip, ssh-port, user, password)
    M->>S: SSH 连接测试
    S-->>M: 连接成功
    M->>DB: 保存机器 (status: ssh_connected)
    M->>S: 分发 SSH 公钥
    S-->>M: 免密配置成功
    M->>DB: 更新状态 (status: ssh_trust_ready)
    M-->>U: 纳管成功
```

### 5.2 Agent 安装流程

```mermaid
sequenceDiagram
    participant U as 用户
    participant M as Manager
    participant A as Agent
    participant DB as SQLite

    U->>M: Agent 安装请求 (machine_id)
    M->>DB: 更新机器状态 (agent_installing)
    M->>A: SSH 上传 agentd 二进制 + 配置文件
    M->>A: SSH systemctl start gmha-agent
    A->>M: gRPC 心跳连接建立
    M->>DB: 更新状态 (agent_online)
    M-->>U: 安装成功
```

### 5.3 心跳处理流程

```mermaid
sequenceDiagram
    participant A as Agent
    participant G as gRPC Server
    participant H as HeartbeatService
    participant DB as SQLite

    loop 每 5 秒
        A->>G: HeartbeatRequest (身份, 运行时, 健康检查, 主机指标, MySQL指标)
        G->>H: ProcessHeartbeat()
        H->>DB: 更新 LatestStatus
        H->>H: 同步状态到 Agent/Machine 实体
        H-->>G: HeartbeatResponse (服务器时间, 状态, 动态采集配置)
        G-->>A: 返回响应
    end

    loop 每 5 秒 (协调循环)
        H->>DB: 读取所有 LatestStatus
        H->>H: 检查超时: ONLINE→SUSPECT→OFFLINE
        H->>DB: 更新状态变更
    end
```

### 5.4 自动恢复流程

Manager 分别检查 gRPC 心跳和 WebSocket 任务连接。新版 Agent 接入时先完成双向探测，之后每 10 秒探测一次，30 秒无回应即断开。Agent 在连接失败后等待 3 秒重试。心跳仍在时，连续 3 次采样检测到任务通道断开会触发独立告警，通道恢复后自动解除。旧版 Agent 保留原连接方式。

自动监听模式（`auto:9100`，管理页面绑定回环地址）下，Manager 每 5 秒核对到各机器的监听地址。地址变化时向 Agent 的 UDP 19101 端口发送签名通知。若 Mac 无法主动发包，配置了 `manager_route_name` 的 Agent 启动时会查询 Mac 的 `.local` 名称，持续收不到任务探测时每 30 秒重试。此方式需要同一局域网内的 mDNS（UDP 5353）可达。

Agent 对发现的候选地址发起随机挑战，用安装时下发的 `manager_route_public_key` 核验签名和机器 ID，并检查 gRPC 端口。验证成功后才原子更新单个内网 IPv4 的 HTTP 和 gRPC 配置。显式域名、HTTPS 和多地址列表不参与自动发现。迁移 Manager 时请安全保留状态目录中的 `manager-route.seed`，丢失后需通过可信安装渠道重新下发公钥。

```mermaid
sequenceDiagram
    participant R as RecoveryService
    participant SSH as SSH
    participant A as Agent
    participant DB as SQLite

    loop 每 10 秒
        R->>DB: 扫描离线 Agent 及任务通道断开超过 1 分钟的机器
        R->>R: 检查冷却抑制
        R->>DB: 创建恢复任务
        R->>SSH: 检查 Agent 服务状态
        SSH-->>R: systemctl status gmha-agent

        alt 服务未运行
            R->>SSH: systemctl start gmha-agent
        else 服务异常
            R->>SSH: systemctl restart gmha-agent
        end

        R->>DB: 更新状态 (waiting_heartbeat)
        R->>R: 等待新心跳和任务通道恢复

        alt 两条通道均已恢复
            R->>DB: 标记成功 (succeeded)
        else 超时未恢复
            R->>DB: 标记失败 (failed)
        end
    end
```

### 5.5 故障转移流程

```mermaid
stateDiagram-v2
    [*] --> INIT
    INIT --> CHECK_OLD_MASTER: 检查旧主状态
    CHECK_OLD_MASTER --> ACQUIRE_FAILOVER_LOCK: 获取故障转移锁
    ACQUIRE_FAILOVER_LOCK --> FENCE_OLD_MASTER: 隔离旧主
    FENCE_OLD_MASTER --> CHECK_VIP_CONFLICT: 检查 VIP 冲突
    CHECK_VIP_CONFLICT --> SELECT_FIRST_CANDIDATE: 选择候选节点
    SELECT_FIRST_CANDIDATE --> WAIT_RELAY_REPLAY: 等待 Relay 回放
    WAIT_RELAY_REPLAY --> RESELECT_CANDIDATE: 重新选择候选
    RESELECT_CANDIDATE --> BINLOG_RESCUE: Binlog 救援
    BINLOG_RESCUE --> PROMOTE_NEW_MASTER: 提升新主
    PROMOTE_NEW_MASTER --> MOVE_VIP: 漂移 VIP
    MOVE_VIP --> VERIFY_NEW_MASTER: 验证新主
    VERIFY_NEW_MASTER --> REPOINT_REPLICAS: 重定向从库
    REPOINT_REPLICAS --> DONE: 完成

    FENCE_OLD_MASTER --> FAILED: 隔离失败
    WAIT_RELAY_REPLAY --> FAILED: 回放超时
    PROMOTE_NEW_MASTER --> FAILED: 提升失败
    MOVE_VIP --> FAILED: VIP 漂移失败
```

---

## 6. 动态指标采集架构

```mermaid
graph TB
    subgraph "Manager 端"
        CONFIG["动态采集配置<br/>BuildDefaultDynamicCollectConfig<br/>BuildDefaultMySQLDynamicCollectConfig"]
        HS["HeartbeatService<br/>管理采集配置版本"]
    end

    subgraph "Agent 端"
        DM["HostDynamicManager<br/>主机指标采集管理"]
        MM["MySQLDynamicManager<br/>MySQL 指标采集管理"]
        REG["CollectorRegistry<br/>采集器注册表"]
        BUILTIN["BuiltinCollectors<br/>内置采集器"]
        COMMAND["CommandCollectors<br/>命令采集器"]
    end

    subgraph "采集器类型"
        CPU["CPU 使用率"]
        MEM["内存使用率"]
        DISK["磁盘 IO"]
        NET["网络流量"]
        MYSQL_C["MySQL 连接/复制/性能/存储"]
    end

    CONFIG -->|"gRPC 心跳下发"| HS
    HS -->|"HeartbeatResponse"| DM
    HS -->|"HeartbeatResponse"| MM

    DM --> REG
    MM --> REG
    REG --> BUILTIN
    REG --> COMMAND

    BUILTIN --> CPU & MEM & DISK & NET
    BUILTIN --> MYSQL_C
    COMMAND --> MYSQL_C

    DM -->|"HeartbeatRequest"| HS
    MM -->|"HeartbeatRequest"| HS
```

### 指标分类

| 类别 | 指标数量 | 采集间隔 | 说明 |
|------|----------|----------|------|
| 主机基础指标 | 16 | 1秒 | CPU、内存、IO、负载、NTP、SSH、inode、MySQL存活 |
| MySQL 连接 | 17 | 1-10秒 | 连接数、线程状态、连接使用率 |
| MySQL 复制 | 14 | 1-30秒 | 主从延迟、IO/SQL线程、Relay Log、半同步 |
| MySQL 性能 | 38 | 1-300秒 | QPS、TPS、慢SQL、锁等待、临时表、全表扫描 |
| MySQL 存储 | 32 | 5-300秒 | Buffer Pool、Binlog、Redo、Undo、文件句柄 |
| MySQL 拓扑 | 4 | 1-10秒 | server_id、角色、主库变化 |
| MySQL 变量 | 3 | 1-300秒 | read_only、super_read_only、慢查询阈值 |

---

## 7. 技术栈

| 组件 | 技术 | 说明 |
|------|------|------|
| 语言 | Go 1.24.3 | 主要开发语言 |
| 数据库 | SQLite (modernc.org/sqlite) | 纯 Go 实现，无 CGo 依赖 |
| RPC | gRPC (google.golang.org/grpc) | Agent-Manager 心跳双向流 |
| SSH | golang.org/x/crypto/ssh | SSH 连接和免密配置 |
| MySQL 驱动 | github.com/go-sql-driver/mysql | Agent 端直连 MySQL |
| 终端 UI | golang.org/x/term | 交互式 CLI 菜单 |

---

## 8. 目录结构总览

```
GMHA/
├── api/proto/                    # Protobuf 定义
│   └── agent_heartbeat.proto     # 心跳 gRPC 服务定义
├── cmd/                          # 程序入口
│   ├── gmha/main.go              # 管理端入口
│   └── agent/main.go             # Agent 端入口
├── configs/                      # 配置文件
│   ├── profiles/mysql/           # MySQL 配置档案 (default/prod/oltp/test)
│   ├── profiles/sysctl/          # 系统内核参数档案
│   └── templates/mysql/          # MySQL 配置模板 (my.cnf/systemd/limits/sysctl)
├── internal/                     # 核心业务代码
│   ├── agent/                    # Agent 端实现
│   │   ├── core/                 # 核心组件 (dispatcher/heartbeat/register/reporter)
│   │   ├── handler/              # 任务处理器 (exec/collect/mysql_install/...)
│   │   ├── collect/              # 系统指标采集器 (cpu/disk/memory/network/os)
│   │   ├── dynamic/              # 动态主机指标采集
│   │   ├── mysqldynamic/         # 动态 MySQL 指标采集
│   │   ├── mysqlcheck/           # MySQL 心跳检查
│   │   └── selfcheck/            # Agent 自检
│   ├── app/                      # 应用服务层
│   ├── domain/                   # 领域模型层
│   │   ├── agent/                # Agent 实体
│   │   ├── machine/              # 机器实体
│   │   ├── cluster/              # 集群实体
│   │   ├── credential/           # SSH 凭据
│   │   ├── heartbeat/            # 心跳实体
│   │   ├── ha/                   # 高可用实体
│   │   ├── task/                 # 任务实体
│   │   ├── recovery/             # 恢复实体
│   │   └── dynamic/              # 动态采集实体
│   ├── infrastructure/           # 基础设施层
│   │   ├── persistence/sqlite/   # SQLite 仓储实现
│   │   ├── ssh/                  # SSH 基础设施
│   │   └── render/               # 模板渲染引擎
│   ├── interface/                # 接口适配层
│   │   ├── cli/command/          # CLI 子命令
│   │   ├── cli/menu/             # 交互式菜单
│   │   ├── http/                 # HTTP API
│   │   └── grpc/                 # gRPC 服务
│   ├── usecase/                  # 用例层
│   │   ├── machine/              # 机器用例
│   │   ├── agent/                # Agent 用例
│   │   └── task/                 # 任务用例
│   ├── mysql/                    # MySQL 工具 (计算器/包选择/账号/配置)
│   ├── collect/                  # 信息采集
│   ├── platform/                 # 平台层 (配置/HTTP/SQLite/SSH)
│   └── ports/                    # 端口接口
├── pkg/                          # 公共包
│   ├── api/v1/                   # 共享 API 类型
│   └── rpc/heartbeat/            # gRPC 心跳服务定义
├── scripts/                      # 脚本和模板
├── software/                     # MySQL/Keepalived 安装包
├── go.mod                        # Go 模块定义
└── go.sum                        # 依赖校验
```

---

## 9. 状态机

### 9.1 机器状态机

```mermaid
stateDiagram-v2
    [*] --> pending: 纳管请求
    pending --> ssh_connected: SSH 连接测试通过
    pending --> ssh_failed: SSH 连接失败
    ssh_connected --> ssh_trust_ready: SSH 免密配置成功
    ssh_trust_ready --> agent_installing: 开始安装 Agent
    agent_installing --> agent_online: Agent 心跳上线
    agent_installing --> agent_error: 安装失败
    agent_online --> agent_error: Agent 异常
    agent_error --> agent_installing: 重试安装
```

### 9.2 Agent 心跳状态机

```mermaid
stateDiagram-v2
    [*] --> INIT: Agent 注册
    INIT --> ONLINE: 首次心跳
    ONLINE --> SUSPECT: 心跳超时 (2个周期)
    SUSPECT --> ONLINE: 心跳恢复
    SUSPECT --> DEGRADED: 持续超时 (4个周期)
    DEGRADED --> ONLINE: 心跳恢复
    DEGRADED --> OFFLINE: 确认离线 (6个周期)
    OFFLINE --> ONLINE: 心跳恢复
```

### 9.3 任务状态机

```mermaid
stateDiagram-v2
    [*] --> pending: 任务创建
    pending --> sent: 分发给 Agent
    sent --> running: Agent 开始执行
    running --> success: 执行成功
    running --> failed: 执行失败
```

### 9.4 恢复任务状态机

```mermaid
stateDiagram-v2
    [*] --> pending: 检测到离线
    pending --> confirming: 确认离线
    confirming --> executing: SSH 检查
    executing --> waiting_heartbeat: 服务已启动
    waiting_heartbeat --> succeeded: 心跳恢复
    waiting_heartbeat --> failed: 超时未恢复
    executing --> failed: SSH 操作失败
    pending --> suppressed: 冷却抑制
```

---

### 隔离故障演练

在安装了 Go 和 Docker 且已有对应官方 MySQL 镜像的开发机上运行。脚本创建内部网络和六个一次性数据库容器，仅对其中两个测试主库执行强制停止。退出时清理容器、匿名卷和网络。

```bash
MYSQL_IMAGE=mysql:8.0 bash scripts/ha-drill.sh
MYSQL_IMAGE=mysql:8.4 bash scripts/ha-drill.sh
```

演练直接调用 Manager 的巡检、告警和切换代码，使用内存仓库记录事件。它不会向线上告警中心发送演练事件。计时从请求停机开始，到测试观察到可写节点结束，不包含线上巡检等待、Router、VIP 和业务重连时间。

- MGR 依赖剩余多数成员选主，验证旧主自动回组、唯一写节点、故障前后行校验和 GTID。
- 一主多从预先为旧主配置下次启动时的持久隔离。测试暂停一个从库的 SQL 线程，确认在旧主不可达、回放未完成时均拒绝提升。回放完成后检验重新指向、写入与告警解除。

### 异步复制切换范围

Manager 通过集群告警报告主库不可达、离线或只读。后台自动提升需要显式设置环境变量 `GMHA_FENCED_FAILOVER_CLUSTER` 为目标集群 ID，并启用该集群的自动切换和 `safe-wait-replay-auto` 策略。演练仅在测试进程中设置此变量。

当前支持至少三台、无 VIP、无延迟或复制过滤、使用管理账号复制的单层 GTID 主从拓扑。旧主必须已由独立流程隔离，能通过管理连接验证持久化和运行时的 `offline_mode`、`super_read_only` 以及最终 GTID。旧主持续不可达时保持告警并停止提升。切换前需确认各从库与旧主 GTID 相等，候选优先级大于零。切换过程中若复制源变更失败，应先核对各实例读写状态和实际复制源，再恢复操作，避免并发手动提升。

## 10. 部署架构

```mermaid
graph TB
    subgraph "管理节点 (Manager)"
        GMHA["gmha 进程<br/>HTTP API :8080<br/>gRPC :9100"]
        SQLITE["SQLite<br/>data/manager.db"]
        GMHA --- SQLITE
    end

    subgraph "数据库节点 1"
        AGT1["agentd 进程"]
        MYSQL1["MySQL :3306"]
        AGT1 --- MYSQL1
    end

    subgraph "数据库节点 2"
        AGT2["agentd 进程"]
        MYSQL2["MySQL :3306"]
        AGT2 --- MYSQL2
    end

    subgraph "数据库节点 3"
        AGT3["agentd 进程"]
        MYSQL3["MySQL :3306"]
        AGT3 --- MYSQL3
    end

    GMHA <-.->|"gRPC + WebSocket + SSH"| AGT1
    GMHA <-.->|"gRPC + WebSocket + SSH"| AGT2
    GMHA <-.->|"gRPC + WebSocket + SSH"| AGT3

    USER["运维人员"] -->|"CLI / Web"| GMHA
```

---

## 11. 关键设计决策

1. **纯 Go SQLite**：使用 `modernc.org/sqlite` 避免 CGo 依赖，简化跨平台编译
2. **gRPC 双向流心跳**：相比 HTTP 轮询，延迟更低、支持服务端推送配置更新
3. **模板化 MySQL 安装**：通过 Go 模板 + Profile 配置档案实现 MySQL 配置的灵活定制
4. **自动恢复冷却抑制**：避免对反复失败的 Agent 进行无意义的恢复尝试
5. **候选评分算法**：故障转移时综合数据新鲜度、Relay 状态、健康分数、选举优先级等多维度评分
6. **动态指标采集**：Manager 可通过心跳流实时调整 Agent 的采集配置，无需重启
