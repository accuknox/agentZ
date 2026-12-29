package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
)

type object map[string]any

const batch = `{
  "rationale": "Verify local dependency and artifact transport",
  "wait": "all",
  "steps": [
    {
      "name": "produce",
      "kind": "script",
      "timeout_seconds": 60,
      "script": {
        "interpreter": "bash",
        "source": "printf 'az25-local' | tee \"$AGENTZ_OUTPUTS/source.txt\""
      },
      "outputs": [{"name": "source.txt", "type": "file"}]
    },
    {
      "name": "consume",
      "kind": "script",
      "timeout_seconds": 60,
      "inputs": [{"name": "source.txt", "from": {"step": "produce", "output": "source.txt"}}],
      "script": {
        "interpreter": "bash",
        "source": "cat \"$AGENTZ_INPUTS/source.txt\" > \"$AGENTZ_RESULT\""
      }
    }
  ]
}`

func main() {
	http.HandleFunc("GET /v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(object{
			"object": "list",
			"data":   []object{{"id": "zlab", "object": "model", "owned_by": "synthetic", "created": 1}},
		})
	})
	http.HandleFunc("POST /v1/chat/completions", complete)
	server := &http.Server{
		Addr:         ":8080",
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
	}
	log.Fatal(server.ListenAndServe())
}

type toolFunction struct{ Name string }

type chatTool struct{ Function toolFunction }

type chatMessage struct {
	Role    string
	Content json.RawMessage
}

type completionRequest struct {
	Stream   bool
	Messages []chatMessage
	Tools    []chatTool
}

func complete(w http.ResponseWriter, r *http.Request) {
	var req completionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var workflow, chat bool
	calls := 0
	for _, msg := range req.Messages {
		switch msg.Role {
		case "user":
			text := string(msg.Content)
			frozen := strings.Contains(text, "AZ44-WORKFLOW") && strings.Contains(text, "Frozen workflow JSON:")
			if frozen {
				workflow, calls = true, 0
			}
			chat = strings.Contains(text, "AZ25-DAG")
		case "tool":
			calls++
			chat = false
		}
	}
	var tool, args string
	switch {
	case workflow && calls == 0:
		tool, args = "set_workflowrun_status", `{"mode":"node","node_name":"check","phase":"Running","message":"Starting producer"}`
	case workflow && calls == 1, !workflow && chat:
		tool, args = "run_steps", batch
	case workflow && calls == 2:
		tool, args = "set_workflowrun_status", `{"mode":"node","node_name":"check","phase":"Succeeded","message":"Steps complete"}`
	case workflow && calls == 3:
		tool, args = "set_workflowrun_status", `{"mode":"run","phase":"Succeeded","message":"See produce output source.txt"}`
	}
	msg := object{"role": "assistant", "content": "Synthetic local response."}
	reason := "stop"
	for _, t := range req.Tools {
		if tool == "" || !strings.HasSuffix(t.Function.Name, tool) {
			continue
		}
		call := object{
			"index":    0,
			"id":       fmt.Sprintf("call_25_%d", calls),
			"type":     "function",
			"function": object{"name": t.Function.Name, "arguments": args},
		}
		msg = object{"role": "assistant", "tool_calls": []object{call}}
		reason = "tool_calls"
		break
	}
	chunk := func(kind, key string, d object, finish any) []byte {
		b, _ := json.Marshal(object{
			"id":      "chatcmpl-local",
			"object":  kind,
			"created": time.Now().Unix(),
			"model":   "zlab",
			"choices": []object{{"index": 0, key: d, "finish_reason": finish}},
			"usage":   object{"prompt_tokens": 3, "completion_tokens": 5, "total_tokens": 8},
		})
		return b
	}
	if req.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		first := chunk("chat.completion.chunk", "delta", msg, nil)
		last := chunk("chat.completion.chunk", "delta", object{}, reason)
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: [DONE]\n\n", first, last)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(chunk("chat.completion", "message", msg, reason))
}
