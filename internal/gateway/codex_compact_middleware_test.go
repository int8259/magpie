package gateway

import (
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
