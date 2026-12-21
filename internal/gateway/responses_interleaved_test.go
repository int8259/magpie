package gateway

import (
	"slices"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// #10996: declaring web_search translates the stream even if no search
// runs. A reasoning item may finish while the next call is still open.
func TestResponsesSealedDuringCall(t *testing.T) {
	const args = `{"cmd":"pwd"}`
	const reasoning = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"sealed-once"}`
	const call = `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"probe","arguments":"{\"cmd\":\"pwd\"}"}`
	const search = `,{"type":"web_search","external_web_access":false}`
	for _, tc := range []struct {
		name, extra string
		chunks      []string
		after       int
	}{
		{"passthrough", "", []string{`{`, `"cmd":"pwd`, `"`, `}`}, 4},
		{"last brace", search, []string{`{`, `"cmd":"pwd`, `"`, `}`}, 4},
		{"long tail", search, []string{`{"cmd":"`, `pwd"}`}, 2},
		{"mid argument", search, []string{`{"cmd":"`, `pwd"}`}, 1},
		{"whole call", search, []string{args}, 1},
		// Even a complete placeholder can be superseded by the done event.
		{"fuller done", search, []string{`{}`}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := []string{
				`data: {"type":"response.created","response":{"id":"r1","model":"m1","output":[]}}`,
				`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}`,
				`data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"probe","arguments":""}}`,
			}
			for i, chunk := range tc.chunks {
				lines = append(lines, `data: {"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_1","delta":`+quote(chunk)+`}`)
				if i+1 == tc.after {
					lines = append(lines, `data: {"type":"response.output_item.done","output_index":0,"item":`+reasoning+`}`)
				}
			}
			lines = append(lines,
				`data: {"type":"response.function_call_arguments.done","output_index":1,"item_id":"fc_1","arguments":`+quote(args)+`}`,
				`data: {"type":"response.output_item.done","output_index":1,"item":`+call+`}`,
				`data: {"type":"response.completed","response":{"id":"r1","status":"completed","output":[`+reasoning+`,`+call+`]}}`)
			f := &fake{t: t, reply: sse(lines...)}
			setup(t, provider.Responses, f)
			code, body := post(t, "/v1/responses", `{"model":"fake/m1","stream":true,"input":[{"role":"user","content":"probe"}],
    "include":["reasoning.encrypted_content"],"tool_choice":"auto",
    "tools":[{"type":"function","name":"probe","parameters":{"type":"object","properties":{"cmd":{"type":"string"}},"required":["cmd"]}}`+tc.extra+`]}`)
			if code != 200 {
				t.Fatalf("%d %s", code, body)
			}
			var deltas strings.Builder
			var done, items, final []string
			var seals, completedSeals int
			for _, e := range events(body) {
				switch e["type"] {
				case "response.function_call_arguments.delta":
					deltas.WriteString(e["delta"].(string))
				case "response.function_call_arguments.done":
					done = append(done, e["arguments"].(string))
				case "response.output_item.done":
					item := e["item"].(map[string]any)
					if item["type"] == "function_call" {
						items = append(items, item["arguments"].(string))
					}
					if item["encrypted_content"] == "sealed-once" {
						seals++
					}
				case "response.completed":
					for _, out := range e["response"].(map[string]any)["output"].([]any) {
						item := out.(map[string]any)
						if item["type"] == "function_call" {
							final = append(final, item["arguments"].(string))
						}
						if item["encrypted_content"] == "sealed-once" {
							completedSeals++
						}
					}
				}
			}
			want := []string{args}
			if deltas.String() != args || !slices.Equal(done, want) || !slices.Equal(items, want) ||
				!slices.Equal(final, want) || seals != 1 || completedSeals != 1 {
				t.Fatalf("deltas %q, args.done %q, item.done %q, completed %q, seals %d/%d", deltas.String(), done, items, final, seals, completedSeals)
			}
		})
	}
}
