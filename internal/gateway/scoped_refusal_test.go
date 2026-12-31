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

func setProviderRefusalLimit(t *testing.T, id string, n int) {
	t.Helper()
	p, err := provider.Find(id)
	if err != nil {
		t.Fatal(err)
	}
	p.RefusalRetries = &n
	if err := provider.Save(*p); err != nil {
		t.Fatal(err)
	}
}

func TestScopedRefusalProviderKeys(t *testing.T) {
	for _, n := range []int{0, 1, 2} {
		fresh(t)
		refusalRetries(t, 1)
		keys := keyedClaude(t, "k1", "k2")
		setProviderRefusalLimit(t, "a", n)
		code, body := sendTo(New(), "/v1/messages", messagesAsk)
		if len(*keys) != n+1 || (n < 2 && !handedBack(code, body)) || (n == 2 && !strings.Contains(body, "from b")) {
			t.Fatalf("budget %d: keys %v, status %d: %s", n, *keys, code, body)
		}
	}
}

func TestScopedRefusalProviderGroup(t *testing.T) {
	zero, two := 0, 2
	for _, tc := range []struct {
		name                string
		group               *int
		first, second, want int
	}{
		{"group stops", &zero, 2, 2, 1},
		{"group allows", &two, 0, 0, 3},
		{"provider stops", nil, 0, 2, 1},
		{"second counts first", nil, 2, 1, 2},
		{"providers allow", nil, 2, 2, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fresh(t)
			refusalRetries(t, 1)
			a := &scripted{replies: []reply{{400, "application/json", qoderBlocked}}}
			b := &scripted{replies: []reply{{400, "application/json", qoderBlocked}}}
			c := &scripted{replies: []reply{{200, "text/event-stream", chatFromB}}}
			scriptedOn(t, "a", provider.Chat, a)
			scriptedOn(t, "b", provider.Chat, b)
			scriptedOn(t, "c", provider.Chat, c)
			setProviderRefusalLimit(t, "a", tc.first)
			setProviderRefusalLimit(t, "b", tc.second)
			if err := provider.SaveGroup(provider.Group{Name: "G", Routing: provider.Ordered, Members: []string{"a/m", "b/m", "c/m"}, RefusalRetries: tc.group}); err != nil {
				t.Fatal(err)
			}
			code, body := sendTo(New(), "/v1/responses", codexAsk)
			if a.n+b.n+c.n != tc.want || (tc.want < 3 && code != 400) || (tc.want == 3 && (code != 200 || !strings.Contains(body, "from b"))) {
				t.Fatalf("calls %d/%d/%d, want %d, status %d: %s", a.n, b.n, c.n, tc.want, code, body)
			}
		})
	}
}
