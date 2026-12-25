package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

type chatModel struct {
	run   *session
	tools []*schema.ToolInfo
}

func (m *chatModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return &chatModel{run: m.run, tools: tools}, nil
}

func (m *chatModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

func (m *chatModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	s := m.run
	if s.trace.Rounds >= MaxRounds {
		return nil, errors.New("已达到调查轮次上限")
	}
	s.trace.Rounds++
	c := s.config
	infos := model.GetCommonOptions(&model.Options{Tools: m.tools}, opts...).Tools
	payload := map[string]any{"model": c.Model, "temperature": 0.1}
	var defs []any
	allow := map[string]bool{}
	if s.calls < MaxCalls && s.trace.Rounds < MaxRounds {
		for _, info := range infos {
			spec, e := info.ToJSONSchema()
			if e != nil {
				return nil, e
			}
			allow[info.Name] = true
			def := map[string]any{"name": info.Name, "description": info.Desc}
			if c.Anthropic {
				def["input_schema"] = spec
				defs = append(defs, def)
			} else {
				def["parameters"] = spec
				defs = append(defs, map[string]any{"type": "function", "function": def})
			}
		}
	}
	if len(defs) > 0 {
		payload["tools"] = defs
	}
	if c.Anthropic {
		system, messages := anthropicInput(input)
		payload["system"] = system
		payload["messages"] = messages
		payload["max_tokens"] = 4096
	} else {
		rows := []map[string]any{}
		for _, msg := range input {
			row := map[string]any{"role": msg.Role, "content": msg.Content}
			if len(msg.ToolCalls) > 0 {
				row["tool_calls"] = msg.ToolCalls
			}
			if msg.ToolCallID != "" {
				row["tool_call_id"] = msg.ToolCallID
			}
			if msg.ReasoningContent != "" {
				row["reasoning_content"] = msg.ReasoningContent
			}
			rows = append(rows, row)
		}
		payload["messages"] = rows
	}
	raw, err := c.Request(ctx, payload)
	if err != nil {
		return nil, err
	}
	msg, err := decodeResponse(raw, c.Anthropic)
	if err != nil {
		return nil, err
	}
	if len(msg.ToolCalls) > MaxCalls-s.calls {
		return nil, errors.New("已达到只读工具调用上限")
	}
	ids := map[string]bool{}
	for _, call := range msg.ToolCalls {
		if !allow[call.Function.Name] || call.ID == "" || ids[call.ID] || len(call.Function.Arguments) > 1024 {
			return nil, errors.New("拒绝未授权或格式错误的工具调用")
		}
		ids[call.ID] = true
	}
	s.calls += len(msg.ToolCalls)
	return msg, nil
}

func anthropicInput(input []*schema.Message) (string, []map[string]any) {
	var system string
	rows := []map[string]any{}
	var results []map[string]any
	flush := func() {
		if len(results) > 0 {
			rows = append(rows, map[string]any{"role": "user", "content": results})
			results = nil
		}
	}
	for _, msg := range input {
		if msg.Role == schema.System {
			system += msg.Content + "\n"
			continue
		}
		if msg.Role == schema.Tool {
			results = append(results, map[string]any{"type": "tool_result", "tool_use_id": msg.ToolCallID, "content": msg.Content})
			continue
		}
		flush()
		row := map[string]any{"role": msg.Role, "content": msg.Content}
		if len(msg.ToolCalls) > 0 {
			var blocks []any
			if msg.Content != "" {
				blocks = append(blocks, map[string]string{"type": "text", "text": msg.Content})
			}
			for _, call := range msg.ToolCalls {
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": call.ID, "name": call.Function.Name, "input": json.RawMessage(call.Function.Arguments)})
			}
			row["content"] = blocks
		}
		rows = append(rows, row)
	}
	flush()
	return system, rows
}

func decodeResponse(raw []byte, anthropic bool) (*schema.Message, error) {
	msg := &schema.Message{Role: schema.Assistant}
	if anthropic {
		var out struct {
			Content []struct {
				Type, ID, Name, Text string
				Input                json.RawMessage
			}
			Stop string `json:"stop_reason"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		if out.Stop == "max_tokens" {
			return nil, errors.New("模型答复被截断")
		}
		for _, b := range out.Content {
			switch b.Type {
			case "tool_use":
				msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{ID: b.ID, Type: "function", Function: schema.FunctionCall{Name: b.Name, Arguments: string(b.Input)}})
			case "text", "":
				msg.Content += b.Text
			}
		}
	} else {
		var out struct {
			Choices []struct {
				Message struct {
					Content   string
					Calls     []schema.ToolCall `json:"tool_calls"`
					Reasoning string            `json:"reasoning_content"`
				}
				Finish string `json:"finish_reason"`
			}
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		if len(out.Choices) == 0 {
			return nil, errors.New("模型未返回候选答复")
		}
		choice := out.Choices[0]
		if choice.Finish == "length" || choice.Finish == "content_filter" {
			return nil, fmt.Errorf("模型答复不完整：%s", choice.Finish)
		}
		msg.Content = choice.Message.Content
		msg.ToolCalls = choice.Message.Calls
		msg.ReasoningContent = choice.Message.Reasoning
	}
	if strings.TrimSpace(msg.Content) == "" && len(msg.ToolCalls) == 0 {
		return nil, errors.New("模型未返回文本或工具调用")
	}
	return msg, nil
}
