// Package main 是 GMHA 管理端的入口程序。
// GMHA (Go MySQL High Availability) 是一个 MySQL 高可用管理平台，提供机器纳管、Agent 部署、
// MySQL 实例生命周期管理、心跳监控、自动恢复和计划性故障转移等功能。
// 本文件是管理端 (gmha) 的主入口，支持多种运行模式：
//   - 无参数：启动交互式 CLI 菜单
//   - start cli：启动交互式 CLI 菜单
//   - start web：启动 HTTP + gRPC 服务端
//   - serve：直接启动服务端模式
//   - 子命令：执行 machine/cluster/vip/failover/mysql/agent/task 等子命令
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gmha/internal/app"
	"gmha/internal/buildinfo"
	"gmha/internal/interface/cli/command"
	"gmha/internal/interface/cli/menu"
	grpciface "gmha/internal/interface/grpc"
	httpiface "gmha/internal/interface/http"
)

// main 是程序入口函数，负责解析命令行参数并根据参数选择运行模式。
// 支持的运行模式：
//   - "serve" 子命令：直接启动 HTTP/gRPC 服务
//   - "start web"：启动 Web 服务模式
//   - "start cli"：启动 CLI 交互菜单
//   - 无参数：默认启动 CLI 交互菜单
//   - 其他子命令：委托给 command.Root 处理
func main() {
	if len(os.Args) == 2 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Println(buildinfo.CurrentVersion())
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		if err := runServe(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	root := flag.NewFlagSet("gmha", flag.ExitOnError)
	dbPath := root.String("db", "./data/manager.db", "SQLite 数据库路径（兼容参数）")
	dbDriver := root.String("db-driver", "sqlite", "元数据数据库驱动：sqlite、mysql、postgres")
	dbDSN := root.String("db-dsn", "", "数据库连接串；SQLite 留空时使用 --db")
	managerPublicKey := root.String("manager-pubkey", "", "管理端 SSH 公钥路径")
	agentBinaryPath := root.String("agent-binary", "./bin/agentd", "Agent 二进制路径")
	managerHTTPAddr := root.String("manager-http-addr", app.DefaultManagerHTTPAddr(), "Manager HTTP 地址")
	managerGRPCAddr := root.String("manager-grpc-addr", "", "Manager gRPC 地址，默认根据 HTTP 地址推导为同主机:9100")
	_ = root.Parse(os.Args[1:])
	args := root.Args()

	if len(args) > 0 && args[0] == "start" && len(args) > 1 && args[1] == "web" {
		if err := runServe(args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	cfg := app.Config{
		DBPath:           *dbPath,
		DatabaseDriver:   *dbDriver,
		DatabaseDSN:      *dbDSN,
		StateDir:         os.Getenv("GMHA_STATE_DIR"),
		ManagerPublicKey: *managerPublicKey,
		AgentBinaryPath:  *agentBinaryPath,
		ManagerHTTPAddr:  *managerHTTPAddr,
		ManagerGRPCAddr:  app.NormalizeManagerGRPCAddr(*managerHTTPAddr, *managerGRPCAddr),
	}

	core, err := app.New(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer core.Close()

	if len(args) == 0 {
		if err := menu.NewMainMenu(core).Run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	if args[0] == "start" {
		if err := runStart(core, args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	if err := command.NewRoot(core).Run(args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// runStart 处理 "gmha start" 子命令，根据第二个参数决定启动 CLI 菜单还是 Web 服务。
// 参数：
//   - core: 应用核心实例，包含所有服务和仓储
//   - args: 子命令参数，"cli" 启动交互菜单，"web" 启动 HTTP/gRPC 服务
func runStart(core *app.App, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("用法: gmha start cli | gmha start web")
	}
	switch args[0] {
	case "cli":
		return menu.NewMainMenu(core).Run()
	case "web":
		return runServe(args[1:])
	default:
		return fmt.Errorf("未知启动方式 %s，用法: gmha start cli | gmha start web", args[0])
	}
}

// runServe 启动 HTTP 和 gRPC 服务端。
// 该函数完成以下工作：
//  1. 解析服务端命令行参数（监听地址、数据库路径等）
//  2. 初始化应用核心实例（创建数据库、运行迁移、实例化所有服务）
//  3. 创建 HTTP 和 gRPC 监听器
//  4. 启动 gRPC 心跳服务（独立 goroutine）
//  5. 启动三个后台循环：心跳状态协调、Agent 自动恢复、任务分发
//  6. 启动 HTTP 服务（主 goroutine 阻塞）
func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := fs.String("listen", ":8080", "监听地址")
	grpcListen := fs.String("grpc-listen", ":9100", "gRPC 心跳监听地址，auto:9100 按受管机器路由动态监听")
	dbPath := fs.String("db", envDefault("GMHA_DB_PATH", "./data/manager.db"), "SQLite 数据库路径（兼容参数）")
	dbDriver := fs.String("db-driver", envDefault("GMHA_DB_DRIVER", "sqlite"), "元数据数据库驱动：sqlite、mysql、postgres")
	dbDSN := fs.String("db-dsn", os.Getenv("GMHA_DB_DSN"), "数据库连接串；SQLite 留空时使用 --db")
	managerPublicKey := fs.String("manager-pubkey", os.Getenv("GMHA_MANAGER_PUBKEY"), "管理端 SSH 公钥路径")
	agentBinaryPath := fs.String("agent-binary", "./bin/agentd", "Agent 二进制路径")
	managerHTTPAddr := fs.String("manager-http-addr", app.DefaultManagerHTTPAddr(), "Manager HTTP 地址")
	managerGRPCAddr := fs.String("manager-grpc-addr", "", "Manager gRPC 地址，默认根据 HTTP 地址推导为同主机:9100")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := waitForPreviousManager(); err != nil {
		return err
	}

	if host, port, err := net.SplitHostPort(*grpcListen); err == nil && host == "auto" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("invalid auto gRPC port: %s", port)
		}
		advertised, _ := app.SplitManagerGRPCAddr(app.NormalizeManagerGRPCAddr(*managerHTTPAddr, *managerGRPCAddr))
		*managerGRPCAddr = net.JoinHostPort(advertised, port)
	}
	runtimeCfg := app.ManagerRuntimeConfig{
		ListenHTTP:       *listen,
		ListenGRPC:       *grpcListen,
		DBPath:           *dbPath,
		DatabaseDriver:   *dbDriver,
		DatabaseDSN:      *dbDSN,
		ManagerPublicKey: *managerPublicKey,
		AgentBinaryPath:  *agentBinaryPath,
		ManagerHTTPAddr:  *managerHTTPAddr,
		ManagerGRPCAddr:  app.NormalizeManagerGRPCAddr(*managerHTTPAddr, *managerGRPCAddr),
	}
	core, err := app.New(app.Config{
		DBPath:             *dbPath,
		DatabaseDriver:     *dbDriver,
		DatabaseDSN:        *dbDSN,
		StateDir:           os.Getenv("GMHA_STATE_DIR"),
		ManagerPublicKey:   *managerPublicKey,
		AgentBinaryPath:    *agentBinaryPath,
		ManagerHTTPAddr:    *managerHTTPAddr,
		ManagerGRPCAddr:    app.NormalizeManagerGRPCAddr(*managerHTTPAddr, *managerGRPCAddr),
		ManagerSourceDir:   os.Getenv("GMHA_MANAGER_SOURCE_DIR"),
		ManagerAutoRebuild: managerAutoRebuildEnabled(),
	})
	if err != nil {
		return err
	}
	defer core.Close()

	httpLis, err := net.Listen("tcp", *listen)
	if err != nil {
		return fmt.Errorf("http listen failed on %s: %w", *listen, err)
	}
	defer httpLis.Close()

	bind := *grpcListen
	if host, port, err := net.SplitHostPort(bind); err == nil && host == "auto" {
		bind = net.JoinHostPort("127.0.0.1", port)
		core.RecoveryService.Routes = &app.AgentRoutes{}
	}
	grpcLis, err := net.Listen("tcp", bind)
	if err != nil {
		return fmt.Errorf("grpc listen failed on %s: %w", *grpcListen, err)
	}
	defer grpcLis.Close()
	// 监听器创建成功后再登记，避免端口占用或配置错误产生“幽灵运行”状态。
	// 直接执行、systemd 启动和控制台守护启动都会进入这里，因此都可被扫描到。
	if err := core.ManagerRuntime.RegisterCurrentProcess(runtimeCfg); err != nil {
		return fmt.Errorf("register manager runtime failed: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := core.ManagerHA.Start(ctx, runtimeCfg); err != nil {
		return fmt.Errorf("register manager HA node failed: %w", err)
	}
	go func() {
		if err := grpciface.ServeWithRoutes(ctx, core.HeartbeatService, grpcLis, core.RecoveryService.Routes, core.MachineService); err != nil {
			fmt.Fprintln(os.Stderr, err)
			stop()
		}
	}()
	go runHeartbeatReconcile(ctx, core)
	go runHeartbeatHistoryCleanup(ctx, core)
	go runRecoveryLoop(ctx, core)
	go runTaskDispatchLoop(ctx, core)
	return httpiface.ServeListener(ctx, core, httpLis)
}

// managerAutoRebuildEnabled defaults to on only for a source checkout. A
// packaged deployment has no go.mod/cmd tree and therefore remains unaffected;
// GMHA_MANAGER_AUTO_REBUILD can explicitly enable or disable the behavior.
func managerAutoRebuildEnabled() bool {
	if raw := strings.TrimSpace(os.Getenv("GMHA_MANAGER_AUTO_REBUILD")); raw != "" {
		enabled, err := strconv.ParseBool(raw)
		return err == nil && enabled
	}
	info, err := os.Stat("go.mod")
	if err != nil || info.IsDir() {
		return false
	}
	info, err = os.Stat(filepath.Join("cmd", "gmha"))
	return err == nil && info.IsDir()
}

// runHeartbeatHistoryCleanup runs retention independently from heartbeat
// ingestion. Normal history is deleted every two hours in bounded batches;
// abnormal heartbeats and failed metric samples are retained for investigation.
func runHeartbeatHistoryCleanup(ctx context.Context, core *app.App) {
	if core.HeartbeatService == nil {
		return
	}
	// Process any backlog once after the listeners are ready, then keep the
	// regular two-hour cadence. Cleanup itself yields between small batches.
	_, _ = core.HeartbeatService.CleanupHistory(ctx)
	ticker := time.NewTicker(core.HeartbeatService.HistoryCleanupInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = core.HeartbeatService.CleanupHistory(ctx)
		}
	}
}

func envDefault(name, fallback string) string {
	if value := os.Getenv(name); strings.TrimSpace(value) != "" {
		return value
	}
	return fallback
}

// waitForPreviousManager is used only by a Web-console self-restart. The new
// daemon is created before the old one receives SIGTERM, then waits here until
// the HTTP/gRPC ports have been released.
func waitForPreviousManager() error {
	raw := os.Getenv("GMHA_WAIT_FOR_PID")
	if raw == "" {
		return nil
	}
	pid, err := strconv.Atoi(raw)
	if err != nil || pid <= 0 {
		return fmt.Errorf("invalid GMHA_WAIT_FOR_PID %q", raw)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	// 即使父进程尚未回收退出进程，TCP 监听也已经释放；继续启动可由
	// net.Listen 给出更准确的端口占用错误。
	return nil
}

// runHeartbeatReconcile 启动心跳状态协调循环。
// 该循环按照 HeartbeatService 配置的 TickInterval（默认5秒）定期执行，
// 检查所有 Agent 的心跳状态，将超时未收到心跳的 Agent 从 ONLINE 转为 SUSPECT，
// 再超时则转为 OFFLINE，实现 Agent 存活状态的自动管理。
func runHeartbeatReconcile(ctx context.Context, core *app.App) {
	ticker := time.NewTicker(core.HeartbeatService.TickInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = core.HeartbeatService.Reconcile(ctx)
		}
	}
}

// runRecoveryLoop 启动 Agent 自动恢复循环。
// 该循环按照 RecoveryService 配置的 TickInterval（默认10秒）定期执行，
// 扫描所有离线的 Agent，通过 SSH 检查 Agent 服务状态，尝试自动启动或重启 Agent 服务，
// 并等待心跳恢复。支持冷却抑制机制，避免对反复失败的 Agent 进行无意义的恢复尝试。
func runRecoveryLoop(ctx context.Context, core *app.App) {
	if core.RecoveryService == nil {
		return
	}
	ticker := time.NewTicker(core.RecoveryService.TickInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := core.RecoveryService.ScanAndRecover(ctx); err != nil {
				fmt.Fprintln(os.Stderr, "Agent recovery:", err)
			}
		}
	}
}

// runTaskDispatchLoop 启动任务分发循环。
// 该循环每2秒执行一次，从数据库中查询状态为 "pending" 的任务，
// 通过 WebSocket 连接将任务推送给对应的 Agent 执行，每次最多分发50个任务。
func runTaskDispatchLoop(ctx context.Context, core *app.App) {
	if core.TaskService == nil {
		return
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = core.TaskService.DispatchPending(ctx, 50)
		}
	}
}
