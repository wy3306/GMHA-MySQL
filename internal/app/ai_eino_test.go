package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	aidomain "gmha/internal/domain/ai"
)

func testInvestigation(t *testing.T, kind string, handler http.HandlerFunc) (aiModelOutput, *aidomain.Investigation, error) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	s := &AIService{http: server.Client()}
	return s.investigate(context.Background(), aidomain.Provider{Type: kind, Model: "test", BaseURL: server.URL}, []map[string]string{{"role": "system", "content": "test"}, {"role": "user", "content": "核对 Demo01"}}, map[string]any{"clusters": []map[string]any{{"id": "Demo01", "architecture": "test-architecture", "description": "hidden-description"}}})
}

func TestEinoProviderLoop(t *testing.T) {
	for _, kind := range []string{"openai", "anthropic", "deepseek"} {
		t.Run(kind, func(t *testing.T) {
			var calls atomic.Int32
			output, trace, err := testInvestigation(t, kind, func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Tools    json.RawMessage
					Messages json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				anth := kind == "anthropic"
				if !anth && r.URL.Path != "/chat/completions" {
					t.Error(r.URL.Path)
				}
				if anth != (r.URL.Path == "/messages") {
					t.Error(r.URL.Path)
				}
				if calls.Add(1) == 1 {
					if !strings.Contains(string(req.Tools), "cluster_topology") || !strings.Contains(string(req.Tools), "target_id") {
						t.Errorf("missing definitions: %s", req.Tools)
					}
					if anth {
						fmt.Fprint(w, `{"content":[{"type":"tool_use","name":"cluster_topology","id":"ref1","input":{"target_id":"Demo01"}}]}`)
					} else {
						fmt.Fprint(w, `{"choices":[{"message":{"reasoning_content":"synthetic-marker","tool_calls":[{"id":"ref1","type":"function","function":{"name":"cluster_topology","arguments":"{\"target_id\":\"Demo01\"}"}}]}}]}`)
					}
					return
				}
				msgs := string(req.Messages)
				if kind == "deepseek" && !strings.Contains(msgs, `"reasoning_content":"synthetic-marker"`) {
					t.Error("missing deepseek round-trip field")
				}
				key := "tool_call_id"
				if anth {
					key = "tool_use_id"
				}
				if !strings.Contains(msgs, `"`+key+`":"ref1"`) || !strings.Contains(msgs, "test-architecture") || strings.Contains(msgs, "hidden-description") {
					t.Errorf("invalid result %s", msgs)
				}
				if anth {
					fmt.Fprint(w, `{"content":[{"type":"text","text":"{\"answer\":\"已核对\"}"}]}`)
				} else {
					fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"answer\":\"已核对\"}"}}]}`)
				}
			})
			if err != nil || output.Answer != "已核对" || trace.Rounds != 2 || len(trace.Tools) != 1 || trace.Tools[0].Target != "Demo01" || trace.Tools[0].Status != "ok" {
				t.Fatalf("err=%v trace=%+v output=%+v", err, trace, output)
			}
		})
	}
}
func TestEinoCompatibility(t *testing.T) {
	for _, status := range []int{400, 401, 500} {
		var calls atomic.Int32
		out, trace, err := testInvestigation(t, "openai", func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				http.Error(w, "model does not support tools", status)
				return
			}
			var req map[string]any
			if json.NewDecoder(r.Body).Decode(&req) != nil || req["tools"] != nil {
				t.Error("unexpected tools")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"content":"fallback"}}]}`)
		})
		if status == 400 {
			if err != nil || !trace.Fallback || out.Answer != "fallback" || calls.Load() != 2 {
				t.Fatalf("%v %+v", err, trace)
			}
		} else if err == nil || trace.Fallback || calls.Load() != 1 {
			t.Fatalf("unexpected retry for %d", status)
		}
	}
}
func TestEinoRejectsWrites(t *testing.T) {
	_, trace, err := testInvestigation(t, "openai", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"tool_calls":[{"id":"x","type":"function","function":{"name":"execute_sql","arguments":"{}"}}]}}]}`)
	})
	if err == nil || len(trace.Tools) != 0 || trace.Fallback {
		t.Fatalf("unexpected execution %+v", trace)
	}
}
func TestEinoPermissions(t *testing.T) {
	s := &AIService{ha: &HAService{}, machines: &MachineService{}, tasks: &TaskService{}}
	ctx := WithAIReadPermissions(context.Background(), func(p string) bool { return p == "clusters.manage" })
	readers := s.aiReaders(ctx, nil)
	if len(readers) != 1 || readers[0].Name != "vip_status" {
		t.Fatal(readers)
	}
	if _, err := readers[0].Read(ctx, "unknown"); err == nil {
		t.Fatal("unknown cluster")
	}
}

func TestEinoSnapshotScope(t *testing.T) {
	ops := map[string]any{"active_alerts": "hidden", "mysql_instances": "hidden", "machines": "hidden", "clusters": []map[string]any{{"id": "demo", "mysql_instances": "hidden", "machines": "hidden", "architecture": "hidden"}}}
	ctx := WithAIReadPermissions(context.Background(), func(p string) bool { return p == "clusters.manage" })
	snapshot, _ := json.Marshal(aiPromptSnapshot(ctx, ops))
	if strings.Contains(string(snapshot), "hidden") || !strings.Contains(string(snapshot), "demo") || ops["clusters"].([]map[string]any)[0]["machines"] != "hidden" {
		t.Fatal(string(snapshot))
	}
}

func TestEinoRepeatBudget(t *testing.T) {
	var calls atomic.Int32
	_, trace, err := testInvestigation(t, "openai", func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			fmt.Fprint(w, `{"choices":[{"message":{"tool_calls":[{"id":"a","type":"function","function":{"name":"cluster_topology","arguments":"{\"target_id\":\"Demo01\"}"}},{"id":"b","type":"function","function":{"name":"cluster_topology","arguments":"{\"target_id\":\"Demo01\"}"}},{"id":"c","type":"function","function":{"name":"cluster_topology","arguments":"{\"target_id\":\"Demo01\"}"}},{"id":"d","type":"function","function":{"name":"cluster_topology","arguments":"{\"target_id\":\"invalid\"}"}}]}}]}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"Done"}}]}`)
	})
	if err != nil || len(trace.Tools) != 4 || trace.Tools[2].Status != "limited" || trace.Tools[3].Status != "unavailable" || trace.Tools[3].Target != "" {
		t.Fatalf("%v %+v", err, trace)
	}
}
