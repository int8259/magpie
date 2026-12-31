//go:build remote_repro

package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// Run each gateway in its own process so their provider stores, cooldowns
// and retry state are independent. Leave both patience settings at default.
func TestRemoteStreamRetryBudget(t *testing.T) {
	// retry_test.go shortens the first pause to 1 ms. Restore the production
	// interval in both processes so the stream reaches its first keepalive.
	old := retryPause
	retryPause = time.Second
	t.Cleanup(func() { retryPause = old })

	const portKey = "MAGPIE_TEST_REMOTE_STREAM_PORT"
	if port := os.Getenv(portKey); port != "" {
		fresh(t)
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			t.Fatalf("invalid loopback port %q", port)
		}
		p := provider.Provider{ID: "office", Name: "Office", Key: "k", Preset: provider.RemoteMagpiePreset,
			Chat: fmt.Sprintf("http://127.0.0.1:%d/v1", n), Models: []string{"fake/m"}}
		if err := provider.Save(p); err != nil {
			t.Fatal(err)
		}
		local := httptest.NewServer(New().Handler())
		defer local.Close()
		client := local.Client()
		client.Timeout = 4 * time.Minute
		body := `{"model":"office/fake/m","max_tokens":100,"stream":` + os.Getenv("MAGPIE_TEST_STREAM") + `,"messages":[{"role":"user","content":"hi"}]}`
		start := time.Now()
		resp, err := client.Post(local.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("HTTP %d after %v, body %s", resp.StatusCode, time.Since(start), b)
		if !strings.Contains(string(b), "temporary overload") {
			t.Error("missing upstream failure")
		}
		return
	}

	for _, stream := range []string{"false", "true"} {
		t.Run("stream="+stream, func(t *testing.T) {
			fresh(t)
			var calls, attempts atomic.Int32
			vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				attempts.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				io.WriteString(w, `{"error":{"type":"server_error","message":"temporary overload"}}`)
			}))
			defer vendor.Close()
			p := provider.Provider{ID: "fake", Name: "Fake", Key: "k", Chat: vendor.URL + "/v1", Models: []string{"m"}}
			if err := provider.Save(p); err != nil {
				t.Fatal(err)
			}
			h := New().Handler()
			remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions" {
					calls.Add(1)
				}
				h.ServeHTTP(w, r)
			}))
			defer remote.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRemoteStreamRetryBudget$", "-test.v")
			cmd.Env = append(os.Environ(), portKey+"="+strings.TrimPrefix(remote.URL, "http://127.0.0.1:"), "MAGPIE_TEST_STREAM="+stream)
			out, err := cmd.CombinedOutput()
			t.Logf("local gateway: %s", out)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("client=1 remote=%d upstream=%d", calls.Load(), attempts.Load())
			if attempts.Load() < 2 {
				t.Fatal("remote did not retry the busy upstream")
			}
			if n := calls.Load(); n != 1 {
				t.Errorf("remote was asked %d times after routing a single request, want 1", n)
			}
		})
	}
}
