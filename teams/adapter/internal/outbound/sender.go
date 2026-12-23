// Package outbound owns one account's send queue. Both entry points use
// this sender, so retries, direct commands and gc callbacks share one clock.
package outbound

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"teams-adapter/internal/graph"
	"teams-adapter/internal/token"
)

type Receipt struct {
	Delivered   bool   `json:"delivered"`
	MessageID   string `json:"message_id,omitempty"`
	FailureKind string `json:"failure_kind,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

type Status struct {
	Sent      int    `json:"sent"`
	Queued    int    `json:"queued"`
	LastError string `json:"last_error"`
}

type Sender struct {
	source    *token.Source
	base, dir string
	service   context.Context

	mu             sync.Mutex
	status         Status
	tail           chan struct{}
	next           time.Time // only accessed by the head of the queue
	throttledUntil time.Time
	records        sync.Mutex
	owners         map[messageRef]string
}

func New(ctx context.Context, source *token.Source, base, stateFile string) *Sender {
	s := &Sender{source: source, base: base, dir: stateFile + ".outbound", service: ctx}
	// A nil index fails closed if a receipt could not be read.
	s.owners, s.throttledUntil = restore(s.dir)
	// A previous process may have posted just before it stopped.
	if _, err := os.Stat(s.dir); err == nil {
		s.next = time.Now().Add(time.Second)
	}
	return s
}

func (s *Sender) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Account identifies the current token for registration and receipt replay.
func (s *Sender) Account(ctx context.Context) string {
	tok, err := s.source.Token(ctx)
	if err != nil {
		return ""
	}
	return s.source.VerifyAccount(ctx, tok, s.accountFor)
}

// Use the same token for /me, reconciliation and the POST. A second call
// to Token here could renew between the identity check and delivery.
func (s *Sender) accountFor(ctx context.Context, tok string) string {
	me, err := graph.GetMe(ctx, s.base, tok)
	if err != nil {
		return ""
	}
	return me.ID
}

var chatID = regexp.MustCompile(`^[a-zA-Z0-9._:@+-]+$`)

func failure(kind, reason string) Receipt { return Receipt{FailureKind: kind, Reason: reason} }

func canceled(signIn context.Context, uncertain bool) Receipt {
	if uncertain {
		reason := "delivery unconfirmed; retry with the same key"
		if err := context.Cause(signIn); err != nil {
			reason = err.Error() + "; " + reason
		}
		return failure("transient", reason)
	}
	if err := context.Cause(signIn); err != nil {
		return failure("auth", err.Error())
	}
	return failure("transient", "send timed out or stopped; retry with the same key")
}

var storageFailure = failure("transient", "cannot verify the Teams delivery record; retry with the same key")

const (
	maxQueued  = 16
	sendBudget = 25 * time.Second // leave time for gc's 30-second callback
)

// Send takes a position by linking to the previous request under the mutex.
// Queueing, throttling, lookups and all attempts share the same deadline.
func (s *Sender) Send(caller context.Context, chat, text, key, expectedAccount string) (out Receipt) {
	if !chatID.MatchString(chat) || chat == "." || chat == ".." || strings.TrimSpace(text) == "" || key == "" {
		return failure("permanent", "a valid chat id, text and idempotency key are required")
	}
	path := filepath.Join(s.dir, digest(key)+".json")
	fp := digest(chat + "\x00" + text)
	signIn := s.source.SignIn()
	if signIn.Err() != nil {
		s.records.Lock()
		r, err := load(path)
		out = canceled(signIn, r.Fingerprint != "" && (r.Outcome == nil || r.Outcome.Delivered))
		if err == nil && r.Fingerprint == "" {
			err = (record{Fingerprint: fp, Outcome: &out}).save(path)
		}
		s.records.Unlock()
		if err != nil {
			return storageFailure
		}
		s.mu.Lock()
		s.status.LastError = out.Reason
		s.mu.Unlock()
		return out
	}

	budget, stopBudget := context.WithTimeout(s.service, sendBudget)
	defer stopBudget()
	stopCaller := context.AfterFunc(caller, stopBudget)
	defer stopCaller()
	turn := make(chan struct{})
	s.mu.Lock()
	if s.status.Queued >= maxQueued {
		s.status.LastError = "send queue full"
		s.mu.Unlock()
		return failure("transient", "Teams send queue full; retry with the same key")
	}
	prev := s.tail
	s.tail = turn
	if prev != nil {
		s.status.Queued++
	}
	s.mu.Unlock()
	if prev != nil {
		<-prev
		s.mu.Lock()
		s.status.Queued--
		s.mu.Unlock()
	}
	defer func() {
		s.mu.Lock()
		if s.tail == turn {
			s.tail = nil
		}
		close(turn)
		s.mu.Unlock()
	}()

	ctx, cancel := context.WithCancel(signIn)
	defer cancel()
	stop := context.AfterFunc(budget, cancel)
	defer stop()
	if budget.Err() != nil {
		cancel()
	}
	s.records.Lock()
	r, err := load(path)
	s.records.Unlock()
	if err != nil || s.owners == nil {
		return storageFailure
	}
	if r.Fingerprint != "" && r.Fingerprint != fp {
		return failure("permanent", "this key belongs to another message")
	}
	if r.Account != "" && expectedAccount != "" && r.Account != expectedAccount {
		return failure("permanent", "this key belongs to another Teams account")
	}
	if r.Outcome != nil {
		if r.Account != "" {
			current := s.Account(ctx)
			if current == "" {
				return failure("transient", "cannot identify the Teams account")
			}
			if current != r.Account {
				return failure("permanent", "this key belongs to another Teams account")
			}
		}
		return *r.Outcome
	}
	if r.Fingerprint != "" && r.ThrottledUntil.IsZero() && (r.Before == nil || r.Before.IDs == nil) {
		// Older pending records contain only a local timestamp. It is
		// unsafe to invent a pre-send boundary after the fact.
		return failure("transient", "old delivery unconfirmed; check the chat before sending again")
	}
	r.Fingerprint = fp
	r.ChatHash = digest(chat)

	out, summary, final := s.deliver(ctx, budget, signIn, path, &r, chat, text, expectedAccount)
	if final {
		if out.Delivered {
			s.owners[messageRef{r.ChatHash, out.MessageID}] = path
		}
		r.Outcome = &out
		r.Before = nil
		if err := s.save(path, r); err != nil {
			out, summary = storageFailure, storageFailure.Reason
		}
	}
	s.mu.Lock()
	if out.Delivered {
		s.status.Sent++
	} else {
		s.status.LastError = summary
	}
	s.mu.Unlock()
	return out
}

func (s *Sender) save(path string, r record) error {
	s.records.Lock()
	defer s.records.Unlock()
	return r.save(path)
}

func wait(ctx context.Context, until time.Time) bool {
	if d := time.Until(until); d > 0 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
		}
	}
	return ctx.Err() == nil
}

// deliver returns a caller receipt, a body-free status summary and whether
// the key is settled. A transient read failure leaves the attempt on disk.
func (s *Sender) deliver(ctx, budget, signIn context.Context, path string, r *record, chat, text, expected string) (Receipt, string, bool) {
	backoff := time.Second
	retryAt := s.next
	throttles := 0
	deadline, _ := budget.Deadline()
	taken := func(id string) bool {
		// Older receipts lack the chat hash. Reserve those IDs conservatively.
		owner := s.owners[messageRef{r.ChatHash, id}]
		return (owner != "" && owner != path) || s.owners[messageRef{"", id}] != ""
	}
	for attempts := 0; ; {
		if ctx.Err() == nil && (s.throttledUntil.After(deadline) || throttles >= 3) {
			return failure("transient", "Graph HTTP 429; retry later with the same key"), "Graph HTTP 429", false
		}
		if s.throttledUntil.After(retryAt) {
			retryAt = s.throttledUntil
		}
		if !wait(ctx, retryAt) {
			out := canceled(signIn, r.Before != nil)
			return out, out.Reason, out.FailureKind == "auth"
		}
		// A renewal can itself discover a lapse. Its account lookup and
		// notice must be able to finish after the sign-in is canceled.
		tok, err := s.source.Token(budget)
		if ctx.Err() != nil {
			continue
		}
		if err != nil {
			return failure("transient", "the key holder could not supply a Graph token"), "token unavailable", false
		}
		account := s.source.VerifyAccount(ctx, tok, s.accountFor)
		if ctx.Err() != nil {
			continue
		}
		if account == "" {
			return failure("transient", "cannot identify the Teams account"), "account unavailable", false
		}
		if (expected != "" && expected != account) || (r.Account != "" && r.Account != account) {
			return failure("permanent", "this message belongs to another Teams account"), "account mismatch", false
		}
		r.Account = account
		if r.Before != nil {
			id, err := graph.Find(ctx, s.base, tok, chat, account, text, r.Before, taken)
			if ctx.Err() != nil {
				continue
			}
			if err != nil {
				return failure("transient", err.Error()), "cannot verify delivery", false
			}
			if id != "" {
				return Receipt{Delivered: true, MessageID: id}, "", true
			}
			if attempts >= 3 {
				return failure("transient", "Graph did not confirm delivery; retry with the same key"), "delivery unconfirmed", false
			}
		} else {
			before, err := graph.Snapshot(ctx, s.base, tok, chat)
			if ctx.Err() != nil {
				continue
			}
			if err != nil {
				return failure("transient", err.Error()), "cannot read chat before sending", false
			}
			r.Before = before
			r.ThrottledUntil = time.Time{}
			if err := s.save(path, *r); err != nil {
				return storageFailure, storageFailure.Reason, false
			}
		}
		if ctx.Err() != nil {
			continue
		}
		result := graph.Post(ctx, s.base, tok, chat, text)
		// Measure from the answer so even variable network latency cannot
		// compress adjacent writes at the service.
		s.next = time.Now().Add(time.Second)
		switch {
		case result.ID != "":
			if taken(result.ID) {
				return failure("transient", "Graph returned an already recorded message id; check the chat"), "message id conflict", true
			}
			return Receipt{Delivered: true, MessageID: result.ID}, "", true
		case result.Status == 429:
			throttles++
			r.Before = nil // a definite refusal, no reconciliation needed
			s.throttledUntil = time.Now().Add(max(time.Second, result.RetryAfter))
			r.ThrottledUntil = s.throttledUntil
			if err := s.save(path, *r); err != nil {
				return storageFailure, storageFailure.Reason, false
			}
			s.mu.Lock()
			s.status.LastError = "Graph HTTP 429"
			s.mu.Unlock()
		case result.Status >= 400 && result.Status < 500:
			summary := fmt.Sprintf("Graph HTTP %d", result.Status)
			reason := strings.TrimSpace(summary + " " + result.Code + " " + result.Message)
			kind := "permanent"
			switch result.Status {
			case 401, 403:
				kind = "auth"
			case 404:
				kind = "not_found"
			}
			return failure(kind, reason), summary, true
		default:
			attempts++
			retryAt = time.Now().Add(backoff)
			backoff *= 2
		}
	}
}
