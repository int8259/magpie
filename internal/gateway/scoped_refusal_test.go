package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

func TestScopedRefusalGroup(t *testing.T) {
	for _, tc := range []struct {
		name, budget string
		global, want int
	}{
		{"zero", "0", 2, 1},
		{"one", "1", 0, 2},
		{"inherit", "null", 0, 1},
		{"unset", "null", -1, 3},
	} {
		for _, stream := range []bool{true, false} {
			name := tc.name + "/stream"
			if !stream {
				name = tc.name + "/whole"
			}
			t.Run(name, func(t *testing.T) {
				fresh(t)
				if tc.global >= 0 {
					refusalRetries(t, tc.global)
				}
				var ups []*scripted
				for _, id := range []string{"a", "b", "c"} {
					up := &scripted{replies: []reply{{400, "application/json", qoderBlocked}}}
					scriptedOn(t, id, provider.Responses, up)
					ups = append(ups, up)
				}
				g := provider.Group{Name: "G", Routing: provider.Ordered, Members: []string{"a/m", "b/m", "c/m"}}
				if err := json.Unmarshal([]byte(`{"refusalRetries":`+tc.budget+`}`), &g); err != nil {
					t.Fatal(err)
				}
				if err := provider.SaveGroup(g); err != nil {
					t.Fatal(err)
				}
				ask := codexAsk
				if !stream {
					ask = strings.Replace(ask, "true", "false", 1)
				}
				code, body := sendTo(New(), "/v1/responses", ask)
				if got := ups[0].n + ups[1].n + ups[2].n; got != tc.want || code != 400 || !strings.Contains(body, "Session blocked") {
					t.Fatalf("calls %d, want %d, status %d: %s", got, tc.want, code, body)
				}
			})
		}
	}
}

func TestScopedRefusalNested(t *testing.T) {
	for _, outer := range []int{0, 2} {
		fresh(t)
		inner := 2 - outer
		a := &scripted{replies: []reply{{400, "application/json", qoderBlocked}}}
		b := &scripted{replies: []reply{{200, "text/event-stream", chatFromB}}}
		scriptedOn(t, "a", provider.Chat, a)
		scriptedOn(t, "b", provider.Chat, b)
		for _, g := range []provider.Group{
			{Name: "In", Members: []string{"a/m", "b/m"}, Routing: provider.Ordered, RefusalRetries: &inner},
			{Name: "G", Members: []string{"group/in"}, Routing: provider.Ordered, RefusalRetries: &outer},
		} {
			if err := provider.SaveGroup(g); err != nil {
				t.Fatal(err)
			}
		}
		code, body := sendTo(New(), "/v1/responses", codexAsk)
		if code != 400 || a.n != 1 || b.n != 0 {
			t.Fatalf("outer %d inner %d: %d, %d/%d: %s", outer, inner, code, a.n, b.n, body)
		}
	}
}

func TestScopedRefusalHandover(t *testing.T) {
	fresh(t)
	refusalRetries(t, 0)
	a := &scripted{replies: []reply{{200, "text/event-stream", chatThoughtThenFiltered}}}
	b := &scripted{replies: []reply{{200, "text/event-stream", anthropicAnswer}}}
	scriptedOn(t, "a", provider.Chat, a)
	scriptedOn(t, "b", provider.Anthropic, b)
	one := 1
	if err := provider.SaveGroup(provider.Group{Name: "G", Members: []string{"a/m", "b/m"}, Routing: provider.Ordered, RefusalRetries: &one}); err != nil {
		t.Fatal(err)
	}
	code, body := sendTo(New(), "/v1/responses", codexAsk)
	if code != 200 || a.n != 1 || b.n != 1 || !strings.Contains(body, "first thought") || !strings.Contains(body, "from b") {
		t.Fatalf("%d %d/%d: %s", code, a.n, b.n, body)
	}
}
