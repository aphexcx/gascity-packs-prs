// Package inbound maps Chat changes to durable gc turns. A POST that gc does
// not answer is settled by proof or made again, marked as a possible repeat
// (unanswered.go). Other ambiguous deliveries are retained for an operator.
package inbound

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"gchat-adapter/internal/accounts"
	"gchat-adapter/internal/ack"
	"gchat-adapter/internal/catchup/queue"
	"gchat-adapter/internal/chat"
	"gchat-adapter/internal/config"
	"gchat-adapter/internal/gcclient"
	"gchat-adapter/internal/ledger"
	"gchat-adapter/internal/media"
	"gchat-adapter/internal/neversilent"
	"gchat-adapter/internal/principal"
	"gchat-adapter/internal/provenance"
	"gchat-adapter/internal/puller"
	"gchat-adapter/internal/wire"
	api "google.golang.org/api/chat/v1"
	"google.golang.org/api/googleapi"
)

type Options struct {
	Ack *ack.Service
	// Accounts knows the city's other Google Chat services; nil means none.
	Accounts    *accounts.Book
	NeverSilent *neversilent.Engine
	Config      *config.Config
	Ledger      *ledger.Ledger
	// LedgerMu must be the same mutex used by every other ledger consumer.
	LedgerMu       *sync.Mutex
	LedgerPath     string
	GC             *gcclient.Client
	Chat           *chat.Client
	IdentityUserID string
	// Principals writes who is speaking as each turn's first line; nil means
	// no owners, no organization, no directory: everyone is external until
	// the identity's own Workspace domain is learned from its own messages.
	Principals *principal.Resolver
	SenderFill *SenderFill
	Logger     puller.Logger
	// Save optionally replaces Ledger.Save. It runs with LedgerMu held and must
	// durably save the supplied snapshot without retaining or modifying it.
	Save func(*ledger.Ledger) error
	// RetryDelay defaults to one second; retries back off exponentially. The
	// first four POSTs of a change wait 1, 2 and 4 times it inside the gate.
	RetryDelay time.Duration
	// SpaceJoined is told, outside the ledger lock, when the identity's own
	// membership in a space it did not know is observed. The app then sweeps
	// that space's history from the join time: Google's all-spaces subscription
	// does not deliver a newly joined space's messages at once (seen live).
	SpaceJoined func(space string)
	// InHand is told when a line is in hand, one that arrives or one on its way
	// to gc, and when there is none any more. It must be quick.
	InHand func(bool)
	// PendingDeadline bounds receipt polling from the change's latest POST
	// (ChangeState.Posted; Created for a record without it). The default is
	// one hour, matching gc's receipt retention period.
	PendingDeadline time.Duration
	// Now supplies wall time for durable timestamps and pending deadlines.
	Now func() time.Time
	// RetryCap caps the wait between the POSTs that follow the fourth, when gc
	// keeps answering "not delivered". The default is DefaultRetryCap.
	RetryCap time.Duration
	// RetryBound ends every change in intent at its recorded time plus this
	// bound, whether it is retrying or held behind an earlier change of its
	// space. The default is DefaultRetryBound.
	RetryBound time.Duration
	// StuckAfter counts from the recorded time, or the latest POST if later
	// while pending, before a waiting mail. The default is DefaultStuckAfter.
	StuckAfter time.Duration
	// Raise tells the city's agent about one stuck or unresolved change. Poll
	// calls it at the end of its pass, outside the gate and the ledger lock,
	// at most RaisesPerPass times. It returns nil only once the report was
	// sent; a failure is tried again on a later pass, at most once a minute.
	// Nil disables raising.
	Raise func(context.Context, Raise) error
}

const (
	DefaultRetryCap   = time.Minute
	DefaultRetryBound = 24 * time.Hour
	DefaultStuckAfter = 2 * time.Minute
	// RaisesPerPass bounds the Raise calls of one poll pass.
	RaisesPerPass = 4
	// firstPOSTs run inside the gate with today's waits; later POSTs are
	// driven by Poll, one per call, no earlier than NextAttempt.
	firstPOSTs = 4
	// raiseRetry is the least time between two raise attempts of one change.
	raiseRetry = time.Minute
)

// Raise is one stuck or unresolved change for the city's agent. Body is the
// whole mail: it names the change and the commands for it, and never carries
// the message's text, the sender or gc's error text.
type Raise struct {
	// ID is the change ID that gc gchat resolve takes.
	ID      string
	Space   string
	Thread  string
	Message string
	Body    string
	// To is the seat that owns the room, for a mail about a message that
	// still waits. It is empty for the identity's agent.
	To string
	// Ended marks a mail that says the message ended unresolved. It has its
	// own dedup key: a waiting mail of the same message may have reached gc
	// with its result lost, and gc drops a mail whose key is still live.
	Ended bool
	// Recorded is when the change's current life was recorded (its Created;
	// a replay starts a new life). The dedup key carries it.
	Recorded time.Time
}

// DedupKey is the mail's key at gc below the app's city and identity: one
// per life of the change and kind of mail. A retry of one mail keeps its key,
// so a send whose result was lost stays one mail at gc. A replay's life has
// keys of its own: gc drops a send whose key is still live, and a key of the
// earlier life must not drop a mail of the replay (gp-t542). The hash keeps
// the change ID out of the key. A mail to the room's seat has its own key, so
// a failed one does not drop the same mail to the identity's agent.
func (r Raise) DedupKey() string {
	sum := sha256.Sum256([]byte(r.ID + "\x00" + r.Recorded.UTC().Format(time.RFC3339Nano)))
	key := fmt.Sprintf("delivery:%x", sum)
	if r.Ended {
		key += ":ended"
	}
	if r.To != "" {
		key += ":seat"
	}
	return key
}

type Processor struct {
	opts Options
	gate chan struct{}
	// receiptPost is used only under gate. A new generation starts without proof.
	receiptPost time.Time
	// handed is that InHand was told of a line, back the message SettleLeft is
	// telling now. Both are used only under gate.
	handed bool
	back   string
	// leftNext is when Google is asked again after it did not answer for a
	// message in SettleLeft, leftDelay the wait before it; only its worker
	// uses them.
	leftNext  time.Time
	leftDelay time.Duration
	// wait is the in-gate wait of the first POSTs; tests replace it.
	wait func(context.Context, time.Duration) error
	// raiseMu serializes the raise phase of concurrent polls. raiseTried
	// throttles a change whose report failed; it is process memory only.
	raiseMu       sync.Mutex
	raiseTried    map[string]time.Time
	windowChanged chan struct{}
	windowWait    func(context.Context, time.Duration, <-chan struct{}) error
	recoverHeld   map[string]bool
	// lookMu serializes the looks at the logs of sessions with queued changes.
	// looked is the end of the latest look at each, unread the first of the
	// failed looks since a good one; process memory only.
	lookMu         sync.Mutex
	looked, unread map[string]time.Time
	// doubtMu serializes the looks for changes in doubt, and guards doubts.
	doubtMu sync.Mutex
	doubts  map[string]doubt
	// ownThreadScan is ownThreadReply, the scan of the ledger for the
	// identity's earlier post in a thread; tests count its calls.
	ownThreadScan func(*ledger.Ledger, *api.Message) bool
}

// ErrCredentials identifies a lookup held until Chat credentials or scopes are repaired.
var ErrCredentials = errors.New("inbound: credentials unavailable")

// ThreadReplyLine is the last line of a turn that a room set to mentions
// delivers only as a person's untagged reply in a thread where the identity
// posted earlier (ownThreadReply), or as an untagged edit of one, so the
// agent can tell it from a tag. Its change records it
// (ledger.ChangeState.ThreadLine), and history leaves it out.
const ThreadReplyLine = "[reply in your thread]"

