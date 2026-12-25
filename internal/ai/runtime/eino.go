// Package runtime isolates Eino from GMHA's authorization and execution code.
// Each run owns a non-streaming model, a fixed set of readers and a bounded trace.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	ai "gmha/internal/domain/ai"
)

const MaxRounds = 8
const MaxCalls = 12
const MaxResultBytes = 12288

type Reader struct {
	Name, Description, Target string
	Read                      func(context.Context, string) (any, error)
}

type Config struct {
	Model     string
	Anthropic bool
	Request   func(context.Context, map[string]any) ([]byte, error)
	Readers   []Reader
}

type session struct {
	config Config
	trace  *ai.Investigation
	seen   map[string]int
	calls  int
}
type readerTool struct {
	Reader
	session *session
}

func (t readerTool) Info(context.Context) (*schema.ToolInfo, error) {
	params := map[string]*schema.ParameterInfo{}
	if t.Target != "" {
		params["target_id"] = &schema.ParameterInfo{Type: schema.String, Desc: t.Target, Required: true}
	}
	return &schema.ToolInfo{Name: t.Name, Desc: t.Description, ParamsOneOf: schema.NewParamsOneOfByParams(params)}, nil
}

func (t readerTool) InvokableRun(ctx context.Context, input string, _ ...tool.Option) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	start := time.Now()
	trace := ai.ToolObservation{Name: t.Name, Label: t.Description, StartedAt: start.UTC()}
	defer func() {
		trace.DurationMS = time.Since(start).Milliseconds()
		t.session.trace.Tools = append(t.session.trace.Tools, trace)
	}()
	var args map[string]string
	if json.Unmarshal([]byte(input), &args) != nil || args == nil || len(args) > 1 || (t.Target == "" && len(args) != 0) || (t.Target != "" && strings.TrimSpace(args["target_id"]) == "") || len(args["target_id"]) > 160 {
		trace.Status = "invalid"
		return `{"error":"参数无效，请按工具定义填写准确 ID"}`, nil
	}
	target := strings.TrimSpace(args["target_id"])
	key := t.Name + "\x00" + target
	t.session.seen[key]++
	if t.session.seen[key] > 2 {
		trace.Status = "limited"
		return `{"error":"重复查询已限制，请使用已有证据或说明信息不足"}`, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	value, err := t.Read(readCtx, target)
	if err != nil || readCtx.Err() != nil {
		trace.Status = "unavailable"
		return `{"error":"目标不存在、未授权或采集不可用，不能据此推断故障或执行变更"}`, nil
	}
	raw, err := json.Marshal(map[string]any{"observed_at": time.Now().UTC(), "data": value})
	if err != nil || len(raw) > MaxResultBytes {
		trace.Status = "limited"
		return `{"error":"结果超限，请缩小范围"}`, nil
	}
	trace.Status = "ok"
	trace.Target = target
	return string(raw), nil
}

func Run(ctx context.Context, c Config, messages []map[string]string) (string, *ai.Investigation, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	trace := &ai.Investigation{Engine: "Eino ADK"}
	s := &session{config: c, trace: trace, seen: map[string]int{}}
	tools := make([]tool.BaseTool, 0, len(c.Readers))
	for _, r := range c.Readers {
		tools = append(tools, readerTool{r, s})
	}
	agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name: "gmha_dba", Description: "GMHA 只读运维调查", Model: &chatModel{run: s}, MaxIterations: MaxRounds,
		ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{Tools: tools, ExecuteSequentially: true}},
	})
	if err != nil {
		return "", trace, err
	}
	input := make([]*schema.Message, 0, len(messages))
	for _, m := range messages {
		input = append(input, &schema.Message{Role: schema.RoleType(m["role"]), Content: m["content"]})
	}
	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: agent})
	iter := runner.Run(ctx, input)
	var answer string
	for {
		event, ok := iter.Next()
		if !ok {
			break
		}
		if event.Err != nil {
			return "", trace, fmt.Errorf("Eino 调查失败: %w", event.Err)
		}
		if event.Output == nil || event.Output.MessageOutput == nil {
			continue
		}
		msg, err := event.Output.MessageOutput.GetMessage()
		if err != nil {
			return "", trace, err
		}
		if msg != nil && msg.Role == schema.Assistant && len(msg.ToolCalls) == 0 {
			answer = msg.Content
		}
	}
	if err := ctx.Err(); err != nil {
		return "", trace, err
	}
	if strings.TrimSpace(answer) == "" {
		return "", trace, errors.New("未获得最终答复，未提交变更")
	}
	return answer, trace, nil
}
