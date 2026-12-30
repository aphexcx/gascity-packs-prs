package gcclient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"gchat-adapter/internal/wire"
)

func TestUnansweredPostRequestBounds(t *testing.T) {
	const caller = 5 * time.Minute
	for name, call := range clientCalls() {
		t.Run(name, func(t *testing.T) {
			want := 35 * time.Second
			switch name {
			case "inbound":
				want = 120 * time.Second
			case "outbound":
				want = caller // a send has no bound but its caller's
			}
			c := New("http://gc.invalid", "examplecity")
			c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				end, ok := r.Context().Deadline()
				if left := time.Until(end); !ok || left > want || left < want-time.Second {
					t.Errorf("request bound = %v, want %v", left, want)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})
			ctx, cancel := context.WithTimeout(t.Context(), caller)
			defer cancel()
			if err := call(ctx, c); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOnlyAnAnswerOrNoConnectionSettlesARequest(t *testing.T) {
	ok := func(body string) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	for name, row := range map[string]struct {
		answer     func() (*http.Response, error)
		unanswered bool
	}{
		"connection closed": {func() (*http.Response, error) { return nil, io.EOF }, true},
		"time is up":        {func() (*http.Response, error) { return nil, context.DeadlineExceeded }, true},
		"half an answer":    {func() (*http.Response, error) { return ok(`{"Receipt":`) }, true},
		"no connection": {func() (*http.Response, error) {
			return nil, &net.OpError{Op: "dial", Err: errors.New("connection refused")}
		}, false},
		"error status": {func() (*http.Response, error) {
			return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := New("http://gc.invalid", "examplecity")
			c.http.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { return row.answer() })
			_, err := c.Outbound(t.Context(), wire.OutboundRequest{})
			if err == nil || IsUnanswered(err) != row.unanswered {
				t.Fatalf("%v: unanswered=%v, want %v", err, IsUnanswered(err), row.unanswered)
			}
		})
	}
}

func TestUnansweredPostReadsSlowAnswer(t *testing.T) {
	c := New("http://gc.invalid", "examplecity")
	c.http.Timeout = 35 * time.Millisecond
	c.inboundTimeout = time.Second
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		select {
		case <-time.After(100 * time.Millisecond):
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"delivery":{"status":"delivered","receipt_id":"receipt-example"}}`))}, nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	result, err := c.Inbound(context.Background(), wire.InboundMessage{})
	if err != nil || result.Delivery.Status != "delivered" {
		t.Fatalf("slow answer = %q, %v", result.Delivery.Status, err)
	}
}

func TestUnansweredPostHealthDeadline(t *testing.T) {
	c := New("http://gc.invalid", "examplecity")
	if c.healthTimeout != 5*time.Second {
		t.Fatalf("health deadline = %v", c.healthTimeout)
	}
	c.healthTimeout = 25 * time.Millisecond
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/health" || r.Method != http.MethodGet {
			t.Fatalf("unexpected health request %s %s", r.Method, r.URL.Path)
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if _, proof := c.Uptime(ctx); proof || ctx.Err() != nil {
		t.Fatal("health timeout should end the probe before its parent")
	}
}
