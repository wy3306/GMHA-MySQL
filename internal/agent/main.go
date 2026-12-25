// Package agent 是 GMHA 代理进程的入口包，负责启动心跳上报、任务接收、动态指标采集等核心流程。
package agent

import (
	"context"
	"fmt"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	agentcollect "gmha/internal/agent/collect"
	agentcore "gmha/internal/agent/core"
	agentdynamic "gmha/internal/agent/dynamic"
	agenthandler "gmha/internal/agent/handler"
	"gmha/internal/agent/mysqlcheck"
	agentmysqldynamic "gmha/internal/agent/mysqldynamic"
	"gmha/internal/agent/selfcheck"
	"gmha/internal/buildinfo"
	dynamicdomain "gmha/internal/domain/dynamic"
	hbdomain "gmha/internal/domain/heartbeat"
	hbgrpc "gmha/pkg/rpc/heartbeat"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Run 启动代理主循环，包括注册任务处理器、建立 gRPC 心跳流、启动动态指标采集，并定时发送心跳包。
func Run(ctx context.Context, cfg Config) error {
	dispatcher := agentcore.NewDispatcher(
		agenthandler.NewExecHandler(cfg.ManagerHTTPAddr, cfg.InstallDir),
		agenthandler.NewMySQLUpgradeHandler(cfg.ManagerHTTPAddr, cfg.InstallDir),
		agenthandler.NewCollectMachineInfoHandler(agentcollect.NewMachineCollector()),
		agenthandler.NewCollectStaticInfoHandler(agentcollect.NewStaticCollector(cfg.InstallDir)),
		agenthandler.NewMySQLInstallHandler(cfg.ManagerHTTPAddr, cfg.InstallDir),
		agenthandler.NewMySQLUninstallHandler(cfg.InstallDir),
		agenthandler.NewMySQLTopologyHandler(),
		agenthandler.NewFlameGraphHandler(),
	)
	startedAt := time.Now().UTC()
	var lastProbe atomic.Int64
	updates := make(chan Config)
	go watchRoute(ctx, cfg, func() bool { return time.Since(time.Unix(lastProbe.Load(), 0)) < 30*time.Second }, updates)
	for ctx.Err() == nil {
		session, cancel := context.WithCancel(ctx)
		receiver := agentcore.NewReceiver(strings.Join(cfg.ManagerHTTPAddrs, ","), cfg.AgentID, cfg.MachineID, dispatcher)
		receiver.InstallDir = cfg.InstallDir
		receiver.TaskContext = ctx
		receiver.OnProbe = func() { lastProbe.Store(time.Now().Unix()) }
		done := make(chan struct{})
		go func(current Config) {
			defer close(done)
			retryHeartbeat(session, 5*time.Second, func(c context.Context) error { return runHeartbeatSession(c, current, startedAt) })
		}(cfg)
		go receiver.Run(session)
		select {
		case <-ctx.Done():
		case cfg = <-updates:
		}
		cancel()
		<-done
	}
	return nil
}

// Keep task execution alive while the heartbeat transport reconnects.
func retryHeartbeat(ctx context.Context, delay time.Duration, session func(context.Context) error) error {
	for ctx.Err() == nil {
		err := session(ctx)
		if ctx.Err() != nil {
			return nil
		}
		log.Printf("heartbeat disconnected: %v; retry in %s", err, delay)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
	return nil
}

func runHeartbeatSession(ctx context.Context, cfg Config, startedAt time.Time) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn, err := dialManager(ctx, cfg.ManagerGRPCAddrs)
	if err != nil {
		return err
	}
	defer conn.Close()

	client := hbgrpc.NewHeartbeatServiceClient(conn)
	stream, err := client.StreamHeartbeat(ctx)
	if err != nil {
		return err
	}

	registry := agentdynamic.NewCollectorRegistry()
	mysqlConfigPath := filepath.Join(cfg.InstallDir, mysqlcheck.DefaultConfigFile)
	agentdynamic.RegisterBuiltinCollectors(registry, mysqlConfigPath)
	dynamicManager := agentdynamic.NewDynamicCollectManager(cfg.AgentID, registry)
	dynamicManager.Start(ctx, dynamicdomain.BuildDefaultDynamicCollectConfig())
	defer dynamicManager.StopDynamicCollectors()

	mysqlRegistry := agentmysqldynamic.NewCollectorRegistry()
	agentmysqldynamic.RegisterBuiltinMySQLCollectors(mysqlRegistry)
	mysqlDynamicManager := agentmysqldynamic.NewMultiInstanceMySQLDynamicCollectManager(cfg.AgentID, mysqlRegistry, func() ([]*agentmysqldynamic.CollectEnv, error) {
		return agentmysqldynamic.BuildCollectEnvs(mysqlConfigPath)
	})
	mysqlDynamicManager.Start(ctx, dynamicdomain.BuildDefaultMySQLDynamicCollectConfig())
	defer mysqlDynamicManager.StopMySQLDynamicCollectors()

	recvErrors := make(chan error, 1)
	recvDone := make(chan struct{})
	defer func() {
		cancel()
		_ = conn.Close()
		<-recvDone
	}()
	log.Printf("heartbeat connected")
	go func() {
		defer close(recvDone)
		for {
			resp, recvErr := stream.Recv()
			if recvErr != nil {
				recvErrors <- recvErr
				return
			}
			if resp.DynamicCollect != nil {
				dynamicManager.UpdateCollectConfig(ctx, *resp.DynamicCollect)
			}
			if resp.MySQLDynamicCollect != nil {
				mysqlDynamicManager.UpdateMySQLDynamicCollectConfig(ctx, *resp.MySQLDynamicCollect)
			}
		}
	}()

	hostname, _ := os.Hostname()
	bootID := startedAt.Format("20060102T150405") + "-" + hostname
	streamID := startedAt.Format("20060102T150405") + "-" + randString(8)
	checker := selfcheck.NewChecker(cfg.InstallDir)
	ticker := time.NewTicker(cfg.HeartbeatInterval)
	defer ticker.Stop()

	var seq uint64
	for {
		overall, summary, checks := checker.Run(ctx)
		req := &hbgrpc.HeartbeatRequest{
			Identity: hbgrpc.AgentIdentity{
				AgentID:   cfg.AgentID,
				MachineID: cfg.MachineID,
				Hostname:  hostname,
				Version:   buildinfo.CurrentVersion(),
				BootID:    bootID,
			},
			Runtime: hbgrpc.AgentRuntime{
				SentAtUnixMS:        time.Now().UTC().UnixMilli(),
				Seq:                 seq,
				UptimeSec:           uint64(time.Since(startedAt).Seconds()),
				HeartbeatIntervalMS: uint32(cfg.HeartbeatInterval.Milliseconds()),
				StreamID:            streamID,
			},
			Health: hbgrpc.AgentHealth{
				Overall: string(overall),
				Summary: summary,
				Checks:  mapChecks(checks),
			},
			Metrics:      dynamicManager.LastBatch(),
			MySQLMetrics: mysqlDynamicManager.LastBatch(),
		}
		if err := stream.Send(req); err != nil {
			return err
		}
		seq++
		select {
		case <-ctx.Done():
			return nil
		case err := <-recvErrors:
			return fmt.Errorf("receive heartbeat: %w", err)
		case <-ticker.C:
		}
	}
}

// dialManager 顺序尝试 Manager 地址候选。候选由安装端根据同网段与所有活动网卡生成；
// 显式 DNS 地址也会保留，因此 Manager IP 变化后 Agent 重启即可重新解析并接入。
func dialManager(ctx context.Context, candidates []string) (*grpc.ClientConn, error) {
	if len(candidates) == 0 {
		return nil, fmt.Errorf("manager_grpc_addr is required")
	}
	var failures []string
	for _, target := range candidates {
		dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		conn, err := grpc.DialContext(dialCtx, target,
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithDefaultCallOptions(grpc.ForceCodec(hbgrpc.JSONCodec{})),
			grpc.WithBlock(),
		)
		cancel()
		if err == nil {
			return conn, nil
		}
		failures = append(failures, target+": "+err.Error())
	}
	return nil, fmt.Errorf("all manager grpc addresses unavailable: %s", strings.Join(failures, "; "))
}

// mapChecks 将领域层健康检查结果转换为 gRPC 心跳协议的健康检查格式。
func mapChecks(items []hbdomain.HealthCheck) []hbgrpc.HealthCheck {
	out := make([]hbgrpc.HealthCheck, 0, len(items))
	for _, item := range items {
		out = append(out, hbgrpc.HealthCheck{
			Name:            item.Name,
			Status:          string(item.Status),
			Detail:          item.Detail,
			CheckedAtUnixMS: item.CheckedAt.UnixMilli(),
		})
	}
	return out
}

func randString(n int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]byte, n)
	for i := range out {
		out[i] = letters[rand.Intn(len(letters))]
	}
	return string(out)
}
