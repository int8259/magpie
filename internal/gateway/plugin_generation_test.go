package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// A stateful plugin may have written the turn already, even if only its
// reasoning reached the agent. Count the POSTs through the plugin (#11579).
func TestPluginGenerationRetries(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		disable, loop, empty bool
		want                 int32
	}{
		{"default recovers", false, false, true, 2},
		{"default loop then empty", false, true, true, 5},
		{"one empty", true, false, true, 1},
		{"one loop", true, true, false, 1},
		{"one loop then empty", true, true, true, 1},
		{"normal reply", true, false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.disable {
				t.Setenv("FAKE_DISABLE_GENERATION_RETRIES", "1")
			}
			var calls atomic.Int32
			besideFakeChatOnly(t, "fake", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				switch {
				case tc.loop && n == 1:
					v := &loopingVendor{lines: 800, letGo: make(chan bool, 1)}
					v.ServeHTTP(w, r)
				case tc.empty && (tc.loop || n == 1):
					io.WriteString(w, chatThoughtStop)
				default:
					io.WriteString(w, chatFromB)
				}
			}))
			_, body := post(t, "/v1/messages", `{"model":"fake/fake-1","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)
			_, stops, errs := messageStops(body)
			if got := calls.Load(); got != tc.want {
				t.Errorf("got %d POSTs, want %d", got, tc.want)
			}
			if tc.loop && tc.empty || tc.disable && (tc.loop || tc.empty) {
				if errs != 1 || stops != 0 || strings.Contains(body, "from b") {
					t.Errorf("want one stream error, got %.300s", body)
				}
			} else if errs != 0 || stops != 1 || !strings.Contains(body, "from b") {
				t.Errorf("want the answer, got %.300s", body)
			}
		})
	}
}

func TestPluginGenerationBudget(t *testing.T) {
	for _, mode := range []string{"default", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("FAKE_LARGE_OUTPUT", "1")
			if mode == "disabled" {
				t.Setenv("FAKE_DISABLE_GENERATION_RETRIES", "1")
			}
			v := &spender{needs: 16384}
			besideFakeChatOnly(t, "fake", v)
			_, body := post(t, "/v1/messages", `{"model":"fake/fake-1","max_tokens":8192,"stream":true,"messages":[{"role":"user","content":"draw the page"}]}`)
			got := v.take()
			_, stops, errs := messageStops(body)
			if mode == "disabled" {
				if len(got) != 1 || got[0] != 8192 || errs != 1 || stops != 0 || !strings.Contains(body, cutVoidWords) {
					t.Fatalf("limits %v, want one void: %.500s", got, body)
				}
			} else if len(got) != 2 || got[1] <= got[0] || !strings.Contains(body, spenderSays) {
				t.Fatalf("limits %v, want a larger budget and an answer: %.500s", got, body)
			}
		})
	}
}

func TestPluginGenerationContinuation(t *testing.T) {
	for _, mode := range []string{"default", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "disabled" {
				t.Setenv("FAKE_DISABLE_GENERATION_RETRIES", "1")
			}
			// End the first response without message_stop. The plugin gets
			// the text before EOF regardless of TCP buffering.
			var calls atomic.Int32
			next := &cutAnthropic{whole: []string{anthStart("fake-claude", 11), anthText("lo"), anthStop(4)}}
			id := besideFake(t, "fake", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					writeStream(w, []string{anthStart("fake-claude", 7), anthText("hel")}, false, "")
					return
				}
				next.serve(t, w, r)
			}))
			p, err := provider.Find(id)
			if err != nil {
				t.Fatal(err)
			}
			// Isolate prefill from the router, which may retry a connection
			// failure before the held text has reached the client.
			q, err := parseChat([]byte(`{"model":"fake-claude","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
			w := httptest.NewRecorder()
			New().streamTranslated(w, r, *p, provider.Chat, provider.Anthropic, q, "fake-claude", nil, &Usage{})
			body := w.Body.String()
			if mode == "disabled" {
				if calls.Load() != 1 || chatTextOf(body) != "hel" || !strings.Contains(body, `"error"`) {
					t.Fatalf("%d calls, want one cut reply: %.500s", calls.Load(), body)
				}
			} else if calls.Load() != 2 || chatTextOf(body) != "hello" {
				t.Fatalf("%d calls, want a continuation: %.500s", calls.Load(), body)
			} else if prefix, ok := next.lastAssistantText(t, 0); !ok || prefix != "hel" {
				t.Fatalf("missing prefill on continuation: %q", prefix)
			}
		})
	}
}

// A held empty reply can still fall through to the next group member.
// Only the extra generation within the first try belongs to the plugin.
func TestPluginGenerationGroup(t *testing.T) {
	for _, tc := range []struct {
		name    string
		disable string
		want    int32
	}{
		{"default", "", 2},
		{"disabled", "1", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FAKE_DISABLE_GENERATION_RETRIES", tc.disable)
			var calls atomic.Int32
			id := besideFakeChatOnly(t, "fake", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, chatThoughtStop)
			}))
			b := &scripted{replies: []reply{{200, "text/event-stream", chatFromB}}}
			scriptedOn(t, "b", provider.Chat, b)
			if err := provider.SaveGroup(provider.Group{Name: "G", Members: []string{id + "/fake-1", "b/m"}, Routing: provider.Ordered}); err != nil {
				t.Fatal(err)
			}
			code, body := post(t, "/v1/messages", `{"model":"group/g","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)
			_, stops, errs := messageStops(body)
			if code != 200 || calls.Load() != tc.want || b.n != 1 || stops != 1 || errs != 0 || !strings.Contains(body, "from b") {
				t.Fatalf("HTTP %d, plugin %d, b %d, stops %d, errors %d: %.500s", code, calls.Load(), b.n, stops, errs, body)
			}
		})
	}
}

// A plugin whose host is opencode.ai can take the Zen path too. A stub
// must never reach the agent, even when there is no second generation.
func TestPluginGenerationZenStub(t *testing.T) {
	for _, tc := range []struct {
		name, disable, answer string
		want                  int32
	}{
		{"default", "", "from b", 2},
		{"disabled", "1", zenStubNote + "websearch.)", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FAKE_ZEN", "1")
			t.Setenv("FAKE_DISABLE_GENERATION_RETRIES", tc.disable)
			var calls atomic.Int32
			id := besideFakeChatOnly(t, "opencode.ai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) == 1 {
					io.WriteString(w, chatSSE("", "websearch", `{"query":"news"}`))
					return
				}
				io.WriteString(w, chatFromB)
			}))
			code, body := post(t, "/v1/messages", `{"model":"`+id+`/mimo-v2.6-flash-free","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"news"}]}`)
			starts, stops, errs := messageStops(body)
			if code != 200 || calls.Load() != tc.want || starts != 1 || stops != 1 || errs != 0 || strings.Contains(body, `"tool_use"`) || !strings.Contains(body, tc.answer) {
				t.Fatalf("HTTP %d, calls %d, starts %d, stops %d, errors %d: %.800s", code, calls.Load(), starts, stops, errs, body)
			}
		})
	}
}
