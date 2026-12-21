package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/middleware"
	"github.com/yetone/magpie/internal/provider"
)

// #10876: a Codex turn mapped to a group went back to the ChatGPT
// account pool for its summary.
func TestCodexCompactMiddleware(t *testing.T) {
	for _, tc := range []struct {
		name, kind       string
		reject, override bool
	}{
		{"lead", "", false, false},
		{"subagent", "collab_spawn", false, false},
		{"reject", "", true, false},
		{"configured model", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := codexSubagentSetup(t)
			url, calls := summaryUpstream(t)
			if err := provider.Save(provider.Provider{ID: "cheap", Name: "Cheap", Key: "k", Models: []string{"m2"}, Responses: url}); err != nil {
				t.Fatal(err)
			}
			if err := provider.SaveGroup(provider.Group{ID: "workers", Name: "workers", Members: []string{"cheap/m2"}}); err != nil {
				t.Fatal(err)
			}
			src := `export function onRequest(body, ctx) {
  if (body.model === "codex/gpt-5.5") body.model = "group/workers";
  return body;
}`
			if tc.reject {
				src = `export function onRequest(body, ctx) { return ctx.reject(403, "blocked compaction"); }`
			}
			if tc.override {
				if err := provider.SetCodexCompactModel("cheap/m2"); err != nil {
					t.Fatal(err)
				}
				src = `export function onRequest(body) { body.model = "codex/gpt-6-astra"; return body; }`
			}
			mw := onMiddleware(t, src)
			r := codexAsks(New(), "gpt-5.5", tc.kind, `{"type":"message","role":"user","content":"remember this"},{"type":"compaction_trigger"}`)
			if st := middleware.States()[mw]; st.Calls != 1 || st.Failures != 0 || len(pool.asked()) != 0 {
				t.Fatalf("middleware %+v, pool %v", st, pool.asked())
			}
			if tc.reject {
				if r.Code != 403 || calls() != 0 || !strings.Contains(r.Body.String(), "blocked compaction") {
					t.Fatalf("reject: %d %s, calls %d", r.Code, r.Body.String(), calls())
				}
				return
			}
			if r.Code != 200 || calls() != 1 || compactedText(t, r.Body.String()) != "SUMMARY" {
				t.Fatalf("mapped: %d %s, calls %d", r.Code, r.Body.String(), calls())
			}
		})
	}
}

func TestCodexCompactMiddlewareOnceAcrossRetries(t *testing.T) {
	got := codexRelay(t, refuseWith(400, chatgptSystem400))
	mw := onMiddleware(t, `export function onRequest(body) { return body; }`)
	code, body := codexPost(t, systemCompaction)
	if st := middleware.States()[mw]; code != 200 || len(*got) != 2 || st.Calls != 1 || st.Failures != 0 || compactedText(t, body) != "SUMMARY" {
		t.Fatalf("status %d, attempts %d, middleware %+v", code, len(*got), st)
	}
}

// The trigger must survive until onRequest has chosen the target. A
// native provider seals it, while a managed one needs the summary prompt.
func TestCodexCompactMiddlewareTarget(t *testing.T) {
	for _, tc := range []struct {
		name                                       string
		v1, sourceNative, targetNative, configured bool
	}{
		{name: "backend to native", targetNative: true},
		{name: "v1 to native", v1: true, targetNative: true},
		{name: "v1 to managed", v1: true},
		{name: "native to managed", sourceNative: true},
		{name: "configured before native mapping", targetNative: true, configured: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &fake{t: t, reply: summaryReply}
			setup(t, provider.Responses, source)
			target := &fake{t: t, reply: summaryReply}
			up := httptest.NewServer(target)
			t.Cleanup(up.Close)
			if err := provider.Save(provider.Provider{ID: "other", Name: "Other", Key: "k", Models: []string{"m2"}, Responses: up.URL + "/v1"}); err != nil {
				t.Fatal(err)
			}
			if tc.sourceNative {
				nativeOn(t, "fake")
			}
			if tc.targetNative {
				nativeOn(t, "other")
				target.reply = nativeSealedReply("sealed-by-other")
			}
			if tc.configured {
				if err := provider.SetCodexCompactModel("fake/m1"); err != nil {
					t.Fatal(err)
				}
			}
			mw := onMiddleware(t, `export function onRequest(body) {
   body.model = "other/m2";
   body.instructions = "keep this edit";
   return body;
 }`)
			req := strings.Replace(compactTurn, "%s", "fake/m1", 1)
			var code int
			var body string
			if tc.v1 {
				r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(req))
				r.Header.Set("User-Agent", "codex_cli_rs/0.171.0")
				rec := httptest.NewRecorder()
				New().Handler().ServeHTTP(rec, r)
				code, body = rec.Code, rec.Body.String()
			} else {
				code, body = codexPost(t, req)
			}
			if st := middleware.States()[mw]; st.Calls != 1 || st.Failures != 0 || code != 200 {
				t.Fatalf("middleware %+v, HTTP %d %s", st, code, body)
			}
			if tc.configured {
				source, target = target, source
			}
			if len(source.got) != 0 || !strings.Contains(string(target.got), "keep this edit") {
				t.Fatalf("unexpected routing or lost edit: %s / %s", source.got, target.got)
			}
			if tc.targetNative && !tc.configured {
				if !compactionTriggerIn(target.got) || !strings.Contains(body, "sealed-by-other") || strings.Contains(string(target.got), "CONTEXT CHECKPOINT COMPACTION") {
					t.Fatalf("native: %s => %s", target.got, body)
				}
			} else if compactionTriggerIn(target.got) || compactedText(t, body) != "SUMMARY" {
				t.Fatalf("managed: %s => %s", target.got, body)
			}
		})
	}
}

// A bare turn routed by masking is managed too. Reject it before either
// the local model or the sign-in sees it.
func TestCodexCompactMiddlewareMaskRoute(t *testing.T) {
	chatgpt(t, func(w http.ResponseWriter, r *http.Request) { t.Error("reached sign-in"); w.WriteHeader(400) })
	_, local := maskRouteSetup(t, "near/qwen", nil)
	mw := onMiddleware(t, `export function onRequest(body,ctx){
  if (body.model === "near/qwen") return ctx.reject(403, "blocked summary");
 }`)
	code, body := codexPost(t, strings.Replace(strings.Replace(compactTurn, "%s", "gpt-5.5", 1), "fix the bug", routeWord, 1))
	if st := middleware.States()[mw]; code != 403 || !strings.Contains(body, "blocked summary") || local.calls != 0 || st.Calls != 1 || st.Failures != 0 {
		t.Fatalf("status %d %s, local %d, middleware %+v", code, body, local.calls, st)
	}
}

func TestCodexCompactMiddlewareOnceThroughLocalFallback(t *testing.T) {
	f := &fake{t: t, refuse: func([]byte) (int, string) { return 400, commandCodeInputRefusal }}
	setup(t, provider.Responses, f)
	mw := onMiddleware(t, `export function onRequest(body) { return body; }`)
	code, body := codexPost(t, compactSubagentRequest)
	if st := middleware.States()[mw]; code != 200 || f.calls != 2 || st.Calls != 1 || st.Failures != 0 || !strings.Contains(compactedText(t, body), "without a model") {
		t.Fatalf("status %d, attempts %d, middleware %+v", code, f.calls, st)
	}
}
