# GMHA macOS 安装包

此安装包同时支持 Apple Silicon 与 Intel Mac，要求 macOS 12 Monterey 或更高版本。

## 安装与启动

1. 在 Finder 中按住 Control 点击 `gmha-V0.3.2-macos-universal.pkg`，选择“打开”，
   按提示将 GMHA 安装到“应用程序”。
2. 首次启动应用时，在 Finder 的“应用程序”中按住 Control 点击 GMHA，再选择“打开”。
3. 浏览器会打开 `http://127.0.0.1:8079`；点击“启动 Manager”，随后进入控制台。

当前安装包使用临时签名，未进行 Apple Developer ID 公证，因此首次启动需要通过
Control 点击的方式确认。应用启动后不需要保持终端窗口。

## 数据位置

GMHA 不会向应用程序包内部写入运行数据。用户数据统一保存在：

```text
~/Library/Application Support/GMHA/
```

- `data/manager.db`：SQLite 数据库
- `logs/manager.log`：Manager 日志
- `state/`：运行状态与本地设置
- `runtime/`：当前版本程序及供 Linux 受管机使用的 Agent

卸载应用不会自动删除以上数据。需要完全清理时，请先退出 GMHA，再手工删除该目录。

## 使用范围

macOS 版本用于运行 GMHA Manager 和 Web 控制台。被纳管的 MySQL 服务器仍需为受支持的
Linux 系统，并使用 systemd；安装包已内置 Linux x86_64 与 ARM64 Agent。

默认端口：

- `127.0.0.1:8079`：启动中心
- `127.0.0.1:8080`：Manager 控制台
- `127.0.0.1:9100`：Agent gRPC 心跳

如果远端 Agent 需要连接这台 Mac，请通过终端启动并设置可访问的监听地址与 Manager 地址，
同时确认 macOS 防火墙允许对应端口。