func New(opts Options) (*Processor, error) {
	if opts.Principals == nil {
		opts.Principals = principal.New(principal.Options{})
	}
	if opts.Config == nil || opts.Ledger == nil || opts.LedgerMu == nil || opts.GC == nil || opts.Chat == nil || (opts.Save == nil && opts.LedgerPath == "") {
		return nil, errors.New("inbound: config, clients, ledger, shared mutex and persistence are required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.RetryDelay == 0 {
		opts.RetryDelay = time.Second
	}
	if opts.RetryDelay < 0 {
		return nil, errors.New("inbound: retry delay must be positive")
	}
	if opts.PendingDeadline == 0 {
		opts.PendingDeadline = time.Hour
	}
	if opts.PendingDeadline < 0 {
		return nil, errors.New("inbound: pending deadline must be positive")
	}
	for _, d := range []struct {
		value    *time.Duration
		fallback time.Duration
		name     string
	}{{&opts.RetryCap, DefaultRetryCap, "retry cap"}, {&opts.RetryBound, DefaultRetryBound, "retry bound"}, {&opts.StuckAfter, DefaultStuckAfter, "stuck threshold"}} {
		if *d.value == 0 {
			*d.value = d.fallback
		}
		if *d.value < 0 {
			return nil, errors.New("inbound: " + d.name + " must be positive")
		}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Save == nil {
		opts.Save = func(l *ledger.Ledger) error { return l.Save(opts.LedgerPath) }
	}
	p := &Processor{opts: opts, gate: make(chan struct{}, 1), wait: wait, raiseTried: map[string]time.Time{}, doubts: map[string]doubt{},
		windowChanged: make(chan struct{}, 1), windowWait: windowWait, recoverHeld: map[string]bool{}, looked: map[string]time.Time{}, unread: map[string]time.Time{}, ownThreadScan: ownThreadReply}
	opts.LedgerMu.Lock()
	for id, c := range opts.Ledger.Changes {
		if isHeld(c) {
			p.recoverHeld[id] = true
		}
	}
	opts.LedgerMu.Unlock()
	return p, nil
}

// Handle is a puller.Handler. Pending receipts are durable recovery obligations,
// so they permit Ack; Poll must run regularly (normally every five seconds).
// Network requests never hold LedgerMu. Handle and Poll serialize their work,
// including live and catch-up callers, and waiting callers honor cancellation.
func (p *Processor) Handle(ctx context.Context, ev *puller.Event) (puller.Outcome, error) {
	return p.handle(ctx, ev, false, p.observeArrivals(ev))
}

// Observe established, in-bounds arrivals before the delivery gate. For a
// provisional space or a first-read exception, wait for that change's actual
// history decision. An earlier change in the same batch may establish the join.
func (p *Processor) observeArrivals(ev *puller.Event) map[int]func() {
	if p.opts.Ack == nil || ev == nil {
		return nil
	}
	seen := p.opts.Now()
	for _, c := range ev.Changes {
		if validate(c) != nil {
			return nil
		}
	}
	id := p.identity()
	if id == "" {
		return nil
	}
	peers := p.opts.Accounts.Peers()
	var deferred map[int]func()
	for i, c := range ev.Changes {
		m := c.Message
		if c.Kind != "message.created" || m == nil || m.Sender == nil || m.Sender.Type == "BOT" || m.Sender.Name == id || accounts.Ours(peers, m.Sender.Name) {
			continue
		}
		p.opts.LedgerMu.Lock()
		l := p.opts.Ledger
		known := l.Changes[m.Name] != nil
		s := l.Spaces[c.Space]
		established := s != nil && (!s.JoinedAt.IsZero() || !s.MessageCursor.IsZero())
		admitted := established && HistorySkipCause(l, c) == ""
		// observe below reads the scan's answer only for a message with no
		// tag of the identity outside a DM, with the kind resolveSpace gives
		// it: the ledger's, else the event's. It reads the room's setting
		// after the scan, so a room set to all still scans here.
		kind := ""
		if s != nil {
			kind = s.Kind
		}
		if kind == "" && m.Space != nil {
			kind = spaceKind(m.Space)
		}
		threaded := !known && kind != "dm" && !mentions(m, id) && p.ownThreadScan(l, m)
		p.opts.LedgerMu.Unlock()
		if known {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, m.CreateTime)
		if err != nil || seen.Sub(at) > ack.MaxAge {
			continue
		}
		in := ack.Input{Conversation: c.Space, Message: m.Name, Text: m.Text, Time: at, Seen: seen, Human: true}
		if m.Thread != nil {
			in.Thread = m.Thread.Name
		}
		// Space lookup may need HTTP; it belongs to the independent arrival path.
		// With the acknowledgement off it makes no call the base does not make:
		// the kind comes from the ledger or the event, or the message gets no
		// stopwatch inbound line.
		observe := func() {
			ctx, cancel := context.WithTimeout(context.Background(), ack.ReactionBudget)
			defer cancel()
			s, err := p.resolveSpace(ctx, c.Space, c.Message.Space, p.opts.Ack.Choice.Enabled())
			if err != nil {
				return
			}
			// The wake gate's rule: in a room set to mentions, a reply in the
			// identity's thread is addressed as a tag is. A room set to all
			// keeps its acknowledgement as before.
			in.Addressed = s.Kind == "dm" || mentions(c.Message, id) || threaded && s.Wake == "mentions"
			if !in.Addressed && s.Wake == "mentions" {
				return
			}
			p.opts.Ack.Observe(in)
		}
		// With a second account, only the one that tells the city of the
		// message reacts to it, so the reaction waits for that decision.
		if admitted && len(peers) == 0 {
			go observe()
		} else {
			if deferred == nil {
				deferred = make(map[int]func())
			}
			deferred[i] = observe
		}
	}
	return deferred
}

// HandleChange feeds one catch-up change through the same validation, wake
// policy, dedup and delivery path as live events. Its durable turn includes a
// [catch-up] header; no synthetic transport ID is needed. As with Handle, Ack
// can include a durable pending receipt, whose resolution belongs to Poll.
func (p *Processor) HandleChange(ctx context.Context, c puller.Change) (puller.Outcome, error) {
	return p.handle(ctx, &puller.Event{Changes: []puller.Change{c}}, true, nil)
}

func (p *Processor) handle(ctx context.Context, ev *puller.Event, catchUp bool, arrivals map[int]func()) (puller.Outcome, error) {
	if err := p.enter(ctx); err != nil {
		return puller.Nack, err
	}
	defer p.leave()
	p.hand()
	if ev == nil {
		return puller.Quarantine, errors.New("inbound: missing event")
	}
	if err := p.flushWindows(ctx); err != nil {
		// Existing obligations retain their own failure. Record this event
		// before deciding its outcome, even when another space is unavailable.
		p.opts.Logger.Warn("inbound window deferred; retained for retry")
	}
	l, err := p.snapshot()
	if err != nil {
		return puller.Nack, err
	}
	if (ev.PubSubID != "" && l.Transport.Seen("pubsub:"+ev.PubSubID)) || (ev.CloudEventID != "" && l.Transport.Seen("cloudevent:"+ev.CloudEventID)) {
		return puller.Ack, nil
	}
	// Validate the whole batch before accepting any changes. The puller preserves
	// the raw event when Quarantine is returned.
	changes := make([]puller.Change, len(ev.Changes))
	for i, c := range ev.Changes {
		s := l.Spaces[c.Space]
		bounded := !ledger.HistoryBound(s, l.HistoryFloor).IsZero() || s == nil || (s.MessageCursor.IsZero() && s.JoinedAt.IsZero())
		if bounded {
			c = historyTime(c)
		}
		if err := validate(c); err != nil {
			return puller.Quarantine, err
		}
		changes[i] = c
	}
	if len(ev.Changes) > 0 && p.identity() == "" {
		return puller.Nack, errors.New("inbound: identity user ID unavailable")
	}
	for i, c := range changes {
		if err := ctx.Err(); err != nil {
			return puller.Nack, err
		}
		if err := p.change(ctx, c, catchUp, arrivals[i]); err != nil {
			return puller.Nack, err
		}
	}
	if catchUp {
		for _, c := range ev.Changes {
			if err := p.flushSpace(ctx, c.Space, true, true, ""); err != nil {
				return puller.Nack, err
			}
		}
	}
	if ev.PubSubID == "" && ev.CloudEventID == "" {
		return puller.Ack, nil
	}
	err = p.update(func(l *ledger.Ledger) {
		if ev.PubSubID != "" {
			l.Transport.Add("pubsub:" + ev.PubSubID)
		}
		if ev.CloudEventID != "" {
			l.Transport.Add("cloudevent:" + ev.CloudEventID)
		}
	})
	if err != nil {
		return puller.Nack, err
	}
	return puller.Ack, nil
}

// Poll performs one recovery pass with the work around it, one after the
// other. The app runs the three parts in workers of their own, every five
// seconds: SettleQueued, SettleUnanswered, Pass and RaiseDue. Concluded receipts are honored even past the pending deadline;
// lookup failures past that deadline get one persisted grace pass. Changes are
// taken oldest first, so the changes of one space follow each other in one
// pass once the first lands. Before the pass Poll looks for the changes gc
// queued or did not answer, so a lost one is posted in the same call. After the
// pass, outside the gate, Poll raises what is due (see Options.Raise); a raise
// failure is logged, not returned.
func (p *Processor) Poll(ctx context.Context) error {
	err := errors.Join(p.SettleQueued(ctx), p.SettleUnanswered(ctx), p.Pass(ctx))
	p.raise(ctx)
	return err
}

// Pass is Poll without the raise phase, for a caller that answers a request
// (resolve --replay): a mail must not hold that answer. The app's poll loop
// raises on its next pass, within seconds.
func (p *Processor) Pass(ctx context.Context) error {
	if err := p.enter(ctx); err != nil {
		return err
	}
	defer p.leave()
	l, err := p.snapshot()
	if err != nil {
		return err
	}
	// Older writers may have recorded a withdrawal without refreshing an
	// already-stopped copy. Clean it before any member can change on resume.
	if invalidateWithdrawnCopies(l, "") {
		if err := p.update(func(current *ledger.Ledger) { invalidateWithdrawnCopies(current, "") }); err != nil {
			return err
		}
	}
	var failures []error
	if err := p.flushWindows(ctx); err != nil {
		failures = append(failures, err)
	}
	if err := p.opts.NeverSilent.WithHistory(func() error {
		var err error
		l, err = p.snapshot()
		if err != nil {
			return err
		}
		return ReconcileNeverSilent(l, p.opts.NeverSilent)
	}); err != nil {
		return err
	}
	p.cleanupMediaPass(ctx, l)
	ids := make([]string, 0)
	for id, c := range l.Changes {
		if (c.Status == "pending" && !IsQueued(c)) || c.Status == "intent" {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return earlier(l.Changes[ids[i]], l.Changes[ids[j]]) })
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		c := l.Changes[id]
		if c.Status == "intent" {
			if err := p.resume(ctx, id); err != nil {
				failures = append(failures, err)
			}
			continue
		}
		r, err := p.opts.GC.Receipt(ctx, c.ReceiptID)
		if err != nil {
			failures = append(failures, errors.New("inbound: receipt lookup failed"))
			if ctx.Err() == nil {
				late := !p.opts.Now().Before(sentAt(c).Add(p.opts.PendingDeadline))
				var saveErr error
				if late && c.Reason == receiptLookupGrace {
					saveErr = p.unclear(id, "receipt lookup failed beyond deadline")
				} else if late || c.Reason == receiptLookupGrace {
					// Reason is durable while pending; Attempts counts POSTs only.
					// A pre-deadline pass breaks the streak after a clock correction.
					saveErr = p.update(func(l *ledger.Ledger) {
						if current := l.Changes[id]; current != nil && current.Status == "pending" {
							current.Reason = ""
							if late {
								current.Reason = receiptLookupGrace
							}
						}
					})
				}
				if saveErr != nil {
					failures = append(failures, saveErr)
				}
			}
			continue
		}
		switch r.State {
		case "pending":
			if !p.opts.Now().Before(sentAt(c).Add(p.opts.PendingDeadline)) {
				err = p.unclear(id, "receipt pending beyond deadline")
			} else if c.Reason == receiptLookupGrace {
				err = p.update(func(l *ledger.Ledger) {
					if current := l.Changes[id]; current != nil && current.Status == "pending" {
						current.Reason = ""
					}
				})
			}
		case "concluded":
			if r.Delivery.Status == "pending" {
				err = p.concludedPending(id, r.Delivery)
			} else {
				err = p.outcome(id, r.Delivery)
				if err == nil {
					err = p.resume(ctx, id)
				}
			}
		default:
			err = p.unclear(id, "receipt unavailable or unknown")
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

const receiptLookupGrace = "receipt lookup failed beyond deadline; retry pending"

// Durable reasons this file judges by, beside the many it only reports.
const (
	reasonRetry      = "retry"
	reasonWithdrawn  = "message deleted or superseded before retry"
	reasonExhausted  = "delivery retries exhausted"
	reasonRetryBound = "not delivered within the retry bound"
	reasonHeld       = "gc holds the delivery; operator attention"
	reasonLanded     = "landed_unconfirmed"
	reasonQueued     = "queued by gc for the agent's session"
	// The end of a queued change; see queued.go.
	reasonQueuedUnseen = "gc queued the message and the agent's session never showed it"
)

// The closed set of ChangeState.Cause. A waiting change has one of the first
// four, or unanswered; an unresolved change keeps its waiting word when a bound ended it.
const (
	causeDraftDeferred      = "draft_deferred"
	causePendingInteraction = "pending_interaction"
	causeNotDelivered       = "not_delivered"
	causeBehindEarlier      = "behind_earlier"
	causeHeld               = "held"
	causeWithdrawn          = "withdrawn"
	causeQueuedUnseen       = "queued_unseen"
	causeUnanswered         = "unanswered"
	causeUnknown            = "unknown"
)

// causeOtherAccount is on a change recorded as local because another Google
// Chat account of this city tells of it, or wrote it.
const causeOtherAccount = "other_account"

// earlier is the order of changes: by recorded time, then by ID.
func earlier(a, b *ledger.ChangeState) bool {
	if a.Created.Equal(b.Created) {
		return a.ID < b.ID
	}
	return a.Created.Before(b.Created)
}

// sentAt is when the latest POST was made; a record written before Posted
// existed counts from when it was recorded.
func sentAt(c *ledger.ChangeState) time.Time {
	if c.Posted.IsZero() {
		return c.Created
	}
	return c.Posted
}

// heldBack reports whether an earlier change of c's space is in intent: a
// later message never overtakes one that is still retrying or not yet sent.
// A pending change holds nothing (gp-dl26, ruling B). Holding behind it spaced
// a busy agent's burst one receipt apart and mailed false alarms. The cost,
// accepted: a later message can reach the agent before an earlier one whose
// receipt then concludes "failed" and is retried, as adapter 0.5.0 allows.
func heldBack(l *ledger.Ledger, c *ledger.ChangeState) bool {
	for _, other := range l.Changes {
		if other.Space == c.Space && other.ID != c.ID && other.Status == "intent" && earlier(other, c) {
			return true
		}
	}
	return false
}

// retryWait continues the in-gate doubling after the first POSTs:
// RetryDelay * 2^(attempts-1), capped at RetryCap before it can overflow.
func (p *Processor) retryWait(attempts int) time.Duration {
	d := p.opts.RetryDelay
	for i := 1; i < attempts; i++ {
		if d >= p.opts.RetryCap-d {
			return p.opts.RetryCap
		}
		d *= 2
	}
	return min(d, p.opts.RetryCap)
}

// ends reports a change that has reached its bound.
func (p *Processor) ends(c *ledger.ChangeState, now time.Time) bool {
	return !now.Before(c.Created.Add(p.opts.RetryBound))
}

// waits reports a change whose next attempt is still to come. No wait is longer
// than RetryCap: after a wall clock was set back, a next attempt further away
// than that is due.
func (p *Processor) waits(c *ledger.ChangeState, now time.Time) bool {
	return now.Before(c.NextAttempt) && c.NextAttempt.Sub(now) <= p.opts.RetryCap
}

// waitCause names why gc did not deliver, from its status and error texts.
// The texts are read here and never stored or logged.
func waitCause(d wire.Delivery) string {
	if d.Status == "held" {
		return causeDraftDeferred
	}
	cause := causeNotDelivered
	for _, m := range d.Members {
		if strings.Contains(m.Error, "preserved draft deferred delivery") {
			return causeDraftDeferred
		}
		if strings.Contains(m.Error, "pending interaction") {
			cause = causePendingInteraction
		}
	}
	return cause
}

// unresolvedCause is the cause a change carries once it is unresolved.
func unresolvedCause(reason, waiting string) string {
	switch reason {
	case reasonWithdrawn:
		return causeWithdrawn
	case reasonHeld:
		return causeHeld
	case reasonQueuedUnseen:
		return causeQueuedUnseen
	case reasonRetryBound, reasonExhausted:
		if waiting != "" {
			return waiting
		}
	}
	// Includes a change that met the bound without any answer from gc (gc
	// down or restarting the whole time): nothing says it was not delivered.
	return causeUnknown
}

// concludedPending judges a receipt that concluded with the status pending.
// A terminal hold is for an operator. A paste every member took whole, with
// no terminal hold, landed: gc vouches the whole message is in the terminal,
// not that the agent read it. Anything else is in gc's own queue for the
// session, which gc says nothing more about: queue holds it.
func (p *Processor) concludedPending(id string, d wire.Delivery) error {
	if err := p.noticeResult(id, "pending", deliverySessions(d), time.Time{}); err != nil {
		return err
	}
	terminal := d.Terminal
	for _, m := range d.Members {
		terminal = terminal || m.Terminal
	}
	if terminal {
		if noticeWholePaste(d) {
			at := p.opts.Now()
			if err := p.update(func(l *ledger.Ledger) {
				if c := l.Changes[id]; c != nil && c.Status == "pending" {
					c.NoticeDelivered = true
					markUnresolved(l, id, c, reasonHeld, at)
				}
			}); err != nil {
				return err
			}
			return p.noticeResult(id, "delivered", deliverySessions(d), at)
		}
		return p.unresolved(id, reasonHeld)
	}
	if !landedWhole(d) {
		return p.queue(id, d)
	}
	if err := p.noticeResult(id, "delivered", deliverySessions(d), time.Time{}); err != nil {
		return err
	}
	committed := false
	err := p.update(func(l *ledger.Ledger) {
		c := l.Changes[id]
		if c == nil || c.Status != "pending" {
			return
		}
		l.Counters["turns:"+c.Space]++
		l.Counters["unconfirmed:"+c.Space]++
		c.Status, c.Reason, c.Cause = "committed", reasonLanded, ""
		c.NoticeAt = p.opts.Now()
		committed = true
	})
	if err == nil && committed {
		p.opts.Logger.Info("inbound delivery landed unconfirmed", "change", id)
	}
	return err
}

func landedWhole(d wire.Delivery) bool {
	for _, m := range d.Members {
		if m.Terminal {
			return false
		}
	}
	return noticeWholePaste(d)
}

func noticeWholePaste(d wire.Delivery) bool {
	for _, m := range d.Members {
		if !tookWhole(m) {
			return false
		}
	}
	return len(d.Members) > 0
}

func (p *Processor) enter(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case p.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// hand says that a line is in hand: one that arrives, or one on its way to gc.
// Only under gate, whose end is the end of it.
func (p *Processor) hand() {
	p.handed = true
	if p.opts.InHand != nil {
		p.opts.InHand(true)
	}
}

func (p *Processor) leave() {
	if p.handed && p.opts.InHand != nil {
		p.opts.InHand(false)
	}
	p.handed = false
	<-p.gate
}
func (p *Processor) identity() string {
	if p.opts.IdentityUserID != "" {
		return p.opts.IdentityUserID
	}
	return p.opts.Chat.IdentityUserID()
}

// IdentityUserID is the same authenticated identity used by the wake policy.
func (p *Processor) IdentityUserID() string { return p.identity() }

// MentionsIdentity shares the wake policy's annotation check with first reads.
func (p *Processor) MentionsIdentity(m *api.Message) bool { return mentions(m, p.identity()) }

// Copy-on-save keeps a failed write from making an in-memory terminal record
// look durable. Assignment preserves the shared ledger pointer used by the app.
func (p *Processor) update(fn func(*ledger.Ledger)) error {
	p.opts.LedgerMu.Lock()
	defer p.opts.LedgerMu.Unlock()
	l, err := copyLedger(p.opts.Ledger)
	if err != nil {
		return err
	}
	fn(l)
	if err := p.opts.Save(l); err != nil {
		return errors.New("inbound: ledger save failed")
	}
	*p.opts.Ledger = *l
	return nil
}
func (p *Processor) snapshot() (*ledger.Ledger, error) {
	p.opts.LedgerMu.Lock()
	defer p.opts.LedgerMu.Unlock()
	return copyLedger(p.opts.Ledger)
}
func copyLedger(l *ledger.Ledger) (*ledger.Ledger, error) {
	return l.Clone(), nil
}

// ValidateChange lets catch-up quarantine malformed individual acts before
// submitting the valid part of its pass as one batch.
func ValidateChange(l *ledger.Ledger, c puller.Change) error {
	s := l.Spaces[c.Space]
	bounded := !ledger.HistoryBound(s, l.HistoryFloor).IsZero() || s == nil || (s.MessageCursor.IsZero() && s.JoinedAt.IsZero())
	if bounded {
		c = historyTime(c)
	}
	return validate(c)
}

func validate(c puller.Change) error {
	var name, resource string
	switch c.Kind {
	case "message.created", "message.updated", "message.deleted":
		resource = "messages"
		if c.Message != nil {
			name = c.Message.Name
		}
		if c.Kind != "message.deleted" {
			if c.Message == nil || c.Message.Sender == nil || c.Message.Sender.Name == "" {
				return errors.New("inbound: message sender missing")
			}
			if c.Kind == "message.updated" && c.Message.LastUpdateTime == "" {
				return errors.New("inbound: update time missing")
			}
			for _, value := range []string{c.Message.CreateTime, c.Message.LastUpdateTime} {
				if value != "" {
					if _, err := time.Parse(time.RFC3339Nano, value); err != nil {
						return errors.New("inbound: invalid message timestamp")
					}
				}
			}
		}
	case "reaction.created", "reaction.deleted":
		resource = "reactions"
		if c.Reaction != nil {
			name = c.Reaction.Name
		}
	case "membership.created", "membership.updated", "membership.deleted":
		resource = "members"
		if c.Membership != nil {
			name = c.Membership.Name
		}
	default:
		return errors.New("inbound: unsupported change kind")
	}
	parts := strings.Split(name, "/")
	want := 4
	if resource == "reactions" {
		want = 6
	}
	if len(parts) != want || parts[0] != "spaces" || strings.Join(parts[:2], "/") != c.Space {
		return errors.New("inbound: invalid resource name or space")
	}
	if (resource == "reactions" && (parts[2] != "messages" || parts[4] != resource)) || (resource != "reactions" && parts[2] != resource) {
		return errors.New("inbound: invalid resource kind")
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "\\\x00") {
			return errors.New("inbound: invalid resource segment")
		}
	}
	return nil
}

func (p *Processor) change(ctx context.Context, c puller.Change, catchUp bool, observe func()) error {
	if !strings.HasPrefix(c.Kind, "membership.") {
		if handled, err := p.history(ctx, c, catchUp); handled || err != nil {
			return err
		}
	}
	switch {
	case strings.HasPrefix(c.Kind, "membership."):
		m := c.Membership
		if c.Kind == "membership.deleted" || m.Member == nil || m.Member.Name != p.identity() || (m.State != "" && m.State != "JOINED") {
			return nil
		}
		seen := p.opts.Now().UTC()
		joined, source := seen, "adapter_clock"
		if t, err := time.Parse(time.RFC3339Nano, m.CreateTime); err == nil && t.After(time.Unix(0, 0)) {
			joined = t.UTC()
			source = "event_create_time"
		}
		added := false
		var fields []any
		err := p.update(func(l *ledger.Ledger) {
			if l.Spaces[c.Space].Bare() {
				s := l.Spaces[c.Space]
				if s == nil {
					s = &ledger.SpaceState{}
					l.Spaces[c.Space] = s
				}
				if s.Wake == "" {
					s.Wake = string(p.opts.Config.Wake(c.Space))
				}
				s.StartFirstRead(joined, seen, p.opts.Config.JoinReachback(), "event", source)
				fields = s.FirstSeenFields(c.Space)
				added = true
			}
		})
		if err == nil && added {
			p.opts.Logger.Info("gchat space first seen", fields...)
			if p.opts.SpaceJoined != nil {
				p.opts.SpaceJoined(c.Space)
			}
		}
		return err
	case strings.HasPrefix(c.Kind, "reaction."):
		return p.reaction(ctx, c, catchUp)
	default:
		return p.message(ctx, c, catchUp, observe)
	}
}

var errSpaceUnavailable = errors.New("inbound: space type unavailable")

func unavailableSpace(err error) bool {
	// A not-a-member or resource-level 403 is unavailable; a 401 or a scope
	// 403 holds for credential repair.
	kind, _ := chat.Classify(err)
	return errors.Is(err, errSpaceUnavailable) || kind == "not_found" || chat.ResourceDenied(err) || permanentLookupFailure(err)
}

func unavailableParent(err error) bool {
	// A not-a-member or resource-level 403 proves the parent inaccessible; a
	// scope 403 holds for credential repair just like 401.
	kind, _ := chat.Classify(err)
	return kind == "not_found" || chat.ResourceDenied(err) || permanentLookupFailure(err)
}

func permanentLookupFailure(err error) bool {
	kind, _ := chat.Classify(err)
	return kind == "permanent"
}

// lookupError exposes a safe classifier and status, never Google's response body.
func lookupError(lookup string, err error) error {
	kind, _ := chat.Classify(err)
	cause := classifiedLookupError{cause: err}
	if kind == "auth" && !chat.ResourceDenied(err) {
		return fmt.Errorf("inbound: %s lookup failed: %w: %w", lookup, cause, ErrCredentials)
	}
	return fmt.Errorf("inbound: %s lookup failed: %w", lookup, cause)
}

// Keep the original chain available to errors.Is/As without formatting its body.
type classifiedLookupError struct{ cause error }

func (e classifiedLookupError) Error() string { return lookupCause(e.cause) }
func (e classifiedLookupError) Unwrap() error { return e.cause }

func lookupCause(err error) string {
	kind, _ := chat.Classify(err)
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		return fmt.Sprintf("%s (HTTP %d)", kind, apiErr.Code)
	}
	return kind
}

func retainedReason(reason string, err error) string {
	if kind, _ := chat.Classify(err); kind == "permanent" {
		return reason + ": " + lookupCause(err)
	}
	return reason
}

func (p *Processor) space(ctx context.Context, name string, supplied *api.Space) (*ledger.SpaceState, error) {
	return p.resolveSpace(ctx, name, supplied, true)
}

// resolveSpace is space with the ListSpaces fallback optional.
func (p *Processor) resolveSpace(ctx context.Context, name string, supplied *api.Space, lookup bool) (*ledger.SpaceState, error) {
	l, err := p.snapshot()
	if err != nil {
		return nil, err
	}
	s := l.Spaces[name]
	if s == nil {
		s = &ledger.SpaceState{}
	}
	if s.Wake == "" {
		s.Wake = string(p.opts.Config.Wake(name))
	}
	if s.Kind != "" {
		return s, nil
	}
	kind := ""
	if supplied != nil {
		kind = spaceKind(supplied)
	}
	if kind == "" && lookup {
		spaces, err := p.opts.Chat.ListSpaces(ctx)
		if err != nil {
			return nil, err // callers classify it and return only a safe summary
		}
		for _, candidate := range spaces {
			if candidate.Name == name {
				kind = spaceKind(&candidate)
				break
			}
		}
	}
	if kind == "" {
		return nil, errSpaceUnavailable
	}
	s.Kind = kind
	return s, nil
}
func spaceKind(s *api.Space) string {
	if s.SpaceType == "DIRECT_MESSAGE" || s.Type == "DM" {
		return "dm"
	}
	if s.SpaceType == "SPACE" || s.SpaceType == "GROUP_CHAT" || s.Type == "ROOM" {
		return "room"
	}
	return ""
}

func (p *Processor) message(ctx context.Context, c puller.Change, catchUp bool, observe func()) error {
	m := c.Message
	if c.Kind == "message.updated" || c.Kind == "message.deleted" {
		defer p.cleanupMedia(ctx, m.Name)
	}
	id := m.Name
	l, err := p.snapshot()
	if err != nil {
		return err
	}
	if p.back == m.Name {
		// It reads as a message this account sees for the first time.
		dropNotes(l, m.Name)
		if state := l.Messages[m.Name]; state != nil {
			state.Revision = time.Time{}
		}
	}
	previous := l.Messages[m.Name]
	base := l.Changes[m.Name]
	peers := p.opts.Accounts.Peers()
	revision := m.CreateTime
	if m.LastUpdateTime != "" {
		revision = m.LastUpdateTime
	}
	updated, _ := time.Parse(time.RFC3339Nano, revision)
	if c.Kind == "message.deleted" {
		id += "#deleted"
	} else if c.Kind == "message.updated" && base != nil {
		id += "#updated#" + m.LastUpdateTime
		// An update received before creation owns the base ID, including when
		// a redelivery resumes its interrupted or transiently failed POST.
		if base.OriginalKind() == "message.updated" && previous != nil && previous.Revision.Equal(updated) {
			id = m.Name
		}
	}
	// An edit's cleanup checkpoint can be ahead of its turn after a stop.
	// Equal revisions still finish that interrupted turn; older ones cannot
	// roll back attachment ownership or resurrect a removed attachment.
	if checkpoint := l.Media[m.Name]; c.Kind != "message.deleted" && checkpoint != nil && updated.Before(checkpoint.Revision) {
		return nil
	}
	// Catch-up delivers current snapshots as creations. Reconcile saved copies
	// before turn deduplication, including an equal revision already delivered.
	checkpoint := l.Media[m.Name]
	created, _ := time.Parse(time.RFC3339Nano, m.CreateTime)
	editedSnapshot := m.LastUpdateTime != "" && updated.After(created)
	reconcile := c.Kind == "message.created" && (editedSnapshot || (checkpoint != nil && len(checkpoint.Files) != 0))
	if reconcile && (previous == nil || (!previous.Deleted && !updated.Before(previous.Revision))) {
		defer p.cleanupMedia(ctx, m.Name)
		if err := p.editMedia(ctx, m); err != nil {
			return err
		}
	}
	if l.Changes[id] != nil {
		return p.resume(ctx, id)
	}
	if previous != nil && (previous.Deleted || (base != nil && c.Kind != "message.deleted" && (c.Kind == "message.created" || !updated.After(previous.Revision)))) {
		return nil
	}
	if observe != nil && len(peers) == 0 {
		go observe()
	}
	if c.Kind == "message.updated" {
		if err := p.editMedia(ctx, m); err != nil {
			return err
		}
	}
	state := ledger.MessageState{Revision: updated}
	if previous != nil {
		state = *previous
		if updated.After(state.Revision) {
			state.Revision = updated
		}
	}
	if m.Thread != nil {
		state.Thread = m.Thread.Name
	}
	if m.Sender != nil {
		state.Mine = m.Sender.Name == p.identity()
	}
	if c.Kind == "message.deleted" {
		state.Deleted = true
		for changeID, change := range l.Changes {
			if change.Message == m.Name {
				if err := p.opts.NeverSilent.Forget(changeID); err != nil {
					return err
				}
			}
		}
	}
	filled, speakerCtx := p.fillSender(ctx, c, l.IdentityDomainID)
	m = filled.Message
	// The identity's own messages tell which Workspace domain is the
	// organization; a sender in it is a colleague even without an address.
	learnedDomain := ""
	if state.Mine && m.Sender != nil && m.Sender.DomainId != "" && m.Sender.DomainId != l.IdentityDomainID {
		learnedDomain = m.Sender.DomainId
	}
	speaker := p.opts.Principals.Speaker(speakerCtx, m.Sender, l.IdentityDomainID)
	// The message's own name is the item the key holder can verify at the
	// source when the agent acts on it (boxboxbox-google mail --for).
	speaker.Item = provenance.ChatItem(m.Name)
	// Deleting a never-observed message still needs a tombstone, but no turn.
	if c.Kind == "message.deleted" && previous == nil {
		return p.record(c, id, wire.InboundMessage{}, &state, nil, "local", catchUp, learnedDomain)
	}
	// lined: a forwarded revision of this message carried the thread line,
	// which only its first forwarded revision can start (the gate below).
	forwarded, lined := false, false
	for _, change := range l.Changes {
		if change.Message == m.Name && forCity(change) {
			forwarded, lined = true, lined || change.ThreadLine
		}
	}
	local := ""
	cause := ""
	if state.Mine {
		local = "own"
		if c.Kind != "message.deleted" {
			posted, _ := time.Parse(time.RFC3339Nano, m.CreateTime)
			p.opts.Accounts.Wrote(m.Name, state.Thread, posted)
		}
	} else if c.Kind == "message.deleted" && !forwarded {
		local = "local"
	} else if m.Sender != nil && accounts.Ours(peers, m.Sender.Name) {
		local, cause = "local", causeOtherAccount
	}
	s, err := p.space(ctx, c.Space, m.Space)
	if err != nil {
		if unavailableSpace(err) {
			w := p.envelope(id, c.Space, "", m.Sender, state.Thread)
			w.Text = provenance.Render(speaker, renderMentions(m))
			reason := local
			if reason == "" {
				reason = retainedReason("space unavailable", err)
			}
			return p.record(c, id, w, &state, nil, reason, catchUp, learnedDomain)
		}
		return lookupError("space", err)
	}
	// A code-shaped message is handed to root's door before it is framed and
	// handed to the mayor. A message already recorded never comes here again
	// (the resume and recorded-revision returns above), so it knocks once.
	claimLine, claimEvent := "", func(*ledger.Ledger) {}
	code, verdict := p.ownerCode(c, m, s.Kind, local, editedSnapshot)
	if verdict == takeWait {
		return errCarriedAccount
	}
	if verdict == takeKnock || verdict == takeRefuse {
		var event func(*ledger.Ledger)
		if verdict == takeRefuse {
			claimLine = p.refuseTake(m)
		} else {
			claimLine, event = p.knock(ctx, code, m)
		}
		claimEvent = func(l *ledger.Ledger) {
			if event != nil {
				event(l)
			}
			// Never merged with its neighbours: the fixed line stays the last
			// line of this message's own turn, which history leaves out.
			if c := l.Changes[id]; c != nil {
				c.HeldUntil, c.FixedLine = time.Time{}, true
			}
		}
		// The frame asks the one owner function again, after the door's answer.
		speaker = p.opts.Principals.Speaker(speakerCtx, m.Sender, l.IdentityDomainID)
		speaker.Item = provenance.ChatItem(m.Name)
	}
	w := p.envelope(id, c.Space, s.Kind, m.Sender, state.Thread)
	w.Text = renderMentions(m)
	framed, threadReply := false, false
	if c.Kind == "message.deleted" && !state.Mine {
		w.Text = "deleted"
		// Without a cached sender for this deletion, preserve the original actor and frame.
		if base != nil && m == c.Message {
			var original wire.InboundMessage
			if json.Unmarshal([]byte(base.OriginalEvent()), &original) == nil {
				w.Actor = original.Actor
				if line, ok := provenance.FrameOf(original.Text); base.ProvenanceFramed && ok {
					w.Text, framed = line+"\ndeleted", true
				}
			}
		}
	} else if local == "" && s.Kind != "dm" && s.Wake == "mentions" && !mentions(m, p.identity()) {
		// A room set to mentions delivers a person's reply in the identity's
		// thread as it delivers a tag; the turn's last line tells them apart.
		// An untagged edit of a reply that carried the line, already
		// forwarded, carries it too.
		if forwarded {
			threadReply = c.Kind == "message.updated" && lined
		} else if threadReply = p.ownThreadScan(l, m); !threadReply {
			local = "wake_policy"
		}
	}
	leftTo := ""
	whose := accounts.Message{Name: m.Name, Thread: state.Thread, Tagged: tagged(m)}
	// What this account told the city before, it also ends.
	if local == "" && !forwarded && p.back != m.Name {
		if leftTo = p.opts.Accounts.LeavesTo(whose, p.identity(), peers); leftTo != "" {
			local, cause = "local", causeOtherAccount
		}
	}
	if local == "" {
		told, err := p.opts.Accounts.Tell(ctx, whose, p.identity(), peers)
		if err != nil {
			return err
		}
		if !told {
			local, cause = "local", causeOtherAccount
		} else if observe != nil && len(peers) != 0 {
			go observe()
		}
	}
	if local == "" && c.Kind != "message.deleted" {
		w.Text, w.Attachments = NormalizeContent(ctx, p.opts.Chat, p.opts.Config.Endpoints, m, p.mediaStore())
	}
	// Decide the body before Render. Removing an "edited: " prefix after
	// rendering could expose a first body line that forges a provenance frame.
	foldsCreate := p.opts.Config.CoalesceWindow() > 0 && isHeld(base) && base.OriginalKind() == "message.created" && base.CatchUp == catchUp
	if c.Kind == "message.updated" && id != m.Name && !foldsCreate {
		w.Text = "edited: " + w.Text
	}
	if !framed {
		w.Text = provenance.Render(speaker, w.Text)
	}
	if threadReply {
		w.Text += "\n" + ThreadReplyLine
	}
	if claimLine != "" {
		w.Text += "\n" + claimLine
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.opts.NeverSilent.WithHistory(func() error {
		if local == "" && c.Kind == "message.created" && !catchUp && m.Sender != nil && m.Sender.Type == "HUMAN" && (s.Kind == "dm" || mentions(m, p.identity())) {
			if err := p.opts.NeverSilent.Track(neversilent.Message{ID: id, Conversation: c.Space, Thread: state.Thread, Created: p.opts.Now()}); err != nil {
				return err
			}
		}
		return p.recordWith(c, id, w, &state, s, local, catchUp, learnedDomain, func(l *ledger.Ledger) {
			claimEvent(l)
			if p.back == m.Name {
				dropNotes(l, m.Name)
			}
			if c := l.Changes[id]; c != nil {
				c.LeftTo = leftTo
				c.ThreadLine = c.ThreadLine || threadReply
				if cause != "" {
					c.Cause = cause
				}
			}
		})
	}); err != nil {
		return err
	}
	return p.admit(ctx, c, id, catchUp)
}

// forCity reports a message that was, or will be, told to the city.
func forCity(c *ledger.ChangeState) bool {
	return strings.HasPrefix(c.OriginalKind(), "message.") && c.Reason != "local" && c.Reason != "own" && c.Reason != "wake_policy" && c.Reason != "before_history_floor" && !strings.HasPrefix(c.Reason, "space unavailable")
}

// Kept lists the messages since a time that this account wrote or told.
func Kept(l *ledger.Ledger, since time.Time) []string {
	kept := map[string]bool{}
	for name, m := range l.Messages {
		if m.Mine && ownPostTime(l, name, m).After(since) {
			kept[name] = true
		}
	}
	for _, c := range l.Changes {
		if forCity(c) && c.Created.After(since) {
			kept[c.Message] = true
		}
	}
	return slices.Collect(maps.Keys(kept))
}

func (p *Processor) reaction(ctx context.Context, c puller.Change, catchUp bool) error {
	r := c.Reaction
	action := strings.TrimPrefix(c.Kind, "reaction.")
	id := r.Name + "#" + action
	l, err := p.snapshot()
	if err != nil {
		return err
	}
	if l.Changes[id] != nil {
		return p.resume(ctx, id)
	}
	parent := strings.Split(r.Name, "/reactions/")[0]
	filled, speakerCtx := p.fillSender(ctx, c, l.IdentityDomainID)
	r = filled.Reaction
	speaker := p.opts.Principals.Speaker(speakerCtx, r.User, l.IdentityDomainID)
	state := l.Messages[parent]
	if state == nil {
		m, err := p.opts.Chat.GetMessage(ctx, parent)
		if err != nil {
			if unavailableParent(err) {
				w := p.envelope(id, c.Space, "", r.User, "")
				w.Text = provenance.Render(speaker, reactionText(r, action, parent))
				return p.record(c, id, w, nil, nil, retainedReason("parent unavailable", err), catchUp, "")
			}
			return lookupError("reaction parent", err)
		}
		state = &ledger.MessageState{Mine: m.Sender != nil && m.Sender.Name == p.identity()}
		if m.Thread != nil {
			state.Thread = m.Thread.Name
		}
	}
	if state.Mine {
		// The turn's reply line names this post, which can be older than the
		// other account.
		p.opts.Accounts.Wrote(parent, "", time.Time{})
	}
	s, err := p.space(ctx, c.Space, nil)
	if err != nil {
		if unavailableSpace(err) {
			w := p.envelope(id, c.Space, "", r.User, state.Thread)
			w.Text = provenance.Render(speaker, reactionText(r, action, parent))
			reason := "local"
			if state.Mine {
				reason = retainedReason("space unavailable", err)
			}
			return p.record(c, id, w, state, nil, reason, catchUp, "")
		}
		return lookupError("space", err)
	}
	w := p.envelope(id, c.Space, s.Kind, r.User, state.Thread)
	w.Text = provenance.Render(speaker, reactionText(r, action, parent))
	if action == "deleted" && r.User == nil {
		created := l.Changes[r.Name+"#created"]
		if created == nil {
			for _, old := range l.Changes {
				if strings.HasPrefix(old.ID, r.Name+"#history#reaction.created#") && (created == nil || earlier(created, old)) {
					created = old
				}
			}
		}
		if created != nil {
			var original wire.InboundMessage
			if json.Unmarshal([]byte(created.OriginalEvent()), &original) == nil {
				w.Actor = original.Actor
				if created.ProvenanceFramed {
					w.Text = strings.Replace(strings.TrimPrefix(original.Text, "[catch-up]\n"), "reaction created:", "reaction deleted:", 1)
					if created.Cause == "before_history_floor" || created.Cause == "history_time_missing" {
						if frame, ok := provenance.FrameOf(original.Text); ok {
							w.Text = frame + "\n" + reactionText(r, action, parent)
						}
					}
				}
			}
		}
	}
	local := ""
	// The actor, not r.User: Google leaves the user out when a reaction is taken away.
	if !state.Mine || accounts.Ours(p.opts.Accounts.Peers(), w.Actor.ID) {
		local = "local"
	}
	if err := p.record(c, id, w, state, s, local, catchUp, ""); err != nil {
		return err
	}
	return p.admit(ctx, c, id, catchUp)
}

func reactionText(r *api.Reaction, action, parent string) string {
	emoji := "reaction"
	if r.Emoji != nil {
		if r.Emoji.Unicode != "" {
			emoji = r.Emoji.Unicode
		} else if r.Emoji.CustomEmoji != nil {
			emoji = r.Emoji.CustomEmoji.Uid
		}
	}
	return "reaction " + action + ": " + emoji + " on " + parent
}

func (p *Processor) envelope(id, space, kind string, user *api.User, thread string) wire.InboundMessage {
	a := wire.Actor{}
	if user != nil {
		a = wire.Actor{ID: user.Name, DisplayName: user.DisplayName, IsBot: user.Type == "BOT"}
		if a.DisplayName == "" {
			a.DisplayName = a.ID
		}
	}
	return wire.InboundMessage{ProviderMessageID: id, Conversation: wire.Conversation{ScopeID: p.opts.Config.Secrets.CityName, Provider: "gchat", AccountID: p.opts.Config.Identity().Name, ConversationID: space, Kind: kind},
		Actor: a, ReplyToMessageID: thread, ReceivedAt: p.opts.Now().UTC()}
}

// record persists a change and fills an empty space Wake from config. Once
// persisted, later config default changes no longer reach that space; a spaces
// reset must clear or replace its stored Wake to inherit a new default.
func (p *Processor) record(c puller.Change, id string, w wire.InboundMessage, state *ledger.MessageState, space *ledger.SpaceState, local string, catchUp bool, learnedDomain string) error {
	return p.recordWith(c, id, w, state, space, local, catchUp, learnedDomain, func(*ledger.Ledger) {})
}

// recordWith also applies extra in the same save as the change.
func (p *Processor) recordWith(c puller.Change, id string, w wire.InboundMessage, state *ledger.MessageState, space *ledger.SpaceState, local string, catchUp bool, learnedDomain string, extra func(*ledger.Ledger)) error {
	if catchUp {
		w.Text = "[catch-up]\n" + w.Text
	}
	// Own messages are terminal here. No session will need a replayable turn.
	own := local == "own" && c.Message != nil
	var data []byte
	if !own {
		var err error
		data, err = json.Marshal(w)
		if err != nil {
			return errors.New("inbound: encode turn failed")
		}
	}
	name := ""
	if c.Message != nil {
		name = c.Message.Name
	}
	if c.Reaction != nil {
		name = strings.Split(c.Reaction.Name, "/reactions/")[0]
	}
	unavailable := strings.HasPrefix(local, "space unavailable") || strings.HasPrefix(local, "parent unavailable")
	refreshed := false
	err := p.update(func(l *ledger.Ledger) {
		status := "intent"
		if local != "" {
			status = "committed"
		}
		l.Changes[id] = &ledger.ChangeState{ID: id, Space: c.Space, Message: name, Kind: c.Kind, Status: status, Created: p.opts.Now().UTC(), Event: string(data), Reason: local, CatchUp: catchUp}
		l.Changes[id].ProvenanceFramed = !own && w.ProviderMessageID != ""
		if own && catchUp && l.Spaces[c.Space] != nil {
			queue.CommitOwn(l.Spaces[c.Space].Backlog, c)
		}
		p.hold(l, c, id, w)
		extra(l)
		if learnedDomain != "" {
			l.IdentityDomainID = learnedDomain
		}
		if unavailable {
			l.Counters["unavailable:"+c.Space]++
		}
		if state != nil {
			// Outbound can record its send key while a Chat lookup is in flight.
			// That field belongs to outbound; retain its latest value under the
			// shared mutex instead of overwriting it with our earlier snapshot.
			if current := l.Messages[name]; current != nil {
				state.SendKey = current.SendKey
			}
			l.Messages[name] = state
			if c.Kind == "message.deleted" {
				mediaState(l, name).DeletePending = true
			}
		}
		if c.Kind == "message.updated" || c.Kind == "message.deleted" {
			invalidateWithdrawnCopies(l, c.Space)
			for _, owner := range l.Changes {
				if owner.Space == c.Space {
					refreshed = p.refreshMerged(l, owner) == mergedChanged || refreshed
				}
			}
		}
		if space != nil {
			// Preserve cursors/backlog and any concurrent wake-policy update.
			if current := l.Spaces[c.Space]; current != nil {
				current.Kind = space.Kind
				if current.Wake == "" {
					current.Wake = space.Wake
				}
			} else {
				l.Spaces[c.Space] = space
			}
		}
	})
	if err == nil && refreshed {
		var l *ledger.Ledger
		l, err = p.snapshot()
		if err == nil {
			err = ReconcileNeverSilent(l, p.opts.NeverSilent)
		}
	}
	if err == nil && unavailable {
		p.opts.Logger.Warn("inbound change retained", "space", c.Space, "change", id, "message", name, "cause", local)
	}
	if err == nil {
		p.signalWindow()
	}
	return err
}

// resume POSTs a change in intent. The first four POSTs run here, inside the
// gate, with waits of 1, 2 and 4 times RetryDelay. After the fourth, a change
// gc keeps answering "not delivered" stays in intent with NextAttempt set, and
// each call makes at most one POST, none before NextAttempt: Poll drives it,
// and a Pub/Sub redelivery takes the same path. A change never overtakes an
// earlier change of its space that is in intent (heldBack) and ends at
// RetryBound. It neither posts nor ends a change in doubt (unanswered.go).
func (p *Processor) resume(ctx context.Context, id string) error { return p.post(ctx, id, false) }

// post is resume, and with looked also the one POST, or the end, of a change in
// doubt that a look has just allowed.
func (p *Processor) post(ctx context.Context, id string, looked bool) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		l, err := p.snapshot()
		if err != nil {
			return err
		}
		c := l.Changes[id]
		if c == nil || c.Status != "intent" {
			return nil
		}
		if isHeld(c) {
			return nil
		}
		if c.Attempts > 0 && c.Reason != reasonRetry && c.Reason != reasonUnanswered {
			// The adapter stopped before that POST's answer. A later revision
			// cannot tell us whether it landed.
			return p.inDoubt(id)
		}
		if IsUnanswered(c) && !(looked && c.Reason == reasonRetry) {
			return nil
		}
		// The refresh below rewrites the snapshot's record; the save compares
		// the ledger's record with this copy of what the snapshot saw.
		seen := *c
		seen.Members = slices.Clone(c.Members)
		switch p.refreshMerged(l, c) {
		case mergedHeld:
			return nil
		case mergedChanged:
			if err := p.opts.NeverSilent.WithHistory(func() error {
				if err := p.update(func(current *ledger.Ledger) {
					if owner := current.Changes[id]; unchanged(owner, &seen) {
						p.refreshMerged(current, owner)
					}
				}); err != nil {
					return err
				}
				current, err := p.snapshot()
				if err != nil {
					return err
				}
				return ReconcileNeverSilent(current, p.opts.NeverSilent)
			}); err != nil {
				return err
			}
			continue
		}
		if superseded(l, c) {
			return p.unresolved(id, reasonWithdrawn)
		}
		if IsUnanswered(c) && c.Fragment && c.Attempts >= firstPOSTs {
			// Without an answer, outcome did not see the fourth POST.
			return p.unresolved(id, reasonExhausted)
		}
		if c.Reason == reasonRetry && c.Attempts >= firstPOSTs && c.Cause == "" {
			// Written by adapter 0.5.0 between the save that put a fourth "not
			// delivered" back in intent and the save that ended it (gp-dl26,
			// ruling C). This code never writes it: every retry carries a
			// cause. End it as 0.5.0 would have, never POST it again.
			return p.unresolved(id, reasonExhausted)
		}
		now := p.opts.Now()
		if p.ends(c, now) {
			return p.unresolved(id, reasonRetryBound)
		}
		if heldBack(l, c) {
			if c.Cause == causeBehindEarlier {
				return nil
			}
			return p.update(func(l *ledger.Ledger) {
				if current := l.Changes[id]; current != nil && current.Status == "intent" {
					current.Cause = causeBehindEarlier
				}
			})
		}
		later := c.Attempts >= firstPOSTs
		if later && p.waits(c, now) {
			return nil
		}
		if !later && c.Attempts > 0 && c.NextAttempt.IsZero() {
			if err := p.wait(ctx, p.opts.RetryDelay*time.Duration(1<<uint(c.Attempts-1))); err != nil {
				return err
			}
		}
		var w wire.InboundMessage
		if json.Unmarshal([]byte(c.Event), &w) != nil || w.ProviderMessageID != id {
			return p.unresolved(id, "stored turn is malformed")
		}
		// Who is an owner is asked as the turn leaves, not as it was stored:
		// before each POST, a repost's included.
		stored := w
		for repost := false; ; repost = true {
			w.Text = p.framesNow(ctx, l, c, stored)
			if c.RepeatOf != "" || !c.UnansweredAt.IsZero() {
				w.Text = repeatLine(l, c) + w.Text
			}
			if err := ctx.Err(); err != nil {
				if repost {
					return p.inDoubt(id)
				}
				// framesNow can wait on the directory. A first POST cancelled
				// in that wait has recorded and sent nothing, so the turn
				// stays waiting as it was found, for the next pass.
				return err
			}
			attempted, err := p.saveAttempt(id, c.Created, repost)
			if err != nil || !attempted {
				return err
			}
			started := p.opts.Now()
			p.hand()
			r, err := p.opts.GC.Inbound(ctx, w)
			if err == nil {
				p.receiptPost = time.Time{}
				if r.Delivery.ReceiptID != "" {
					p.receiptPost = started
				}
				// gc answers a repeat of a message it has delivered with
				// no_route: a further copy would reach nobody new.
				if (repost || !c.UnansweredAt.IsZero()) && r.Repeat && r.Delivery.Status == "no_route" {
					r.Delivery.Status = "delivered"
				}
				if err := p.outcome(id, r.Delivery); err != nil {
					return err
				}
				break
			}
			var responseErr *gcclient.HTTPError
			answered := errors.As(err, &responseErr)
			if answered {
				p.receiptPost = time.Time{}
			}
			var op *net.OpError
			doubted := repost || !c.UnansweredAt.IsZero()
			if (answered && (responseErr.StatusCode >= 500 || responseErr.StatusCode == 429 || responseErr.StatusCode == 408 || stoppedCity(responseErr))) || (errors.As(err, &op) && op.Op == "dial") {
				if doubted {
					// Nothing came of this POST, and it settles no earlier one.
					if err := p.inDoubt(id); err != nil {
						return err
					}
					return ErrUnavailable
				}
				kind := "other"
				if (answered && (responseErr.StatusCode >= 500 || stoppedCity(responseErr))) || (op != nil && op.Op == "dial") {
					kind = "unreachable"
				}
				if noticeErr := p.noticeResult(id, kind, nil, time.Time{}); noticeErr != nil {
					return noticeErr
				}
				if err := p.update(func(l *ledger.Ledger) {
					if c := l.Changes[id]; c != nil && c.Status == "intent" {
						c.Attempts--
						c.Reason = "retry"
					}
				}); err != nil {
					return err
				}
				return ErrUnavailable
			}
			if answered && responseErr.StatusCode >= 400 && responseErr.StatusCode < 500 {
				// The status and machine-readable code describe a definite rejection.
				// Every 404 except the stopped-city response above is definite.
				// Never log HTTPError itself: it includes the response body.
				reason := fmt.Sprintf("gc rejected the POST: HTTP %d", responseErr.StatusCode)
				if code := reasonCode(responseErr.Code()); code != "" {
					reason += " " + code
				}
				return p.unresolved(id, reason)
			}
			if answered && !doubted && responseErr.StatusCode >= 300 && responseErr.StatusCode < 400 {
				return p.unresolved(id, fmt.Sprintf("gc answered HTTP %d; delivery unknown", responseErr.StatusCode))
			}
			if ctx.Err() == nil && !doubted && p.canRepost(ctx, started) {
				continue
			}
			if err := p.inDoubt(id); err != nil {
				return err
			}
			return ctx.Err()
		}
		if later {
			return nil
		}
	}
}

// ErrUnavailable is a POST or a look that found no gc. The change is kept.
var ErrUnavailable = errors.New("inbound: gc temporarily unavailable; retry POST")

func stoppedCity(err *gcclient.HTTPError) bool {
	return err.StatusCode == 404 && (err.Code() == "city-not-found" ||
		(err.Problem != nil && strings.HasPrefix(err.Problem.Detail, "not_found: city not found or not running")))
}

// saveAttempt makes a crash after either POST ambiguous. Only the same
// active call, holding fresh proof, may immediately cross that boundary again.
// A repost follows a POST without an answer, so its change is in doubt.
func (p *Processor) saveAttempt(id string, life time.Time, repost bool) (bool, error) {
	attempted := false
	err := p.update(func(l *ledger.Ledger) {
		c := l.Changes[id]
		if c == nil || c.Status != "intent" || !c.Created.Equal(life) {
			return
		}
		c.Attempts++
		c.Reason = ""
		c.Posted = p.opts.Now().UTC()
		c.NextAttempt = time.Time{}
		if repost && c.UnansweredAt.IsZero() {
			c.UnansweredAt = c.Posted
		}
		attempted = true
	})
	return attempted, err
}

func (p *Processor) canRepost(ctx context.Context, started time.Time) bool {
	if p.receiptPost.IsZero() {
		return false
	}
	uptime, ok := p.opts.GC.Uptime(ctx)
	if !ok || ctx.Err() != nil {
		return false
	}
	const processMargin = 5 * time.Second
	earliest := p.opts.Now().Add(-uptime).Add(processMargin)
	return !started.Before(earliest) && !p.receiptPost.Before(earliest)
}

// reasonCode admits only short ASCII tokens into durable reasons and logs.
func reasonCode(code string) string {
	for _, c := range code {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return ""
		}
	}
	if len(code) > 64 {
		return code[:64]
	}
	return code
}

// An unsent or explicitly failed old revision must not resurrect content after
// a newer edit or tombstone. Keep it for an operator instead of replaying it.
// Pending receipts still get polled: they describe a POST already in flight.
func superseded(l *ledger.Ledger, c *ledger.ChangeState) bool {
	if c.OriginalKind() != "message.created" && c.OriginalKind() != "message.updated" {
		return false
	}
	state := l.Messages[c.Message]
	if state == nil {
		return false
	}
	if state.Deleted {
		return true
	}
	if checkpoint := l.Media[c.Message]; checkpoint != nil && checkpoint.Revision.After(state.Revision) {
		return true
	}
	if !c.MemberRevision.IsZero() && !state.Revision.After(c.MemberRevision) {
		return false
	}
	if stamp, ok := strings.CutPrefix(c.ID, c.Message+"#updated#"); ok {
		revision, err := time.Parse(time.RFC3339Nano, stamp)
		return err == nil && state.Revision.After(revision)
	}
	for _, other := range l.Changes {
		if other.Message == c.Message && other.OriginalKind() == "message.updated" && other.ID != c.ID && other.MemberOf != c.ID && other.Cause != "before_history_floor" && other.Cause != "history_time_missing" {
			return true
		}
	}
	return false
}

// outcome applies gc's answer. "failed" and "held" are a definite "not
// delivered": nothing reached the terminal, so the change goes back to intent
// and is retried until it lands or a bound ends it, never by count. "partial"
// put a fragment in the terminal and each retry can add another, so it keeps
// the four-POST bound: no POST after the fourth, nor after a fragment answer
// that comes later. So does "held" with a "partial" member: gc ranks held
// above partial when a fan-out has both (gp-dl26, ruling F). The change keeps
// the mark (Fragment), so the bound holds when a later answer is "failed",
// across a restart too (gp-t542).
func (p *Processor) outcome(id string, d wire.Delivery) error {
	status := d.Status
	noticeKind := status
	if status == "held" && !fragment(d) {
		noticeKind = "failed"
	}
	if err := p.noticeResult(id, noticeKind, deliverySessions(d), time.Time{}); err != nil {
		return err
	}
	if status == "pending" && d.ReceiptID == "" {
		return p.unclear(id, "pending delivery has no receipt")
	}
	switch status {
	case "delivered", "no_route", "pending", "failed", "held", "partial":
	default:
		return p.unclear(id, "unrecognized delivery status")
	}
	exhausted := false
	err := p.update(func(l *ledger.Ledger) {
		c := l.Changes[id]
		if !acceptingResult(c) {
			return
		}
		if d.ReceiptID != "" {
			c.ReceiptID = d.ReceiptID
		}
		c.NoticeAt = p.opts.Now()
		switch status {
		case "delivered", "no_route":
			if c.Status != "committed" {
				if status == "no_route" {
					l.Counters["no_route:"+c.Space]++
				} else {
					l.Counters["turns:"+c.Space]++
				}
			}
			c.Status, c.Reason, c.Cause = "committed", status, ""
		case "pending":
			// gc has the message in hand; the cause of an earlier wait is past.
			c.Status, c.Cause = "pending", ""
		case "failed", "held", "partial":
			c.Cause = waitCause(d)
			c.Fragment = c.Fragment || fragment(d)
			if c.Fragment && c.Attempts >= firstPOSTs {
				// One save: an intent record with four POSTs would read as due.
				markUnresolved(l, id, c, reasonExhausted, p.opts.Now())
				exhausted = true
				return
			}
			c.Status, c.Reason = "intent", reasonRetry
			if !c.UnansweredAt.IsZero() {
				// It tells of this copy, not of the one without an answer.
				p.awaitLook(c)
			} else if c.Attempts >= firstPOSTs {
				c.NextAttempt = p.opts.Now().UTC().Add(p.retryWait(c.Attempts))
			}
		}
	})
	if err == nil && exhausted {
		p.opts.Logger.Warn("inbound delivery unresolved", "change", id, "cause", reasonExhausted)
		err = p.noticeStop(id, false)
	}
	if err == nil && status == "no_route" {
		err = p.noticeStop(id, true)
	}
	return err
}

// fragment reports an answer that says part of the message is in a terminal:
// "partial", or "held" with a "partial" member.
func fragment(d wire.Delivery) bool {
	if d.Status == "partial" {
		return true
	}
	if d.Status != "held" {
		return false
	}
	for _, m := range d.Members {
		if m.Status == "partial" {
			return true
		}
	}
	return false
}

// unresolved ends a change for an operator and records its cause.
func (p *Processor) unresolved(id, reason string) error {
	if reason == reasonWithdrawn {
		if err := p.noticeForget(id); err != nil {
			return err
		}
	} else {
		l, err := p.snapshot()
		if err != nil {
			return err
		}
		c := l.Changes[id]
		definite := strings.HasPrefix(reason, "gc rejected the POST:") && c != nil && c.UnansweredAt.IsZero()
		if c != nil && c.Reason == "retry" && !c.Fragment && c.RepeatOf == "" && c.UnansweredAt.IsZero() && (c.Cause == causeNotDelivered || c.Cause == causeDraftDeferred || c.Cause == causePendingInteraction || c.Cause == causeBehindEarlier) {
			definite = true
		}
		if err := p.noticeStop(id, definite); err != nil {
			return err
		}
	}
	recorded := false
	err := p.update(func(l *ledger.Ledger) {
		c := l.Changes[id]
		if !acceptingResult(c) {
			return
		}
		if reason == reasonWithdrawn && (p.opts.Config.CoalesceWindow() > 0 || c.MemberEvent != "" || c.MemberOf != "" || len(c.Members) > 0) {
			retireWithdrawn(l, c, p.opts.Now())
		} else {
			markUnresolved(l, id, c, reason, p.opts.Now())
		}
		recorded = true
	})
	if err == nil && recorded {
		p.opts.Logger.Warn("inbound delivery unresolved", "change", id, "cause", reason)
	}
	return err
}

// A first inventory read can retire a delivery while its request is open.
// The late result must not revive the historical turn or replace its notice.
func acceptingResult(c *ledger.ChangeState) bool {
	return c != nil && (c.Status == "intent" || c.Status == "pending")
}

// markUnresolved runs inside an update; Changes and Unresolved hold the record.
func markUnresolved(l *ledger.Ledger, id string, c *ledger.ChangeState, reason string, at time.Time) {
	c.NoticeAt = at
	c.Status = "unresolved"
	c.Reason = reason
	c.Cause = unresolvedCause(reason, c.Cause)
	c.NextAttempt = time.Time{}
	c.QueuedAt, c.QueuedFor = time.Time{}, nil
	if reason == reasonWithdrawn {
		c.UnansweredAt = time.Time{} // nothing is left to look for
	}
	l.Unresolved[id] = c
}

func deliverySessions(d wire.Delivery) []string {
	var sessions []string
	for _, m := range d.Members {
		if m.SessionID != "" {
			sessions = append(sessions, m.SessionID)
		}
	}
	return sessions
}

func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func mentions(m *api.Message, id string) bool { return slices.Contains(tagged(m), id) }

// tagged is everyone the message tags, as users/ID.
func tagged(m *api.Message) []string {
	var users []string
	for _, a := range m.Annotations {
		if a != nil && a.Type == "USER_MENTION" && a.UserMention != nil && a.UserMention.User != nil {
			users = append(users, a.UserMention.User.Name)
		}
	}
	return users
}

// ownThreadReply reports a person's message in a thread where the identity
// has an earlier message: a room set to mentions delivers it as it delivers
// a tag. It reads the ledger only. Each of the identity's messages is in its
// own thread with its own time: the Chat create time its send recorded,
// else the revision inbound observed. A message with neither time is not
// known to be earlier. Callers pass a validated message, which has a
// sender, and have already set the identity's own messages aside.
func ownThreadReply(l *ledger.Ledger, m *api.Message) bool {
	if m.Sender.Type != "HUMAN" || m.Thread == nil || m.Thread.Name == "" {
		return false
	}
	// A missing create time is zero, and no recorded time is before it.
	at, _ := time.Parse(time.RFC3339Nano, m.CreateTime)
	for name, s := range l.Messages {
		if s.Mine && s.Thread == m.Thread.Name {
			if posted := ownPostTime(l, name, s); !posted.IsZero() && posted.Before(at) {
				return true
			}
		}
	}
	return false
}

// ownPostTime is the Chat create time the identity's send recorded for
// this message, else the revision inbound observed for it.
func ownPostTime(l *ledger.Ledger, name string, s *ledger.MessageState) time.Time {
	if send := l.Sends[s.SendKey]; send != nil {
		for _, part := range send.Parts {
			if part.MessageName == name && !part.SentAt.IsZero() {
				return part.SentAt
			}
		}
	}
	return s.Revision
}

func renderMentions(m *api.Message) string {
	// Annotation describes spans in Message.Text (for example @FooBot), not
	// global substitutions of user-resource tokens. Interpret offsets as UTF-16
	// code units and map only complete rune boundaries back to Go byte offsets.
	// The REST reference does not explicitly state its Unicode indexing unit:
	// https://developers.google.com/workspace/chat/api/reference/rest/v1/spaces.messages#Annotation
	boundaries := make(map[int64]int)
	var units int64
	for offset, r := range m.Text {
		boundaries[units] = offset
		units++
		if r > 0xffff {
			units++
		}
	}
	boundaries[units] = len(m.Text)
	type span struct {
		start, end int
		name       string
	}
	var spans []span
	for _, a := range m.Annotations {
		if a == nil || a.Type != "USER_MENTION" || a.UserMention == nil || a.UserMention.User == nil {
			continue
		}
		if a.StartIndex < 0 || a.StartIndex > units || a.Length <= 0 || a.Length > units-a.StartIndex {
			continue
		}
		start, startOK := boundaries[a.StartIndex]
		end, endOK := boundaries[a.StartIndex+a.Length]
		if !startOK || !endOK {
			continue // never split a surrogate pair
		}
		// Without a display name, keep the literal span (usually @Name).
		name := a.UserMention.User.DisplayName
		if name != "" {
			spans = append(spans, span{start, end, name})
		}
	}
	sort.SliceStable(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var text strings.Builder
	pos := 0
	for _, s := range spans {
		if s.start < pos {
			continue // first valid span wins; duplicates/overlaps cannot corrupt text
		}
		text.WriteString(m.Text[pos:s.start])
		text.WriteString(s.name)
		pos = s.end
	}
	text.WriteString(m.Text[pos:])
	return text.String()
}

// NormalizeContent is shared by inbound turns and on-demand history. Uploaded
// files use the same bounded, symlink-safe download path; failures remain visible
// in the text instead of dropping the attachment or the message.
func NormalizeContent(ctx context.Context, client *chat.Client, endpoints config.Endpoints, m *api.Message, stores ...*MediaStore) (string, []wire.Attachment) {
	w := wire.InboundMessage{Text: renderMentions(m)}
	var store *MediaStore
	if len(stores) > 0 {
		store = stores[0]
	}
	appendAttachments(ctx, client, endpoints, m, &w, store)
	return w.Text, w.Attachments
}

// All normalizer callers share accounting through download completion. A single
// process-wide gate also covers config reloads and aliases of the media root.
var mediaNormalizationGate = make(chan struct{}, 1)

func appendAttachments(ctx context.Context, client *chat.Client, endpoints config.Endpoints, m *api.Message, w *wire.InboundMessage, store *MediaStore) {
	if len(m.Attachment) == 0 {
		return
	}
	used := map[string]bool{}
	// The store has one quota for every file kept, and a message is capped by
	// count as well as by bytes: a sender chooses both. A file that would
	// cross the quota is refused, never at the cost of one already kept — the
	// agent may still be reading it.
	var stored int64
	var usageErr error
	select {
	case mediaNormalizationGate <- struct{}{}:
		defer func() { <-mediaNormalizationGate }()
		stored, usageErr = media.Usage(endpoints.MediaDir)
	case <-ctx.Done():
		usageErr = ctx.Err()
	}
	downloads := 0
	for i, a := range m.Attachment {
		if a == nil {
			continue
		}
		name := a.ContentName
		if name == "" {
			name = fmt.Sprintf("attachment-%d", i+1)
		}
		item := wire.Attachment{ProviderID: a.Name, MIMEType: attachmentMIMEType(a)}
		reason := ""
		switch {
		case a.DriveDataRef != nil && a.DriveDataRef.DriveFileId != "":
			item.URL = "https://drive.google.com/file/d/" + url.PathEscape(a.DriveDataRef.DriveFileId) + "/view"
		case a.AttachmentDataRef != nil && a.AttachmentDataRef.ResourceName != "":
			if reason = store.allowed(m, a.Name); reason != "" {
				break
			}
			if usageErr != nil {
				reason = "media accounting unavailable"
				break
			}
			if endpoints.MediaMaxAttachments > 0 && downloads >= endpoints.MediaMaxAttachments {
				reason = "attachment limit reached"
				break
			}
			if filepath.Base(name) != name || name == "." || name == ".." || strings.ContainsAny(name, "\\\x00") {
				reason = "invalid filename"
				break
			}
			filename := name
			if used[filename] {
				filename = fmt.Sprintf("%d-%s", i+1, name)
			}
			used[filename] = true
			parts := strings.Split(m.Name, "/")
			if len(parts) != 4 || parts[0] != "spaces" || parts[2] != "messages" {
				reason = "invalid message name"
				break
			}
			dir, err := mediaDirectory(endpoints.MediaDir, parts[1], parts[3])
			if err != nil {
				reason = "media directory unavailable"
				break
			}
			dest := filepath.Join(dir, filename)
			// Never trust an unrecorded existing file (it may be an interrupted
			// download). Keep it and choose a fresh exclusive filename instead.
			if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
				dest = filepath.Join(dir, rand.Text()+"-"+filename)
			}
			limit := endpoints.MediaMaxBytes
			quotaBound := false
			if endpoints.MediaMaxTotalBytes > 0 {
				remaining := endpoints.MediaMaxTotalBytes - stored
				if remaining <= 0 {
					reason = "storage quota reached"
					break
				}
				if limit <= 0 || remaining < limit {
					limit = remaining
					quotaBound = true
				}
			}
			var pending bool
			reason, pending = store.reserve(m, a.Name, dest)
			if pending {
				// Keep a prior removal recoverable even if its path is currently
				// vacant. The new copy gets its own exclusive reservation.
				dest = filepath.Join(dir, rand.Text()+"-"+filename)
				reason, _ = store.reserve(m, a.Name, dest)
			}
			if reason != "" {
				break
			}
			written, err := client.DownloadMedia(ctx, a.AttachmentDataRef.ResourceName, dest, limit)
			if err != nil {
				reason = mediaReason(err)
				if quotaBound && strings.Contains(err.Error(), "byte limit") {
					reason = "storage quota reached"
				}
			} else {
				item.URL = (&url.URL{Scheme: "file", Path: dest}).String()
				stored += written
				downloads++
			}
		default:
			reason = "attachment data unavailable"
		}
		line := "[attachment] " + name
		if reason != "" {
			line += " unavailable: " + reason
		} else {
			if a.ContentType != "" {
				line += " (" + a.ContentType + ")"
			}
			line += " " + item.URL
		}
		if w.Text != "" {
			w.Text += "\n"
		}
		w.Text += line
		w.Attachments = append(w.Attachments, item)
	}
}

// attachmentMIMEType never returns an empty value: gc's inbound schema requires
// mime_type on every attachment, and Chat omits contentType for Drive links
// (driveDataRef) and occasionally for uploads. A Drive link whose real type is
// unknown without a Drive API call carries Google's generic Drive file type.
func attachmentMIMEType(a *api.Attachment) string {
	if a.ContentType != "" {
		return a.ContentType
	}
	if a.DriveDataRef != nil && a.DriveDataRef.DriveFileId != "" {
		return "application/vnd.google-apps.file"
	}
	return "application/octet-stream"
}

func mediaReason(err error) string {
	if strings.Contains(err.Error(), "byte limit") {
		return "size limit exceeded"
	}
	kind, _ := chat.Classify(err)
	switch kind {
	case "auth":
		return "access denied"
	case "not_found":
		return "file not found"
	}
	return "download or storage failed"
}

// Walk from the filesystem root using directory handles, refusing symlinks in
// the configured root and every child. Use a canonical path on systems with
// symlinked temporary directories, as required by the puller's media storage.
func mediaDirectory(root string, parts ...string) (string, error) {
	if root == "" {
		return "", errors.New("media root missing")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	abs = filepath.Join(append([]string{abs}, parts...)...)
	volume := filepath.VolumeName(abs) + string(filepath.Separator)
	dir, err := os.OpenRoot(volume)
	if err != nil {
		return "", err
	}
	defer func() { dir.Close() }()
	for _, part := range strings.Split(strings.TrimPrefix(abs, volume), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		if err := dir.Mkdir(part, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		before, err := dir.Lstat(part)
		if err != nil || !before.IsDir() {
			return "", errors.New("media path is not a directory")
		}
		next, err := dir.OpenRoot(part)
		if err != nil {
			return "", err
		}
		after, err := next.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			next.Close()
			return "", errors.New("media directory changed")
		}
		dir.Close()
		dir = next
	}
	return abs, nil
}
