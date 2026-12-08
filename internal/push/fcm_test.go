package push

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/NursultanKoshoev11/MobileChatServer/internal/service"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

func newTestNotifier(rt roundTripFunc, concurrency int) *FCMNotifier {
	n := &FCMNotifier{
		ProjectID:   "p",
		ClientEmail: "e@example.invalid",
		PrivateKey:  "unused",
		HTTPClient:  &http.Client{Transport: rt},
		Concurrency: concurrency,
	}
	// Pre-seed the OAuth token so the test never signs a JWT.
	n.accessToken = "test-token"
	n.expiresAt = time.Now().Add(time.Hour)
	return n
}

func tokenFromRequest(t *testing.T, r *http.Request) string {
	var payload struct {
		Message struct {
			Token string `json:"token"`
		} `json:"message"`
	}
	data, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Errorf("decode request: %v", err)
	}
	return payload.Message.Token
}

func TestSendToTokensRunsConcurrentlyWithinBound(t *testing.T) {
	var inFlight, maxInFlight atomic.Int64
	var mu sync.Mutex
	sent := map[string]int{}
	n := newTestNotifier(func(r *http.Request) (*http.Response, error) {
		current := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if current <= prev || maxInFlight.CompareAndSwap(prev, current) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
		token := tokenFromRequest(t, r)
		mu.Lock()
		sent[token]++
		mu.Unlock()
		return jsonResponse(200, `{}`), nil
	}, 4)

	tokens := make([]string, 0, 40)
	for i := 0; i < 20; i++ {
		tokens = append(tokens, fmt.Sprintf("tok-%d", i), fmt.Sprintf(" tok-%d ", i)) // duplicates are dropped
	}
	started := time.Now()
	if _, err := n.SendToTokens(context.Background(), tokens, service.PushMessage{Title: "t", Body: "b"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if len(sent) != 20 {
		t.Fatalf("sent to %d distinct tokens, want 20", len(sent))
	}
	for token, count := range sent {
		if count != 1 {
			t.Fatalf("token %s sent %d times", token, count)
		}
	}
	if got := maxInFlight.Load(); got < 2 || got > 4 {
		t.Fatalf("max in-flight sends = %d, want between 2 and 4", got)
	}
	// 20 sends of 20ms with 4 workers take ~100ms; sequential would take 400ms.
	if elapsed := time.Since(started); elapsed > 350*time.Millisecond {
		t.Fatalf("fan-out was not concurrent: %v", elapsed)
	}
}

func TestSendToTokensKeepsRetryAndInvalidTokenSemantics(t *testing.T) {
	var flakyCalls atomic.Int64
	n := newTestNotifier(func(r *http.Request) (*http.Response, error) {
		switch token := tokenFromRequest(t, r); token {
		case "gone":
			return jsonResponse(404, `{"error":{"status":"NOT_FOUND","details":[{"errorCode":"UNREGISTERED"}]}}`), nil
		case "flaky":
			if flakyCalls.Add(1) < 3 {
				return jsonResponse(503, `unavailable`), nil
			}
			return jsonResponse(200, `{}`), nil
		case "broken":
			return jsonResponse(403, `PERMISSION_DENIED`), nil
		default:
			return jsonResponse(200, `{}`), nil
		}
	}, 0)

	result, err := n.SendToTokens(context.Background(), []string{"ok", "gone", "flaky", "broken"}, service.PushMessage{})
	if err == nil || !strings.Contains(err.Error(), "1 token(s)") {
		t.Fatalf("expected one permanent failure, got %v", err)
	}
	if len(result.InvalidTokens) != 1 || result.InvalidTokens[0] != "gone" {
		t.Fatalf("invalid tokens = %v, want [gone]", result.InvalidTokens)
	}
	if got := flakyCalls.Load(); got != 3 {
		t.Fatalf("transient token attempts = %d, want 3", got)
	}
}

// An alert push has to behave the same on both phones: Android reads the
// channel and sound from the android block, and iOS reads the sound from the
// apns block. The android block was there from the start; the apns one was not,
// so every notification arrived silently on iPhone.
func TestSendToTokensAsksForSoundOnBothPlatforms(t *testing.T) {
	var captured []byte
	n := newTestNotifier(func(r *http.Request) (*http.Response, error) {
		captured, _ = io.ReadAll(r.Body)
		return jsonResponse(http.StatusOK, `{}`), nil
	}, 1)

	_, err := n.SendToTokens(context.Background(), []string{"token-1"}, service.PushMessage{
		Title: "Новая публикация",
		Body:  "Двор: уборка в субботу",
		Data:  map[string]string{"type": "public_request.created", "group_id": "G-1"},
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}

	var payload struct {
		Message struct {
			Token        string            `json:"token"`
			Notification map[string]string `json:"notification"`
			Data         map[string]string `json:"data"`
			Android      struct {
				Priority     string         `json:"priority"`
				Notification map[string]any `json:"notification"`
			} `json:"android"`
			APNS struct {
				Headers map[string]string `json:"headers"`
				Payload struct {
					APS map[string]any `json:"aps"`
				} `json:"payload"`
			} `json:"apns"`
		} `json:"message"`
	}
	if err := json.Unmarshal(captured, &payload); err != nil {
		t.Fatalf("decode request: %v", err)
	}

	message := payload.Message
	if message.Notification["title"] != "Новая публикация" {
		t.Errorf("notification title = %q", message.Notification["title"])
	}
	// The app routes a tapped notification by these keys, so they travel in
	// data, not only in the visible text.
	if message.Data["type"] != "public_request.created" || message.Data["group_id"] != "G-1" {
		t.Errorf("data lost the routing keys: %v", message.Data)
	}
	if message.Android.Priority != "HIGH" {
		t.Errorf("android priority = %q, want HIGH", message.Android.Priority)
	}
	if message.Android.Notification["channel_id"] != "koom_default" {
		t.Errorf("android channel = %v, want koom_default", message.Android.Notification["channel_id"])
	}
	if message.Android.Notification["sound"] != "default" {
		t.Errorf("android sound = %v, want default", message.Android.Notification["sound"])
	}
	if message.APNS.Headers["apns-priority"] != "10" {
		t.Errorf("apns-priority = %q, want 10", message.APNS.Headers["apns-priority"])
	}
	if message.APNS.Payload.APS["sound"] != "default" {
		t.Errorf("aps sound = %v, want default; an iPhone shows the notification without a sound otherwise", message.APNS.Payload.APS["sound"])
	}
}
