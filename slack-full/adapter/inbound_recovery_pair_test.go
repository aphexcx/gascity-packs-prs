package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func queuePairRedrive(t *testing.T, r *inboundRecovery) {
	t.Helper()
	w := httptest.NewRecorder()
	r.handleRedrive(w, httptest.NewRequest(http.MethodPost, "/internal/inbound/redrive",
		strings.NewReader(`{"conversation_id":"CFAKE"}`)))
	if w.Code != http.StatusAccepted {
		t.Fatalf("redrive: %d %s", w.Code, w.Body)
	}
	r.tick(false)
}

func TestRecoverySameSecondPair(t *testing.T) {
	for _, initial := range []string{"delivered", "pending", "held", "failed"} {
		t.Run(initial, func(t *testing.T) {
			const first, second = "420.010001", "420.010002"
			var landed []string
			posts, polls := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet {
					polls++
					if initial != "pending" || !strings.HasSuffix(req.URL.Path, "/receipts/pair") {
						t.Errorf("unexpected poll %s", req.URL.Path)
					}
					if polls == 1 {
						landed = append(landed, first, second)
						fmt.Fprint(w, `{"receipt_id":"pair","state":"concluded","delivery":{"receipt_id":"pair","status":"delivered"}}`)
					} else {
						http.Error(w, "poll unavailable", http.StatusServiceUnavailable)
					}
					return
				}
				var body struct {
					Message externalInboundMessage `json:"message"`
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				posts++
				if posts == 1 {
					text := body.Message.Text
					if a, b := strings.Index(text, "first line"), strings.Index(text, "second line"); a < 0 || b <= a {
						t.Errorf("first POST did not contain the ordered pair: %q", text)
					}
					if initial == "pending" {
						fmt.Fprint(w, `{"delivery":{"receipt_id":"pair","status":"pending"}}`)
						return
					}
					if initial != "delivered" {
						fmt.Fprintf(w, `{"delivery":{"receipt_id":"pair","status":%q,"expected_bytes":80,"delivered_bytes":0,
							"members":[{"session_id":"fake-session","status":%q,"delivered_bytes":0,"expected_bytes":80}]}}`, initial, initial)
						return
					}
					landed = append(landed, first, second)
				} else {
					landed = append(landed, body.Message.ProviderMessageID)
				}
				fmt.Fprintf(w, `{"delivery":{"receipt_id":"ok-%d","status":"delivered"}}`, posts)
			}))
			defer server.Close()
			cfg := recoveryTestConfig(t, server.URL)
			r := cfg.inboundRecovery
			now := time.Unix(900, 0)
			r.now = func() time.Time { return now }
			for _, p := range []pendingChannelInbound{
				testPending("CFAKE", second, "second line"),
				testPending("CFAKE", first, "first line"),
			} {
				p.inbound.Actor = externalActor{ID: "UFAKE" + p.inbound.ProviderMessageID, DisplayName: "staff"}
				cfg.coalescer.enqueue("CFAKE", p)
			}
			cfg.coalescer.flushAheadOf("CFAKE", "")
			if initial == "pending" {
				// One member was persisted just after its sibling.
				key := originKey("CFAKE", second)
				e := r.state.Entries[key]
				e.NextPollAt = e.NextPollAt.Add(time.Millisecond)
				r.put(key, e)
			}
			now = now.Add(5 * time.Second)
			r.tick(false)
			if counts := r.counts()["CFAKE"]; counts.Held != 0 || counts.Dead != 0 || !reflect.DeepEqual(landed, []string{first, second}) {
				t.Fatalf("after 5s: landed=%v posts=%d polls=%d counts=%+v", landed, posts, polls, counts)
			}
			if initial == "pending" && (posts != 1 || polls != 1) {
				t.Fatalf("one submitted batch has one receipt: posts=%d polls=%d", posts, polls)
			}
			queuePairRedrive(t, r)
			now = now.Add(r.bound)
			r.tick(true)
			if !reflect.DeepEqual(landed, []string{first, second}) {
				t.Fatalf("delivered again: %v", landed)
			}
		})
	}
}

func TestRecoveryClearedHold(t *testing.T) {
	for _, afterBound := range []bool{false, true} {
		t.Run(fmt.Sprintf("deadLetter=%t", afterBound), func(t *testing.T) {
			r, now := round2Recovery(t)
			start := *now
			if afterBound {
				r.bound = 10 * time.Second
			}
			receipt := parseDeliveryReceipt([]byte(`{"delivery":{"receipt_id":"blocked","status":"held","delivered_bytes":0,"expected_bytes":50,
				"members":[{"session_id":"fake-session","status":"held","delivered_bytes":0,"expected_bytes":50}]}}`))
			receipt.postStatus = 200
			p := testPending("CFAKE", "421.000001", "held line")
			if err := r.hold(p, receipt, false); err != nil {
				t.Fatal(err)
			}
			landed := 0
			r.send = func(inboundRecoveryEntry) (deliveryReceipt, error) {
				if now.Sub(start) <= 11*time.Second {
					return receipt, errDeliveryUnvouched
				}
				landed++
				return recoveryReceipt("ok", "fake-session", true), nil
			}
			for i := 1; i <= 16; i++ {
				*now = start.Add(time.Duration(i) * time.Second)
				r.tick(false)
				if i == 11 && afterBound {
					if r.counts()["CFAKE"].Dead != 1 {
						t.Fatal("expected a real dead letter")
					}
					queuePairRedrive(t, r)
				}
			}
			if landed != 1 {
				t.Fatalf("5s after release: %d deliveries", landed)
			}
			queuePairRedrive(t, r)
			*now = now.Add(time.Hour)
			r.tick(true)
			if landed != 1 || r.counts()["CFAKE"].Dead != 0 {
				t.Fatalf("redrive after completion: %d deliveries", landed)
			}
		})
	}
}

func TestRecoveryAmbiguousReceiptKeepsBackoff(t *testing.T) {
	r, _ := round2Recovery(t)
	for _, status := range []string{"pending", "partial", "delivered", "no_route", "unknown", ""} {
		receipt := parseDeliveryReceipt([]byte(fmt.Sprintf(`{"delivery":{"status":"failed","delivered_bytes":0,"expected_bytes":40,
			"members":[{"status":%q,"delivered_bytes":0}]}}`, status)))
		receipt.postStatus = 200
		if got := r.retryDelay(2, receipt, nil); got != inboundHoldBackoff[2] {
			t.Errorf("member %q accelerated retry to %s", status, got)
		}
	}
}

func TestRecoveryLongPendingPoll(t *testing.T) {
	r, now := round2Recovery(t)
	start := *now
	p := testPending("CFAKE", "422.000001", "slow receipt")
	if err := r.hold(p, deliveryReceipt{present: true, status: "pending", id: "slow"}, false); err != nil {
		t.Fatal(err)
	}
	r.send = func(inboundRecoveryEntry) (deliveryReceipt, error) {
		t.Fatal("pending delivery was reposted")
		return deliveryReceipt{}, nil
	}
	r.poll = func(context.Context, string) (receiptPollState, deliveryReceipt, error) {
		if now.Sub(start) <= 2*time.Minute {
			return receiptPollPending, deliveryReceipt{}, nil
		}
		return receiptPollConcluded, recoveryReceipt("slow", "fake-session", true), nil
	}
	for i := 1; i <= 126; i++ {
		*now = start.Add(time.Duration(i) * time.Second)
		r.tick(false)
	}
	if r.state.Entries[recoveryKey(p.inbound)].DeliveredAt.IsZero() {
		t.Fatal("conclusion still unseen after 5s")
	}
}
