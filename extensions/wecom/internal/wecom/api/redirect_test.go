package api_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api"
)

const (
	redirectBotID  = "redirect-bot-id"
	redirectSecret = "redirect-secret-value"
)

// redirectRecorder counts hits on the redirect target and stores the first frame each
// WebSocket connection sends. All access is guarded so the server goroutine and the test
// goroutine can read it safely under -race.
type redirectRecorder struct {
	mu     sync.Mutex
	hits   int
	frames []string
}

func (r *redirectRecorder) hit() {
	r.mu.Lock()
	r.hits++
	r.mu.Unlock()
}

func (r *redirectRecorder) recordFrame(data []byte) {
	r.mu.Lock()
	r.frames = append(r.frames, string(data))
	r.mu.Unlock()
}

func (r *redirectRecorder) snapshot() (int, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hits, strings.Join(r.frames, "\n")
}

// TestSubscribeRejectsHandshakeRedirects ensures the long-connection handshake never follows
// a 3xx response to another host: the first frame carries bot_id and secret. It also proves the
// caller's own http.Client.CheckRedirect is left untouched.
func TestSubscribeRejectsHandshakeRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
			recorder := &redirectRecorder{}

			target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				recorder.hit()
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()

				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				defer cancel()
				_, data, err := conn.Read(ctx)
				if err != nil {
					return
				}
				recorder.recordFrame(data)

				// Answer the subscription so a vulnerable client completes the check instead
				// of waiting for its answer timeout.
				var head struct {
					Headers map[string]string `json:"headers"`
				}
				if json.Unmarshal(data, &head) != nil {
					return
				}
				raw, _ := json.Marshal(map[string]any{
					"headers": map[string]string{"req_id": head.Headers["req_id"]},
					"errcode": 0,
					"errmsg":  "ok",
				})
				_ = conn.Write(ctx, websocket.MessageText, raw)
			}))
			t.Cleanup(target.Close)

			source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/", status)
			}))
			t.Cleanup(source.Close)

			pool := x509.NewCertPool()
			pool.AddCert(source.Certificate())
			pool.AddCert(target.Certificate())

			var callerRedirectCalls atomic.Int64
			callerRedirect := func(_ *http.Request, _ []*http.Request) error {
				callerRedirectCalls.Add(1)
				return nil
			}
			originalRedirectPtr := reflect.ValueOf(callerRedirect).Pointer()

			hc := &http.Client{
				Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
				CheckRedirect: callerRedirect,
			}

			client, err := api.New(api.Options{
				BotID:       redirectBotID,
				Secret:      redirectSecret,
				URL:         "wss://" + strings.TrimPrefix(source.URL, "https://") + "/",
				HTTP:        hc,
				DialTimeout: 3 * time.Second,
				AnswerWait:  2 * time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err = client.Subscribe(ctx)
			if err == nil {
				t.Fatalf("Subscribe followed the %d redirect and completed the handshake", status)
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("got %d", status)) {
				t.Fatalf("error %q does not report the %d handshake status", err.Error(), status)
			}

			hits, frames := recorder.snapshot()
			if hits != 0 {
				t.Fatalf("redirect target received %d request(s); the handshake must not leave the origin", hits)
			}
			if frames != "" {
				t.Fatalf("redirect target received a subscribe frame: %s", frames)
			}
			if strings.Contains(frames, redirectBotID) || strings.Contains(frames, redirectSecret) {
				t.Fatal("bot_id or secret reached the redirect target")
			}

			if got := callerRedirectCalls.Load(); got != 0 {
				t.Fatalf("caller CheckRedirect was invoked %d time(s); the dial must override it on a copy", got)
			}
			if reflect.ValueOf(hc.CheckRedirect).Pointer() != originalRedirectPtr {
				t.Fatal("caller HTTP client's CheckRedirect was modified")
			}
			if err := hc.CheckRedirect(&http.Request{}, nil); err != nil {
				t.Fatalf("caller CheckRedirect behavior changed: %v", err)
			}
		})
	}
}
