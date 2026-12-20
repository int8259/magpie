package gateway

import (
	"fmt"
	"github.com/tidwall/gjson"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSiblingLab(t *testing.T) {
	for _, n := range []int{1, 3, 8, 32, 33, 40, -3, -8, -33} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			parallel := n < 0
			size := n
			if parallel {
				size = -n
			}
			socketOn(t)
			f := &fakeSocketBackend{keep: true}
			root := newUUID()
			ids := make([]string, size)
			hist := make([][]string, size)
			for i := range ids {
				ids[i] = newUUID()
			}
			var lock sync.Mutex
			var arrived, delta, total, amount int
			gate := make(chan struct{})
			fakeReply := keptReply(&fakeSocketBackend{})
			f.frames = func(x socketTurn) []string {
				m := gjson.ParseBytes(x.msg)
				items := m.Get("input").Array()
				msg := items[len(items)-1].Get("content.0.text").String()
				var i, r int
				if _, err := fmt.Sscanf(msg, "kid%d-round%d:", &i, &r); err != nil {
					t.Errorf("marker %v", err)
				}
				if m.Get("prompt_cache_key").String() != root {
					t.Error("cache key")
				}
				prev := m.Get("previous_response_id").String()
				lock.Lock()
				if r > 0 {
					amount += len(x.msg)
					total++
				}
				if prev != "" {
					if r == 0 || prev != fmt.Sprintf("s%d-t%d", i, r-1) || len(items) != 1 {
						t.Errorf("invalid previous %s for %d/%d", prev, i, r)
					}
					delta++
				} else if len(items) != 2*r+1 {
					t.Errorf("wrong full size %d", len(items))
				}
				ch := gate
				arrived++
				if arrived == size {
					close(ch)
					gate = make(chan struct{})
					arrived = 0
				}
				lock.Unlock()
				if parallel {
					select {
					case <-ch:
					case <-time.After(10 * time.Second):
						t.Error("barrier timeout")
					}
				}
				out := fakeReply(x)
				for j := range out {
					out[j] = strings.ReplaceAll(out[j], "resp-0", fmt.Sprintf("s%d-t%d", i, r))
				}
				return out
			}
			chatgpt(t, f.ServeHTTP)
			for r := 0; r < 4; r++ {
				var wg sync.WaitGroup
				for i := range size {
					run := func() {
						text := fmt.Sprintf("kid%d-round%d:", i, r)
						if r == 0 {
							text += strings.Repeat("x", 32768)
						}
						hist[i] = append(hist[i], strings.Replace(userPing, "ping", text, 1))
						keptPost(t, "acct-1", keptChildTurn(root, ids[i], hist[i]...))
						hist[i] = append(hist[i], asstPong)
					}
					if parallel {
						wg.Go(run)
					} else {
						run()
					}
				}
				wg.Wait()
			}
			if h, w := f.counts(); h != 0 || w != 4*size {
				t.Fatalf("http=%d ws=%d", h, w)
			}
			t.Logf("LAB n=%d delta=%d/%d bytes=%d avg=%d opens=%d idle=%d", n, delta, total, amount, amount/total, f.opened(), codexKeptCount())
		})
	}
}
