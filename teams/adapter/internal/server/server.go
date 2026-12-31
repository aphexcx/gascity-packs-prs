// Package server answers gc on the private Teams service socket.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"teams-adapter/internal/inbound"
	"teams-adapter/internal/outbound"
	"teams-adapter/internal/token"
)

// NotHearing is what /status says in place of "ready" while Microsoft has not
// confirmed the subscription. Health, the registration with gc and the sends
// go by the sign-in alone: such a box can still answer, and a restart would
// not help it.
const NotHearing token.State = "not-hearing"

// Health is the /healthz body.
type Health struct {
	State  token.State `json:"state"`
	Reason string      `json:"reason"`
}

// New returns the service's handler, reading the state through status.
func New(status func() token.Status, city string, sender *outbound.Sender) http.Handler {
	return WithInbound(status, func() inbound.Status { return inbound.Status{} }, nil, city, sender, nil)
}

// WithInbound also answers for the reader. resubscribe asks it for a new subscription.
func WithInbound(status func() token.Status, reader func() inbound.Status, resubscribe func(context.Context) inbound.Resubscribed, city string, sender *outbound.Sender, chats *outbound.Chats) http.Handler {
	mux := http.NewServeMux()
	if resubscribe != nil {
		mux.HandleFunc("POST /commands/resubscribe", func(w http.ResponseWriter, r *http.Request) {
			// Go notices that the sender has gone only when the body was read to
			// its end. Before that nothing is asked for.
			if _, err := io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, 4096)); err != nil {
				http.Error(w, "invalid Teams command", http.StatusBadRequest)
				return
			}
			respond(w, resubscribe(r.Context()))
		})
	}
	if sender != nil {
		routes(mux, city, sender)
	}
	if chats != nil {
		chatRoutes(mux, chats)
	}
	// /healthz always answers 200, so gc keeps the service up while the
	// sign-in is missing: a restart would not sign anyone in.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		st := status()
		health := "degraded"
		if st.State == token.Ready {
			health = "ok"
		}
		w.Header().Set("X-GC-Health", health)
		respond(w, Health{State: st.State, Reason: st.Reason})
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		var st outbound.Status
		if sender != nil {
			st = sender.Status()
		}
		signIn, in := status(), reader()
		if signIn.State == token.Ready && in.NotHearing != "" {
			signIn.State, signIn.Reason = NotHearing, in.NotHearing
			if !in.Since.IsZero() {
				signIn.Since = in.Since
			}
		}
		respond(w, struct {
			token.Status
			Inbound  inbound.Status  `json:"inbound"`
			Outbound outbound.Status `json:"outbound"`
		}{signIn, in, st})
	})
	return mux
}

func respond(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// Listen binds the service socket (mode 600), replacing a stale socket left
// by an earlier run but never one a live service still answers on.
func Listen(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("service socket %s exists and is not a socket", path)
		}
		c, dialErr := net.DialTimeout("unix", path, 50*time.Millisecond)
		if dialErr == nil {
			c.Close()
			return nil, fmt.Errorf("another service already answers on %s", path)
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("cannot tell whether %s is stale: %w", path, dialErr)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}
