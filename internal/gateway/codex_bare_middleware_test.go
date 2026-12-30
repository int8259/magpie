package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yetone/magpie/internal/middleware"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
)

func TestCodexBareModelMiddleware(t *testing.T) {
	const msg = `{"type":"message","role":"user","content":"hi"}`
	const mapJS = `export function onRequest(body) {
  if (body.model === "gpt-5.5" || body.model === "codex/gpt-5.5") body.model = "office/m2";
  return body;
}`
	for _, tc := range []struct {
		name, model, kind, input, js string
		enabled, pool                bool
		status, calls, local, remote int
	}{
		{"off", "gpt-5.5", "", msg, mapJS, false, false, 200, 0, 1, 0},
		{"lead", "gpt-5.5", "", msg, mapJS, true, false, 200, 1, 0, 1},
		{"subagent", "gpt-5.5", "collab_spawn", msg, mapJS, true, false, 200, 1, 0, 1},
		{"prefixed", "codex/gpt-5.5", "", msg, mapJS, true, false, 200, 1, 0, 1},
		{"pool", "gpt-5.5", "", msg, mapJS, true, true, 200, 1, 0, 1},
		{"unchanged", "gpt-5.5", "", msg, `export function onRequest(body) {body.instructions="ignored";return body;}`, true, false, 200, 1, 1, 0},
		{"reject", "gpt-5.5", "", msg, `export function onRequest(body,ctx){return ctx.reject(403,"blocked");}`, true, false, 403, 1, 0, 0},
		{"invalid target", "gpt-5.5", "", msg, `export function onRequest(body){body.model="other";return body;}`, true, false, 400, 1, 0, 0},
		{"mapped reasoning", "gpt-5.5", "", `{"type":"reasoning","id":"rs_unsealed","summary":[]},` + msg, `export function onRequest(body, ctx) {
  if (body.input[0].id !== "rs_unsealed") return ctx.reject(409, "history lost");
  body.model = "office/m2";
  return body;
}`, true, false, 200, 1, 0, 1},
		{"native reasoning", "gpt-5.5", "", `{"type":"reasoning","id":"rs_unsealed","summary":[]},` + msg, `export function onRequest(body) {return body;}`, true, false, 200, 1, 1, 0},
		{"mapped response", "gpt-5.5", "", msg, `export function onRequest(body, ctx) {
  ctx.state.source = body.model;
  body.model = "office/m2";
  return body;
}
export function onEvent(event, ctx) {
  if (event.type !== "response.output_item.done") return event;
  event.item.content[0].text = "mapped from " + ctx.state.source;
  return event;
}`, true, false, 200, 4, 0, 1},
		{"partial target", "gpt-5.5", "", msg, `export function onRequest(body) {body.model="office/";return body;}`, true, false, 400, 1, 0, 0},
		{"delta injected", "gpt-5.5", "", msg, `export function onRequest(body) {body.model="office/m2";body.previous_response_id="old";return body;}`, true, false, 400, 1, 0, 0},
		{"side call", "gpt-5.5", "guardian", msg, mapJS, true, false, 200, 0, 1, 0},
		{"compact", "gpt-5.5", "", msg + `,{"type":"compaction_trigger"}`, mapJS, true, false, 200, 0, 1, 0},
		{"sealed", "gpt-5.5", "", `{"type":"reasoning","encrypted_content":"opaque","summary":[]},` + msg, mapJS, true, false, 200, 0, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.pool {
				codexSignedIn(t, "other@example.com")
			} else {
				codexSignedIn(t)
			}
			if tc.enabled {
				cfg := settings.Load()
				cfg.CodexBareModelMiddleware = true
				if err := settings.Save(cfg); err != nil {
					t.Fatal(err)
				}
			}
			var local atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if strings.Contains(string(b), "rs_unsealed") || strings.Contains(string(b), "ignored") || modelOf(b) != tc.model {
					t.Errorf("changed native input: %s", b)
				}
				local.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, summaryReply)
			}))
			t.Cleanup(up.Close)
			old := provider.CodexBase
			provider.CodexBase = up.URL + "/backend-api/codex"
			t.Cleanup(func() { provider.CodexBase = old })
			url, remote := summaryUpstream(t)
			if err := provider.Save(provider.Provider{ID: "office", Name: "Office", Key: "k", Models: []string{"m2"}, Responses: url}); err != nil {
				t.Fatal(err)
			}
			mw := onMiddleware(t, tc.js)
			got := codexAsks(New(), tc.model, tc.kind, tc.input)
			if tc.name == "mapped response" && !strings.Contains(got.Body.String(), "mapped from gpt-5.5") {
				t.Errorf("lost response middleware state: %.450s", got.Body.String())
			}
			st := middleware.States()[mw]
			if got.Code != tc.status || int(st.Calls) != tc.calls || st.Failures != 0 || int(local.Load()) != tc.local || remote() != tc.remote {
				t.Fatalf("status %d, middleware %+v, local %d, remote %d: %.250s", got.Code, st, local.Load(), remote(), got.Body.String())
			}
		})
	}
}

// A socket's second frame only carries the new message. The mapper must
// see the reconstructed conversation, once per turn.
func TestCodexBareModelMiddlewareSocket(t *testing.T) {
	codexSignedIn(t)
	cfg := settings.Load()
	cfg.CodexBareModelMiddleware = true
	if err := settings.Save(cfg); err != nil {
		t.Fatal(err)
	}
	old := provider.CodexBase
	native := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected native request")
		http.NotFound(w, r)
	}))
	t.Cleanup(native.Close)
	provider.CodexBase = native.URL + "/backend-api/codex"
	t.Cleanup(func() { provider.CodexBase = old })
	url, remote := summaryUpstream(t)
	if err := provider.Save(provider.Provider{ID: "office", Name: "Office", Key: "k", Models: []string{"m2"}, Responses: url}); err != nil {
		t.Fatal(err)
	}
	mw := onMiddleware(t, `export function onRequest(body, ctx) {
  if (body.previous_response_id || !JSON.stringify(body.input).includes("first message")) {
    return ctx.reject(400, "missing history");
  }
  body.model = "office/m2";
  return body;
}`)
	_, ts := sockServer(t)
	h := http.Header{}
	h.Set("Authorization", "Bearer chatgpt-token")
	h.Set("chatgpt-account-id", "acct-1")
	h.Set("User-Agent", "codex_cli_rs/0.159.0")
	h.Set("OpenAI-Beta", "responses_websockets=2026-02-06")
	c, _, err := dialSock(t, ts, CodexPath+"/responses", h)
	if err != nil {
		t.Fatal(err)
	}
	for i, frame := range []string{
		`{"type":"response.create","model":"gpt-5.5","input":[{"role":"user","content":"first message"}]}`,
		`{"type":"response.create","model":"gpt-5.5","previous_response_id":"resp_v1","input":[{"role":"user","content":"next"}]}`,
	} {
		got := c.turn(frame)
		if last(got).Get("type").String() != "response.completed" {
			t.Fatalf("turn %d: %v", i+1, got)
		}
	}
	if st := middleware.States()[mw]; st.Calls != 2 || st.Failures != 0 || remote() != 2 {
		t.Fatalf("middleware %+v, remote %d", st, remote())
	}
}
