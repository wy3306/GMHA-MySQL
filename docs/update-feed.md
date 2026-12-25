# GMHA 在线版本发布与升级

## 从控制台升级

首次使用需要带在线更新功能的 Manager（V0.3.3 起）。旧版可在原有 Manager 升级页上传对应操作系统和架构的单文件安装包，再确认升级。受控进程会重启，安排在运维窗口执行。

1. 打开 Manager 的「内核维护」或 Agent 管理页，在「在线版本」展开更新源。默认是 `http://47.106.187.138:9188`。可填写 IP、域名、带端口的地址或 HTTPS 地址。HTTP 未写端口时使用 9188，HTTPS 默认使用 443。清空并保存可恢复默认地址。
2. 选择「检查更新」立即查询。Manager 每 4 小时自动检查一次，同时订阅服务端推送。控制台定时刷新只读取缓存。断开推送后每 5 分钟尝试恢复订阅。启动和重连时推送当前清单，之后只推送变化，空闲时发送保活消息。
3. 选择「下载并选用」。Manager 只展示本机平台的版本。Agent 由 Manager 统一下载和分发，数据库主机无需访问公网。混合架构集群要下载相同版本的两种 Linux Agent，再勾选目标。
4. 在下方确认升级。Manager 校验候选版本、备份旧程序、原子替换并重启。Agent 逐台升级并核对心跳版本。先升级一台验证，再扩大范围。推送本身不会触发安装。检查升级任务、进程状态和实际版本。
5. Manager 启动失败时，停止对应进程，使用可执行文件旁的 `.backup-旧版本` 恢复程序并按原启动方式启动。Agent 备份在安装目录下的 `agentd.backup-旧版本`。恢复前核对备份文件和配置，升级任务无法自动处理所有启动失败情形。

地址和上一次通过验签的清单保存在 Manager 状态目录的 `release-source.json`。切换地址会清除旧清单。新服务器须托管同一签名方的制品。平台管理权限控制检查、配置和下载。

## 发布

在项目根目录运行。构建主机需要 Go、Node.js 和已安装的前端依赖。首次生成的 Ed25519 私钥位于本机 `.release-private/sign.key`，已排除在 Git 之外。请独立加密备份，切勿上传到分发主机或打入软件包。其他构建机可用 `GMHA_RELEASE_KEY` 指定同一私钥的路径。公钥在 `internal/release/key.go`，变更信任密钥需要先更新客户端。

```bash
# 已构建的 V0.3.3 可直接执行部署命令
scripts/deploy-update-feed.sh V0.3.3

# 后续版本示例
scripts/build-update-feed.sh V0.3.4
GMHA_TEST_FEED="$PWD/dist/updates/V0.3.4/feed" go test -count=1 ./cmd/gmha-release ./internal/app ./internal/release -run 'Test(Release|FeedReadOnly|SignedCatalog)'
scripts/deploy-update-feed.sh V0.3.4
```

构建输出位于 `dist/updates/<版本>/`，包含两种 Linux 服务端、Linux 和 macOS 的 amd64/arm64 Manager，以及 Linux amd64/arm64 Agent。版本由构建脚本写入可执行文件。同一版本不可覆盖发布。也可使用签名命令单独指定各平台最新制品，参数是 feed 目录中的完整文件名列表，每个组件、系统、架构组合只能出现一次。清单是全量快照，未列出的平台将不再收到版本信息。

```bash
go run ./cmd/gmha-release -dir dist/feed -sign .release-private/sign.key \
  gmha-agent-V0.3.4-linux-amd64.bin gmha-manager-V0.3.3-linux-amd64.bin
```

部署默认使用 `root@47.106.187.138`，可通过 `GMHA_RELEASE_HOST` 指定其他具备 root 身份的 SSH 目标。目标机需要 Linux、systemd、nobody 用户、tar、flock、ss 和 curl。脚本先传制品，最后原子替换清单，服务端程序未变时无需重启。服务端每 25 秒检查清单是否变化，已连接的 Manager 随后收到新版本。部署时会核对本机 HTTP 响应，若已有服务的健康检查失败则尝试恢复旧服务和旧清单。

安装目录为 `/opt/gmha-release`，服务名为 `gmha-release.service`。脚本不改动防火墙或云安全组。确保 Manager 能访问 TCP 9188，或配置 HTTPS 反向代理并关闭事件流缓冲。默认 HTTP 传输不加密，签名和 SHA-256 用于检查来源及完整性，无法防止网络阻断或首次连接时重放旧清单。推荐使用 HTTPS 域名。

```bash
systemctl status gmha-release
journalctl -u gmha-release -n 50 --no-pager
curl -fsS http://127.0.0.1:9188/v1/latest
curl -N http://127.0.0.1:9188/v1/events
```

分发服务仅开放读取。GET `/v1/latest` 返回签名清单，GET `/v1/events` 返回 SSE 事件流，GET `/v1/files/<文件名>` 下载制品。旧文件保留供在途下载，后续可清理不再被清单引用的版本。撤回错误版本时应发布更高版本的修复包，已缓存较新清单的客户端会拒绝较早的清单。

Manager 的 GET `/api/v1/upgrades/overview` 返回 release 缓存。POST `/api/v1/upgrades/release` 接受以下请求体。

| 操作 | JSON |
| --- | --- |
| 立即检查 | `{"action":"check"}` |
| 切换地址 | `{"action":"configure","server":"https://updates.example.com"}` |
| 下载入库 | `{"action":"download","name":"gmha-agent-V0.3.3-linux-amd64.bin"}` |
