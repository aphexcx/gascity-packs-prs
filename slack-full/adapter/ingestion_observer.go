package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const ingestionWindow = 3 * time.Minute

// A line gc queued for its session's next safe boundary (pending, nothing
// landed; gp-ffcs) arrives when that session next takes a turn, often well
// after 3 minutes: 31 such Slack lines of 12/12-12/18 arrived 10 s to 23 min
// after their POST, 12 of them later than 3 minutes. Give them the inbound
// hold's own 30-minute bound before the unseen alarm.
const ingestionQueuedWindow = 30 * time.Minute

// ingestionWindowFor is the observation window for one per-session row.
func ingestionWindowFor(r inboundJournalRecord) time.Duration {
	if len(r.TargetSessions) > 0 && slices.Contains(r.QueuedSessions, r.TargetSessions[0]) {
		return ingestionQueuedWindow
	}
	return ingestionWindow
}

// The measured consolidator tool call lasts 60-90 minutes. Allow two hours
// from handoff for rendered input to appear, while still alerting at 3 minutes.
const ingestionLateWindow = 2 * time.Hour
const ingestionPollInterval = 5 * time.Second
const ingestionReadLimit = 32 << 20

// A crashed process cannot write the follow-up's terminal disposition. Keep
// initial timing through the bounded recovery ladder plus a grace window,
// without allowing an orphan acceptance to pin journal retention forever.
const ingestionPendingTimingLimit = (receiptFollowUpReposts+1)*receiptFollowUpDeadline + ingestionWindow

// These are session-side facts, not a transport receipt or model claim.
// No transcript text is persisted in the journal.
type ingestionEvidence struct {
	SessionID string              `json:"session_id"`
	EntryID   string              `json:"entry_id"`
	Timestamp time.Time           `json:"timestamp"`
	Kind      string              `json:"kind"`
	MessageTS string              `json:"message_ts,omitempty"`
	ThreadTS  string              `json:"thread_ts,omitempty"`
	Members   []ingestionEvidence `json:"members,omitempty"`
}

type ingestionObserver struct {
	cfg             config
	now             func() time.Time
	fetch           func(context.Context, string) ([]json.RawMessage, error)
	notify          func(context.Context, []inboundJournalRecord) error
	resolved        map[string]string
	conversations   map[string]string // which one each session is in, in this pass
	preparedBatches []ingestionAlertBatch
	replayed        map[string]bool // lines that a session was proven to have by the ledger's direct replay
	lost            map[string]lostLineState
	textLook        time.Time // the minute of the last look for the texts of answered lines
	tellAgainAt     time.Time // after a mail of tellLastWord that failed
}

func ingestionDigest(text string) string {
	d := sha256.Sum256([]byte(text))
	return hex.EncodeToString(d[:])
}

// Mirrors gc's promptsafe.SanitizeForSystemReminder for the extmsg envelope: the
// control characters go, then a reminder tag is cut together with every byte
// inside it that does not show. A future incompatible renderer fails closed as
// unseen, never as ingested.
func ingestionSanitize(text string) string {
	text = withoutControls(text)
	if !strings.Contains(text, "<") {
		return text
	}
	// One pass: when the text so far ends in a tag, it is cut back to the tag's
	// first byte, so a tag that forms when an inner copy goes is found as well.
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		out = append(out, text[i])
		if text[i] != '>' {
			continue
		}
		for _, tag := range [...]string{"</system-reminder>", "<system-reminder>"} {
			if start := tagAtEnd(out, tag); start >= 0 {
				out = out[:start]
				break
			}
		}
	}
	return string(out)
}

// tagAtEnd returns where tag starts when text ends in it, or -1.
func tagAtEnd(text []byte, tag string) int {
	left := len(tag)
	for i := len(text) - 1; i >= 0; i-- {
		if !showsInText(text[i]) {
			continue
		}
		left--
		if text[i] != tag[left] {
			return -1
		}
		if left == 0 {
			return i
		}
	}
	return -1
}

// withoutControls takes out the control characters that gc takes out of a text
// before a session sees it: all but tab, LF and CR.
func withoutControls(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r' {
			return -1
		}
		return r
	}, text)
}

func ingestionObserverDisabled() bool {
	return os.Getenv("SLACK_INGESTION_OBSERVER_DISABLED") == "1"
}

func startIngestionObserver(cfg config) func() {
	if cfg.inboundJournal == nil || ingestionObserverDisabled() {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	o := &ingestionObserver{cfg: cfg, now: time.Now}
	o.fetch, o.notify = o.fetchTranscript, o.mailUnseen
	go func() {
		defer close(done)
		ticker := time.NewTicker(ingestionPollInterval)
		defer ticker.Stop()
		for {
			if err := o.step(ctx); err != nil && ctx.Err() == nil {
				log.Printf("ingestion observer: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

func ingestionKey(r inboundJournalRecord, session string) string {
	return strings.Join([]string{r.ReceiptID, r.Channel, r.MessageTS, r.PayloadSHA256, session}, "\x00")
}

// Reconstruct from the durable journal every pass: adapter restarts cannot
// forget a delivered receipt or send another successful alert. Scan all
// retained days; bounded reads fail loudly rather than silently skipping rows.
func (o *ingestionObserver) pending() (map[string]inboundJournalRecord, error) {
	j := o.cfg.inboundJournal
	j.mu.Lock()
	defer j.mu.Unlock()
	now := time.Now()
	if o.now != nil {
		now = o.now()
	}
	rows, _, _, err := j.ingestionStateLocked(now)
	o.preparedBatches = nil
	for _, batch := range j.preparedBatches {
		o.preparedBatches = append(o.preparedBatches, batch)
	}
	sort.Slice(o.preparedBatches, func(i, k int) bool {
		a, b := o.preparedBatches[i], o.preparedBatches[k]
		if a.Created.Equal(b.Created) {
			return a.ID < b.ID
		}
		return a.Created.Before(b.Created)
	})
	o.replayed = make(map[string]bool)
	for key, row := range rows {
		if row.Status == "ingested" && row.ledgerReplay() {
			o.noteReplay(row)
		}
		needsCompletion := row.Status == "delivered_unseen" && row.Alerted && row.Phase != "ingestion_alert"
		if ingestionSettled(row, now) && !needsCompletion {
			delete(rows, key)
		}
	}
	return rows, err
}

// ledgerReplay reports the row of a copy that the ledger of acknowledged delivery
// sent to its target alone. A reaction or a reply that proves it replaces its kind.
func (r inboundJournalRecord) ledgerReplay() bool {
	return r.ProofKind == "session" && r.IncarnationKey != ""
}

// noteReplay remembers a proven replay under each name of its session.
func (o *ingestionObserver) noteReplay(r inboundJournalRecord) {
	for _, session := range []string{r.TargetSessions[0], r.CanonicalSessionID} {
		if session != "" {
			o.replayed[originKey(r.Channel, r.MessageTS)+"|"+session] = true
		}
	}
}

// replayProof is the proof of the copies before a replay that the session was
// proven to have.
func (o *ingestionObserver) replayProof(r inboundJournalRecord) *ingestionEvidence {
	for _, session := range []string{r.TargetSessions[0], r.CanonicalSessionID} {
		if session != "" && o.replayed[originKey(r.Channel, r.MessageTS)+"|"+session] {
			return &ingestionEvidence{SessionID: session, Timestamp: o.now(), Kind: "replay", MessageTS: r.MessageTS}
		}
	}
	return nil
}

type queuedProofIndex map[string]map[string]bool // receipt ID -> proven sessions

// queuedProven reads, from the journal alone, which sessions the observer
// proved for each receipt. The hold loop uses it when it cannot rely on the
// observer's report: right after a hand-off, and at its backstop (gp-oq5a).
func (j *inboundJournal) queuedProven() (queuedProofIndex, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	rows, _, _, err := j.ingestionStateLocked(time.Time{})
	if err != nil {
		return nil, err
	}
	proven := queuedProofIndex{}
	for _, r := range rows {
		if r.Evidence != nil && r.Evidence.Kind == "replay" {
			continue // of one line, and the receipt can be that of several
		}
		if r.ReceiptID != "" && r.Status == "ingested" && len(r.TargetSessions) > 0 {
			if proven[r.ReceiptID] == nil {
				proven[r.ReceiptID] = map[string]bool{}
			}
			proven[r.ReceiptID][r.TargetSessions[0]] = true
		}
	}
	return proven, nil
}

// laneOnReceipt marks a line that the mention-only lane looks for itself and
// that a receipt brings back to the lane after a restart. Any other line of such
// a lane is marked with the run of the adapter the lane belongs to.
const laneOnReceipt = "receipt"

// laneWatches reports a line whose lane looks for it and tells about it: one
// unread line gives one mail (gp-stu6i).
func (r inboundJournalRecord) laneWatches() bool {
	return r.Lane == laneOnReceipt || r.Lane == adapterRun
}

func ingestionSettled(r inboundJournalRecord, now time.Time) bool {
	if r.laneWatches() && !r.DeliveredAt.IsZero() && !now.Before(r.DeliveredAt.Add(ingestionLateWindow)) {
		return true
	}
	if r.Status == "ingested" && r.TextUnseen != "" && now.Before(r.DeliveredAt.Add(ingestionLateWindow)) {
		return false // answered, and its text can still come (answeredText)
	}
	// Batch completion proves mail acceptance, but retention must preserve
	// the source until its individual completion row is durable as well.
	return r.Status == "ingested" || (r.Status == "delivered_unseen" && r.Alerted && r.Phase == "ingestion_alert" && !r.owesLastWord() && !now.Before(r.DeliveredAt.Add(ingestionLateWindow)))
}

// sentSecondCopy reports a row that says that a second copy of a line went to a session
// since then. The row is written after the post.
func (j *inboundJournal) sentSecondCopy(r inboundJournalRecord, session string, since time.Time) bool {
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	at, ok := j.secondCopies[ingestionKey(r, session)]
	return ok && !at.Before(since)
}

type ingestionRecordDays struct {
	selected string // segment containing the selected member verdict
	latest   string // newest segment containing any row for this member
}

// Shared with retention pruning. The caller holds j.mu so pending evidence
// cannot be removed between reconstruction and the pruning decision. Keep
// settled rows too: newer transport rows must not outlive their verdicts.
// receiptStart protects held receipts independently of member observation.
func (j *inboundJournal) ingestionStateLocked(pruningAt time.Time) (map[string]inboundJournalRecord, map[string]ingestionRecordDays, time.Time, error) {
	if ingestionObserverDisabled() {
		// With no observer to settle handoffs, use ordinary journal retention.
		// Do not let unresolved rows pin disabled-mode history indefinitely.
		return nil, nil, time.Time{}, nil
	}
	paths, err := filepath.Glob(filepath.Join(j.dir, "*.jsonl"))
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	sort.Strings(paths)
	j.sessionActs = make(map[string]ingestionSessionAct)
	j.sessionActsOverflow = false
	j.busyReacted = make(map[string]bool)
	j.preparedBatches = make(map[string]ingestionAlertBatch)
	j.coverageDays = make(map[string]string)
	j.secondCopies = make(map[string]time.Time)
	batchDays := make(map[string]string)
	attemptBefore := make(map[string]bool)
	rows := make(map[string]inboundJournalRecord)
	days := make(map[string]ingestionRecordDays)
	alerted := make(map[string]bool)
	coverage := make(map[string][]ingestionAlertCoverage)
	rememberCoverage := func(members []ingestionAlertCoverage, batchID, sourceDay string) {
		for _, c := range members {
			if c.BatchID == "" {
				c.BatchID = batchID
			}
			key := ingestionCoverageKey(c)
			if sourceDay > j.coverageDays[key] {
				j.coverageDays[key] = sourceDay
			}
			coverage[c.Receipt] = mergeIngestionCoverage(coverage[c.Receipt], []ingestionAlertCoverage{c})
		}
	}
	started := make(map[string]time.Time)
	began := make(map[string]time.Time) // the post's request
	held := make(map[string]bool)
	concluded := make(map[string]bool)
	queued := make(map[string][]string) // by line, the sessions that gc's answers to the post queued it for
	retired := make(map[string]bool)    // provisional queued rows a conclusion ended
	skipped := 0
	defer func() {
		if skipped > 0 {
			log.Printf("ingestion observer: skipped %d malformed journal line(s)", skipped)
		}
	}()
	remaining := int64(64 << 20)
	for _, path := range paths {
		day := strings.SplitN(filepath.Base(path), ".", 2)[0]
		info, err := os.Stat(path)
		if err != nil {
			return nil, nil, time.Time{}, err
		}
		remaining -= info.Size()
		if remaining < 0 {
			return nil, nil, time.Time{}, fmt.Errorf("journal exceeds 64 MiB observation budget")
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, time.Time{}, err
		}
		s := bufio.NewScanner(f)
		s.Buffer(make([]byte, 4096), 1<<20)
		for s.Scan() {
			var r inboundJournalRecord
			if err := json.Unmarshal(s.Bytes(), &r); err != nil {
				skipped++
				continue
			}
			if r.SessionAct != nil {
				j.cacheSessionActLocked(*r.SessionAct)
				continue
			}
			j.noteChannelSessionsLocked(r)
			if r.AlertBatch != nil {
				batch := *r.AlertBatch
				if r.Phase == "ingestion_batch" {
					batch.attempted = batch.Version < ingestionAlertAttemptVersion
					j.preparedBatches[batch.ID] = batch
					batchDays[batch.ID] = day
				} else if (r.Phase == "ingestion_batch_attempt" || r.Phase == "ingestion_batch_refused") && batch.Version >= ingestionAlertStateVersion {
					if saved, ok := j.preparedBatches[batch.ID]; ok {
						saved.possible = nil
						for _, index := range batch.Prior {
							if index < 0 || index >= len(saved.Coverage) {
								f.Close()
								return nil, nil, time.Time{}, fmt.Errorf("invalid ingestion attempt coverage reference")
							}
							saved.possible = append(saved.possible, saved.Coverage[index])
						}
						saved.refused = r.Phase == "ingestion_batch_refused"
						if !saved.refused {
							saved.possible = mergeIngestionCoverage(saved.possible, batch.Coverage)
						}
						saved.attempted = batch.PriorAll || len(saved.possible) > 0
						saved.attempt = &ingestionAttemptState{ID: batch.ID, Coverage: batch.Coverage,
							Refused: saved.refused, Refusals: batch.Refusals, RetryAt: batch.RetryAt}
						j.preparedBatches[batch.ID] = saved
					}
				} else if r.Phase == "ingestion_batch_attempt" {
					if saved, ok := j.preparedBatches[batch.ID]; ok {
						attemptBefore[batch.ID] = saved.attempted
						saved.attempted = true
						j.preparedBatches[batch.ID] = saved
					}
				} else if r.Phase == "ingestion_batch_refused" {
					if saved, ok := j.preparedBatches[batch.ID]; ok {
						// Refusing this retry cannot disprove an older attempt.
						saved.attempted = attemptBefore[batch.ID]
						j.preparedBatches[batch.ID] = saved
						delete(attemptBefore, batch.ID)
					}
				} else if r.Phase == "ingestion_batch_done" {
					sourceDay := day
					if batch.All {
						batch.Members = j.preparedBatches[batch.ID].Members
						batch.Coverage = j.preparedBatches[batch.ID].Coverage
						// All references the plan's bytes. A surviving completion
						// cannot replace an expiring plan as a coverage source.
						sourceDay = batchDays[batch.ID]
					}
					delete(j.preparedBatches, batch.ID)
					delete(batchDays, batch.ID)
					delete(attemptBefore, batch.ID)
					if batch.Sent || batch.Unconfirmed {
						if batch.Version >= ingestionAlertCoverageVersion {
							rememberCoverage(batch.Coverage, batch.ID, sourceDay)
						} else {
							for _, member := range batch.Members {
								alerted[member] = true
							}
						}
					}
				}
				continue
			}
			if r.Phase == "ingestion_coverage" {
				rememberCoverage(r.AlertCoverage, "", day)
				continue
			}
			// Old rows lack a complete payload fingerprint. Do not fabricate
			// acknowledgements or flood the mailbox on the first upgrade.
			if r.PayloadSHA256 == "" || r.TS.IsZero() {
				continue
			}
			if r.Phase == "sent_again" || r.Phase == "handoff_redeliver" {
				first := r
				first.ReceiptID = r.OriginalReceiptID
				j.secondCopies[ingestionKey(first, r.CanonicalSessionID)] = r.TS
			}
			identity := ingestionKey(r, "")
			start := earlierIngestionTime(r.StartedAt, earlierIngestionTime(r.DeliveredAt, r.TS))
			started[identity] = earlierIngestionTime(started[identity], start)
			began[identity] = earlierIngestionTime(began[identity], r.PostBeganAt)
			if r.Phase == "accepted" && r.ReceiptID != "" && receiptStatusPending(r.Status) {
				held[identity] = true
			}
			if r.Phase == "accepted" {
				queued[identity] = append(queued[identity], r.QueuedSessions...)
			}
			if r.Phase == "concluded" || r.Phase == receiptFollowUpEnded || receiptStatusPositive(r.Status) {
				concluded[identity] = true
			}
			if r.Phase == "concluded" || r.Phase == receiptFollowUpEnded {
				// A conclusion that shows a session neither handed off nor
				// queued says the line did not land there, and the hold loop
				// owns it again. Retire that session's provisional queued
				// observation, so it raises no unseen alarm of its own
				// (gp-ffcs gate r1 MINOR 4; gp-oq5a). A proof still counts.
				// The same holds for a queued session that a conclusion with a
				// name in every row leaves out: gc's quick answer had the id of
				// a session that was replaced since (gp-b0mbb).
				sessions := r.TargetSessions
				if r.AllNamed {
					sessions = slices.Concat(sessions, queued[identity])
				}
				for _, session := range sessions {
					key := ingestionKey(r, session)
					if slices.Contains(r.HandoffSessions, session) {
						delete(retired, key)
						continue
					}
					if old, ok := rows[key]; ok && slices.Contains(old.QueuedSessions, session) && old.Status != "ingested" && old.Status != "delivered_unseen" {
						delete(rows, key)
						delete(days, key)
						retired[key] = true
					}
				}
			}
			if r.Status != "delivered" && r.Status != "ingested" && r.Status != "delivered_unseen" && len(r.HandoffSessions) == 0 {
				continue
			}
			rememberCoverage(r.AlertCoverage, r.AlertBatchID, day)
			if r.Alerted && r.AlertVersion < ingestionAlertCoverageVersion {
				alerted[ingestionKey(r, "")] = true
			}
			targets := r.TargetSessions
			if r.HandoffSessions != nil {
				targets = r.HandoffSessions
			}
			for _, session := range targets {
				if session == "" {
					continue
				}
				key := ingestionKey(r, session)
				if retired[key] && r.Status != "ingested" {
					continue // An observer row written before it read the conclusion.
				}
				recordDays := ingestionRecordDays{selected: day, latest: day}
				copy := r
				copy.TargetSessions = []string{session}
				if len(r.HandoffSessions) > 0 {
					copy.HandoffSessions = []string{session}
				}
				// Each row names only its own session as queued: a queued
				// fan-out would otherwise repeat its whole list on every row
				// appended for every session.
				copy.QueuedSessions = nil
				if slices.Contains(r.QueuedSessions, session) {
					copy.QueuedSessions = []string{session}
				}
				if copy.DeliveredAt.IsZero() {
					copy.DeliveredAt = copy.TS
				}
				if old, ok := rows[key]; ok {
					// Transport polls cannot undo a session-side verdict or
					// restart a handoff's original observation deadline.
					handoff := earlierIngestionTime(old.DeliveredAt, copy.DeliveredAt)
					typed := old.TypedAt
					if r.Phase == "concluded" && len(old.QueuedSessions) > 0 && len(copy.QueuedSessions) == 0 {
						typed = r.TS
					}
					canonical := old.CanonicalSessionID
					conversation := cmp.Or(copy.Conversation, old.Conversation)
					completion := copy.Status == "delivered_unseen" && copy.Alerted && copy.Phase == "ingestion_alert"
					seen := old.TextUnseen != "" && copy.Status == "ingested" && copy.TextUnseen == ""
					if (old.Status == "ingested" && !seen) ||
						(old.Status == "delivered_unseen" && copy.Status != "ingested" && !completion) ||
						(copy.Status != "ingested" && copy.Status != "delivered_unseen" && old.TS.After(copy.TS)) {
						copy = old
						recordDays.selected = days[key].selected
					}
					copy.DeliveredAt, copy.Conversation, copy.TypedAt = handoff, conversation, typed
					if canonical != "" {
						copy.CanonicalSessionID = canonical
					}
				}
				rows[key] = copy
				days[key] = recordDays
			}
		}
		err = s.Err()
		f.Close()
		if err != nil {
			return nil, nil, time.Time{}, err
		}
	}
	for id, batch := range j.preparedBatches {
		if batch.attempt == nil && batch.attempted {
			// v1/v2 plans and v3 markers cannot identify a narrower attempt.
			batch.possible = batch.Coverage
			j.preparedBatches[id] = batch
		}
	}
	if err := j.recoverAlertAttemptsLocked(&remaining); err != nil {
		return nil, nil, time.Time{}, err
	}
	for key, r := range rows {
		r.StartedAt, r.PostBeganAt = started[ingestionKey(r, "")], began[ingestionKey(r, "")]
		r.AlertCoverage = mergeIngestionCoverage(r.AlertCoverage, coverage[ingestionKey(r, "")])
		if len(r.AlertCoverage) > 0 {
			r.AlertVersion = ingestionAlertCoverageVersion
			if ingestionAllMessagesAlerted(r) {
				r.Alerted = true
			}
		}
		if alerted[ingestionKey(r, "")] {
			r.Alerted = true
			// Keep the legacy receipt-wide meaning when retention carries
			// this verdict beyond the original unversioned completion row.
			r.AlertVersion = 0
		}
		rows[key] = r
	}
	var receiptStart time.Time
	for identity := range held {
		if !concluded[identity] && (pruningAt.IsZero() || pruningAt.Before(started[identity].Add(ingestionPendingTimingLimit))) {
			receiptStart = earlierIngestionTime(receiptStart, started[identity])
		}
	}
	// Proof can settle the last observation before the batch completion is
	// appended. Its plan and attempt state must survive that intervening prune.
	for id := range j.preparedBatches {
		day, err := time.Parse("20060102", batchDays[id])
		if err == nil {
			receiptStart = earlierIngestionTime(receiptStart, day)
		}
	}
	return rows, days, receiptStart, nil
}

func earlierIngestionTime(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

func (o *ingestionObserver) step(ctx context.Context) error {
	rows, err := o.pending()
	if err != nil {
		return err
	}
	// One bounded request per target per pass, not one per Slack message.
	cache := make(map[string][]json.RawMessage)
	fetchErr := make(map[string]error)
	// Resolution results describe this pass only. Each delivery's durable
	// CanonicalSessionID remains pinned, but a new delivery may use a name
	// reassigned to a different session since the previous pass.
	o.resolved = make(map[string]string)
	o.conversations = make(map[string]string)
	batches := make(map[string][]inboundJournalRecord)
	keys := make([]string, 0, len(rows))
	for key := range rows {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	// Replays first: the proof of one counts in this pass for the copy before it.
	sort.SliceStable(keys, func(i, j int) bool { return rows[keys[i]].ledgerReplay() && !rows[keys[j]].ledgerReplay() })
	maps.DeleteFunc(o.lost, func(key string, _ lostLineState) bool { _, open := rows[key]; return !open })
	minute := o.now().Truncate(answeredTextLook)
	lookForTexts := !minute.Equal(o.textLook)
	o.textLook = minute
	var failures []error
	var givenUp []inboundJournalRecord // of the lines that were mailed as held
	for _, key := range keys {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r := rows[key]
		answered := r.Status == "ingested" // and only its text is still looked for
		if answered && !lookForTexts {
			continue
		}
		if r.Alerted && r.Status == "delivered_unseen" && r.Phase != "ingestion_alert" {
			// A durable batch completion may outlive a crash during its
			// per-member appends. Restore those rows without another mail,
			// including after the normal late-proof horizon has expired.
			r.Phase, r.LastWordTold = "ingestion_alert", lastWord(r.Reason) && r.mailNamedSession()
			if err := o.cfg.inboundJournal.append(r); err != nil {
				return err
			}
			if ingestionSettled(r, o.now()) {
				continue
			}
		}
		session := r.TargetSessions[0]
		if r.CanonicalSessionID != "" {
			session = r.CanonicalSessionID
		}
		messages, ok := cache[session]
		if !ok {
			requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			messages, err = o.fetch(requestCtx, session)
			cancel()
			if err != nil {
				log.Printf("ingestion observer: session=%s transcript unavailable: %v", sanitizeReceiptLogValue(session, 100), err)
			}
			cache[session] = messages
			fetchErr[session] = err
		}
		present := ""
		if fetchErr[session] == nil {
			present = o.conversation(session, messages)
		}
		if answered {
			if fetchErr[session] == nil {
				if err := o.answeredText(r, messages, present); err != nil {
					return err
				}
			}
			continue
		}
		if canonical := o.resolved[session]; canonical != "" && r.CanonicalSessionID == "" {
			r.CanonicalSessionID, r.Phase = canonical, "ingestion_target"
			r.Conversation = cmp.Or(r.Conversation, present)
			if err := o.cfg.inboundJournal.append(r); err != nil {
				return err
			}
		}
		proof := ingestionTranscriptProof(messages, r)
		if proof == nil {
			proof = o.cfg.inboundRecovery.carryProof(messages, r)
		}
		if proof != nil && o.cfg.ackedDelivery != nil {
			o.cfg.ackedDelivery.AckFromTranscript(ctx, r.Channel, r.MessageTS, session, proof)
		}
		var missing []injectionWindow
		if proof == nil {
			proof, missing, err = o.cfg.inboundJournal.sessionActProof(r)
			if err != nil {
				return err
			}
		}
		if proof == nil {
			// The proof of the ledger's replay is good for the copy before it. The
			// ledger's acknowledgement is not: a line queued in a conversation that
			// ends is enough for it, and the next conversation still needs the line.
			proof = o.replayProof(r)
		}
		if proof == nil && present != "" && present != r.Conversation {
			// Another conversation has begun since the last look. The one on
			// record may have answered the line meanwhile. It is asked once: after
			// a no the line is for the present one.
			if proof = o.endedProof(r, r.Conversation); proof == nil {
				if r.Conversation = present; r.Phase != "ingestion_alert" {
					r.Phase = "ingestion_target"
				}
				if err := o.cfg.inboundJournal.append(r); err != nil {
					return err
				}
			}
		}
		if proof != nil {
			if r.ledgerReplay() {
				o.noteReplay(r)
			}
			if proof.Kind == "replay" {
				// Before the append: the hold loop does not read this proof back
				// from the journal. It has none of the lines that rode along.
				o.cfg.inboundRecovery.queuedVerdict(r.ReceiptID, originKey(r.Channel, r.MessageTS), r.TargetSessions[0], true)
			}
			if err := o.markIngested(r, proof); err != nil {
				return err
			}
			// After the append: a report a crash loses is read back from
			// the journal by the hold loop. The row's whole proof covers
			// every message its envelope carried.
			held, _, _ := o.cfg.inboundRecovery.queuedHeld(r.ReceiptID)
			for message := range held {
				if proof.Kind != "replay" {
					o.cfg.inboundRecovery.queuedVerdict(r.ReceiptID, message, r.TargetSessions[0], true)
				}
			}
			o.cfg.inboundRecovery.forgetHandoffCarry(r)
			continue
		}
		why, out := whyNoTranscript, false
		if fetchErr[session] == nil {
			r.UnseenWindows = missing
			why, out = o.maybeCarryAcrossHandoff(ctx, r, session, messages)
		} else if r.tooOld(o.now()) {
			why = whyTooOld
		}
		if out || r.laneWatches() || o.now().Before(r.handedOff().Add(ingestionWindowFor(r))) {
			continue
		}
		before := r.Reason
		if r.Reason = cmp.Or(why, before); why == whyTooOld && lastWord(before) {
			r.Reason = before // it says more
		}
		if r.Alerted && r.Status == "delivered_unseen" {
			// Keep looking for late proof without another alert but the one that
			// the line is given up, and without another row unless something else
			// holds the line now.
			if r.Reason != before {
				if err := o.cfg.inboundJournal.append(r); err != nil {
					return err
				}
			}
			if lastWord(r.Reason) && r.owesLastWord() {
				givenUp = append(givenUp, r)
			}
			continue
		}
		if held, window, ended := o.cfg.inboundRecovery.queuedHeld(r.ReceiptID); len(held) > 0 {
			// One alarm per line. Wait for a queued sibling only when
			// the receipt actually includes one.
			if o.now().Before(r.DeliveredAt.Add(window)) || o.now().Before(ended.Add(window)) {
				continue
			}
			// Delivered copies keep their usual unseen mail unless
			// recovery already retired the line with a loss alarm.
			covered, all := o.reportQueued(r, held, missing)
			r.AlertVersion = ingestionAlertCoverageVersion
			r.AlertCoverage = mergeIngestionCoverage(r.AlertCoverage, covered)
			if all {
				r.Status, r.Phase, r.Alerted = "delivered_unseen", "ingestion_alert", true
				r.LastWordTold = true // the hold loop's mail says that the line is lost
				if err := o.cfg.inboundJournal.append(r); err != nil {
					return err
				}
				continue
			}
		}
		if r.Status != "delivered_unseen" {
			r.Status, r.Phase = "delivered_unseen", "ingestion"
			if err := o.cfg.inboundJournal.append(r); err != nil {
				return err
			}
		}
		if !r.Alerted {
			batches[r.Channel] = append(batches[r.Channel], r)
		}
	}
	if err := o.tellLastWord(ctx, givenUp); err != nil {
		failures = append(failures, err)
	}
	channels := make([]string, 0, len(batches))
	for _, batch := range o.preparedBatches {
		if _, exists := batches[batch.Channel]; !exists {
			batches[batch.Channel] = nil
		}
	}
	for channel := range batches {
		channels = append(channels, channel)
	}
	sort.Strings(channels)
	for _, channel := range channels {
		var unseen []inboundJournalRecord
		for _, r := range batches[channel] {
			// Transcript fetches for other targets may have taken time. Observe
			// successful acts arriving during this pass before sending mail.
			proof, missing, err := o.cfg.inboundJournal.sessionActProof(r)
			if err != nil {
				return err
			}
			if proof != nil {
				if err := o.markIngested(r, proof); err != nil {
					return err
				}
				continue
			}
			r.UnseenWindows = make([]injectionWindow, 0, len(missing))
			for _, w := range missing {
				if !ingestionMessageAlerted(r, w) {
					r.UnseenWindows = append(r.UnseenWindows, w)
				}
			}
			if len(r.UnseenWindows) == 0 {
				if err := o.recordAlertResult(r, nil); err != nil {
					return err
				}
				continue
			}
			unseen = append(unseen, r)
		}
		batch, unseen, err := o.prepareAlertBatch(channel, unseen)
		if err != nil {
			failures = append(failures, fmt.Errorf("prepare unseen alert: %w", err))
			continue
		}
		if len(unseen) == 0 {
			continue
		}
		for i := range unseen {
			unseen[i].AlertBatchID = batch.ID
		}
		attempt, err := o.beginAlertAttempt(batch, unseen)
		if err != nil {
			failures = append(failures, fmt.Errorf("persist unseen attempt for %s: %w", channel, err))
			continue
		}
		for i := range unseen {
			unseen[i].MailKey = attempt.MailKey
		}
		err = o.notify(ctx, ingestionAlertRows(unseen))
		if err != nil {
			if ingestionNotifyDefinitelyRefused(err) {
				attempt.Refusals = min(attempt.Refusals+1, 7)
				delay := min(5*time.Second<<uint(attempt.Refusals-1), 5*time.Minute)
				attempt.RetryAt = o.now().Add(delay).UnixNano()
				attempt.Refused = true
				if recordErr := o.cfg.inboundJournal.writeAlertAttempt(attempt); recordErr != nil {
					err = errors.Join(err, recordErr)
				}
			}
			failures = append(failures, fmt.Errorf("unseen alert failed: %w", err))
			continue
		}
		if err := o.finishAlertBatch(batch, unseen, true); err != nil {
			failures = append(failures, fmt.Errorf("complete unseen alert for %s: %w", channel, err))
			continue
		}
		for _, r := range unseen {
			if err := o.recordAlertResult(r, ingestionCoverageFor([]inboundJournalRecord{r})); err != nil {
				return err
			}
		}
	}
	o.settleRecoveryBySessionProof(ctx, cache, fetchErr)
	o.cfg.inboundRecovery.pruneHandoffCarry(o.currentTime())
	return errors.Join(failures...)
}

// reportQueued gives the hold loop its verdict, at the end of a queued row's
// window, for each Slack message of the receipt it holds (gp-idat). A held
// message that is one of the row's windows is proven by its own session act,
// as the observer's own alarm reads it. A held message outside the row's
// windows (a peer rider carried in the same envelope) has no proof but the
// row's whole one, which this row lacks. It returns the coverage of the row's
// unproven windows the hold loop's mail names, and whether every unproven
// window is now covered.
func (o *ingestionObserver) reportQueued(r inboundJournalRecord, held map[string]bool, missing []injectionWindow) ([]ingestionAlertCoverage, bool) {
	session := r.TargetSessions[0]
	unproven := map[string]bool{}
	for _, w := range missing {
		unproven[originKey(r.Channel, w.MessageTS)] = true
	}
	inRow := map[string]bool{}
	for _, w := range ingestionMessageWindows(r) {
		inRow[originKey(r.Channel, w.MessageTS)] = true
	}
	for message := range held {
		o.cfg.inboundRecovery.queuedVerdict(r.ReceiptID, message, session, inRow[message] && !unproven[message])
	}
	var covered []ingestionAlertCoverage
	all := true
	for _, w := range missing {
		if held[originKey(r.Channel, w.MessageTS)] {
			covered = append(covered, ingestionAlertCoverage{Receipt: ingestionKey(r, ""), MessageTS: w.MessageTS, ThreadTS: w.ThreadTS, Session: session})
		} else if !ingestionMessageAlerted(r, w) {
			all = false
		}
	}
	return covered, all
}

func (o *ingestionObserver) conversation(session string, messages []json.RawMessage) string {
	name, ok := o.conversations[session]
	if !ok {
		name = conversationOf(messages).id
		if o.conversations == nil {
			o.conversations = map[string]string{}
		}
		o.conversations[session] = name
	}
	return name
}

// endedProof asks a conversation that is over whether it answered the lines of r.
func (o *ingestionObserver) endedProof(r inboundJournalRecord, ended string) *ingestionEvidence {
	var proof *ingestionEvidence
	part := o.cfg.inboundRecovery.lastPart(r)
	var lines [][]string
	for _, w := range ingestionMessageWindows(r) {
		lines = append(lines, []string{w.MessageTS, w.ThreadTS})
	}
	if !answeredInEnded(o.cfg.claudeProjectsDir, ended, func(entry json.RawMessage) bool {
		if proof = ingestionProof(entry, r); proof == nil && part != nil {
			proof = ingestionProof(entry, part.row(r))
		}
		return proof != nil
	}, lines...) {
		return nil
	}
	return proof
}

func (o *ingestionObserver) markIngested(r inboundJournalRecord, proof *ingestionEvidence) error {
	if r.CanonicalSessionID != "" {
		proof.SessionID = r.CanonicalSessionID
	}
	r.Late = !o.now().Before(r.DeliveredAt.Add(ingestionWindowFor(r)))
	r.Status, r.Phase, r.Evidence, r.Reason = "ingested", "ingestion", proof, ""
	if proof.Kind == "reaction" || proof.Kind == "reply" {
		r.TextUnseen, r.ProofKind = r.ProofKind, proof.Kind
	}
	return o.cfg.inboundJournal.append(r)
}

// One line per receipt, even when several fanout targets lack proof. Sorting
// both receipts and sessions makes the set's mail dedup key deterministic.
func ingestionAlertRows(rows []inboundJournalRecord) []inboundJournalRecord {
	unique := make(map[string]inboundJournalRecord)
	for _, r := range rows {
		key := ingestionKey(r, "")
		if old, ok := unique[key]; ok {
			old.AlertSelection = append(old.AlertSelection, ingestionCoverageFor([]inboundJournalRecord{r})...)
			old.TargetSessions = append(old.TargetSessions, r.TargetSessions...)
			old.Reasons = append(old.Reasons, reasonsOf(r)...)
			old.UnseenWindows = append(ingestionAlertWindows(old), ingestionAlertWindows(r)...)
			unique[key] = old
		} else {
			r.Reasons = slices.Clone(reasonsOf(r))
			r.TargetSessions = append([]string(nil), r.TargetSessions...)
			r.AlertSelection = ingestionCoverageFor([]inboundJournalRecord{r})
			unique[key] = r
		}
	}
	keys := make([]string, 0, len(unique))
	for key := range unique {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]inboundJournalRecord, 0, len(keys))
	for _, key := range keys {
		r := unique[key]
		sort.Strings(r.TargetSessions)
		result = append(result, r)
	}
	return result
}

func (o *ingestionObserver) fetchTranscript(ctx context.Context, session string) ([]json.RawMessage, error) {
	pages, from, err := readTranscriptPages(ctx, o.cfg.gcAPIBase, o.cfg.cityName, session, nil)
	if canonical := from.session; canonical != "" {
		if o.resolved == nil {
			o.resolved = map[string]string{}
		}
		o.resolved[session] = canonical
	}
	return flattenTranscriptPages(pages), err
}

// transcriptSource says whose transcript was read: the session's canonical ID, once
// a page showed it, and its provider.
type transcriptSource struct{ session, provider string }

// readTranscriptPages reads a session's transcript from its newest page back,
// to its beginning or until enough says that the page just read suffices. The
// pages it read come back with an error too. confirmed is the session's
// canonical ID, once a page showed it.
func readTranscriptPages(ctx context.Context, apiBase, city, session string, enough func(page []json.RawMessage) bool) (pages [][]json.RawMessage, from transcriptSource, err error) {
	base := fmt.Sprintf("%s/v0/city/%s/session/", apiBase, url.PathEscape(city))
	canonical := session
	remaining := int64(ingestionReadLimit)
	cursor := ""
	seen := map[string]bool{}
	for page := 0; page < 64; page++ {
		q := url.Values{"format": {"raw"}, "tail": {"1"}}
		if cursor != "" {
			q.Set("before", cursor)
		}
		b, err := ingestionRead(ctx, base+url.PathEscape(canonical)+"/transcript?"+q.Encode(), remaining)
		if err != nil {
			return pages, from, err
		}
		remaining -= int64(len(b))
		var result struct {
			ID         string            `json:"id"`
			Format     string            `json:"format"`
			Provider   string            `json:"provider"`
			Messages   []json.RawMessage `json:"messages"`
			Pagination struct {
				HasOlder bool   `json:"has_older_messages"`
				Before   string `json:"truncated_before_message"`
			} `json:"pagination"`
		}
		if err := json.Unmarshal(b, &result); err != nil {
			return pages, from, err
		}
		from.provider = result.Provider
		if result.ID != canonical && page == 0 {
			// Name bindings are supported by gc; authenticate their resolution
			// separately, then pin all transcript pages to the canonical ID.
			body, err := ingestionRead(ctx, base+url.PathEscape(session), remaining)
			if err != nil {
				return pages, from, err
			}
			remaining -= int64(len(body))
			var info struct {
				ID    string `json:"id"`
				Alias string `json:"alias"`
				Name  string `json:"session_name"`
			}
			if json.Unmarshal(body, &info) == nil && info.ID == result.ID && info.ID != "" && (info.ID == session || info.Alias == session || info.Name == session) {
				canonical = info.ID
			}
		}
		if result.ID == "" || result.ID != canonical || result.Format != "raw" {
			return pages, from, fmt.Errorf("transcript identity/format mismatch")
		}
		from.session = canonical
		pages = append(pages, result.Messages)
		if !result.Pagination.HasOlder || (enough != nil && enough(result.Messages)) {
			return pages, from, nil
		}
		cursor = result.Pagination.Before
		if cursor == "" || seen[cursor] {
			return pages, from, fmt.Errorf("transcript older-page cursor missing or repeated")
		}
		seen[cursor] = true
	}
	return pages, from, fmt.Errorf("transcript exceeds 64-page observation budget")
}

func ingestionRead(ctx context.Context, u string, limit int64) ([]byte, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("transcript exceeds %d bytes", ingestionReadLimit)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-GC-Request", "gc-slack-ingestion-observer")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("transcript HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("transcript exceeds %d bytes", ingestionReadLimit)
	}
	return b, nil
}

func ingestionMailKey(rows []inboundJournalRecord, batchID string) string {
	var first string
	multiple := false
	for _, r := range rows {
		for _, w := range ingestionAlertWindows(r) {
			if first != "" && first != w.MessageTS {
				multiple = true
			}
			if first == "" || w.MessageTS < first {
				first = w.MessageTS
			}
		}
	}
	key := "slack-ingest:" + rows[0].Channel + ":" + first
	if multiple {
		// Distinct receipts for the same Slack message can appear in later
		// batches. A collision must never suppress their new companions.
		if batchID == "" {
			batchID = ingestionCoverageID(ingestionCoverageFor(rows))
		}
		key += ":" + batchID
	}
	return key
}

func (o *ingestionObserver) mailUnseen(ctx context.Context, rows []inboundJournalRecord) error {
	rows = ingestionAlertRows(rows)
	if len(rows) == 0 {
		return nil
	}
	key := rows[0].MailKey
	if key == "" {
		key = ingestionMailKey(rows, rows[0].AlertBatchID)
	}
	subject, body := ingestionAlertMessage(rows)
	if len(body)+reasonsRoom > ingestionAlertBatchBudget {
		subject, body = ingestionAlertMessageWithBudget(rows, ingestionAlertBatchBudget-reasonsRoom)
	}
	if notice := o.cfg.neverSilent.OwnerLine(rows[0].Channel); notice != "" {
		body += fmt.Sprintf("\nThe owner was told: %q\n", notice)
	}
	body += whyUnseen(rows, ingestionAlertBatchBudget-len(body))
	if there := o.whoIsThere(ctx, rows); len(body)+len(there) <= ingestionAlertBatchBudget {
		body += there
	}
	if len(body) > ingestionAlertBatchBudget {
		return ingestionNotifyRefusal{fmt.Errorf("ingestion alert exceeds %d-byte mail budget", ingestionAlertBatchBudget)}
	}
	return sendOperatorMail(ctx, "gc", o.cfg.operatorMailCity(), key, subject, body, true)
}

// whoIsThere says for the sessions of an alert whether a live one is at the
// pane. A line that waits behind a long turn is another matter than one that no
// session has (gp-stu6i). It leaves out what cannot be read.
func (o *ingestionObserver) whoIsThere(ctx context.Context, rows []inboundJournalRecord) string {
	var sessions []string
	for _, r := range rows {
		session := r.CanonicalSessionID
		if session == "" && len(r.TargetSessions) > 0 {
			session = r.TargetSessions[0]
		}
		if session != "" && !slices.Contains(sessions, session) {
			sessions = append(sessions, session)
		}
	}
	if o.cfg.gcAPIBase == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var b strings.Builder
	for _, session := range sessions[:min(len(sessions), 5)] {
		switch paneOf(inputLineClear(ctx, o.cfg.gcAPIBase, o.cfg.cityName, session)) {
		case paneInputLine:
			b.WriteString("\n" + session + ": a live session is there. The line can wait in its input queue, behind the turn that runs now.\n")
		case paneNoInput:
			b.WriteString("\n" + session + ": no live session was seen there.\n")
		}
	}
	return b.String()
}

// gc accepts a registered name as well as a path. An adapter started outside
// its city must address the same city it uses for inbound delivery.
func (cfg config) operatorMailCity() string {
	if cfg.cityPath != "" {
		return cfg.cityPath
	}
	return cfg.cityName
}

// gc can wait up to 30 seconds for an idle session before queuing the turn.
const operatorMailNotifyTimeout = 60 * time.Second

type operatorMailReceipt struct {
	ID          string `json:"id"`
	Notified    bool   `json:"notified"`
	AlreadyDone bool   `json:"already_done"`
}

func (r operatorMailReceipt) accepted() bool { return r.ID != "" || r.AlreadyDone }

func sendOperatorMail(ctx context.Context, bin, city, key, subject, body string, notify bool) error {
	return sendMail(ctx, bin, city, "mayor", key, subject, body, notify)
}

func sendMail(ctx context.Context, bin, city, to, key, subject, body string, notify bool) error {
	if !notify {
		_, err := runOperatorMail(ctx, bin, []string{"--city", city, "mail", "send", to, "--dedup", key, "-s", subject, "-m", body})
		return err // HOLD notices retain their original CLI contract.
	}
	_, err := sendNotifyingMail(ctx, bin, city, to, key, subject, body)
	return err
}

func sendNotifyingOperatorMail(ctx context.Context, bin, city, key, subject, body string) (operatorMailReceipt, error) {
	return sendNotifyingMail(ctx, bin, city, "mayor", key, subject, body)
}

func sendNotifyingMail(ctx context.Context, bin, city, to, key, subject, body string) (operatorMailReceipt, error) {
	var result operatorMailReceipt
	ctx, cancel := context.WithTimeout(ctx, operatorMailNotifyTimeout)
	defer cancel()
	args := []string{"--city", city, "mail", "send", to, "-s", subject, "-m", body}
	output, err := runOperatorMail(ctx, bin, append(args, "--dedup", key, "--notify", "--json"))
	if flag := unsupportedMailFlag(err); flag != "" {
		if flag == "json" {
			args = append(args, "--dedup", key, "--notify")
		}
		log.Printf("operator mail key=%q: gc lacks --%s, falling back to plain mail output", key, flag)
		output, err = runOperatorMail(ctx, bin, args)
		if err == nil {
			var id string
			if _, scanErr := fmt.Sscanf(string(output), "Sent message %s to ", &id); scanErr == nil {
				result.ID = id
			}
			log.Printf("operator mail id=%q notified=false key=%q plain=true", result.ID, key)
		}
		return result, err
	}
	if err != nil {
		return result, err
	}
	if json.Unmarshal(output, &result) != nil || !result.accepted() {
		return operatorMailReceipt{}, errors.New("gc mail send returned an invalid receipt")
	}
	log.Printf("operator mail id=%q notified=%t key=%q already_done=%t", result.ID, result.Notified, key, result.AlreadyDone)
	return result, nil
}

func unsupportedMailFlag(err error) string {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() <= 0 {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n")
	line = strings.TrimPrefix(strings.TrimPrefix(line, "gc: "), "Error: ")
	for _, flag := range []string{"notify", "dedup", "json"} {
		if line == "unknown flag: --"+flag || line == "flag provided but not defined: -"+flag {
			return flag
		}
	}
	return ""
}

func runOperatorMail(ctx context.Context, bin string, args []string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, ingestionNotifyRefusal{err} // No child process was started.
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.WaitDelay = time.Second
	// Do not log CLI output, which may contain mailbox or provider data.
	// Output retains bounded stderr on ExitError for refusal classification.
	output, err := cmd.Output()
	if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
		// A completed exit remains authoritative if the context expires
		// while waiting for inherited pipes. Signal termination is different.
		if cmd.ProcessState.Success() {
			return output, nil
		}
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err() // Cancellation after start leaves acceptance ambiguous.
	}
	return nil, err
}

type ingestionNotifyRefusal struct{ error }

func ingestionNotifyDefinitelyRefused(err error) bool {
	var refused ingestionNotifyRefusal
	if errors.As(err, &refused) {
		return true
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true // The connection was never established.
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if exit.ExitCode() < 0 {
			return false // Signal termination may have followed acceptance.
		}
		output := strings.ToLower(string(exit.Stderr))
		for _, uncertain := range []string{"connection reset", "broken pipe", "eof", "timeout", "timed out", "deadline exceeded"} {
			if strings.Contains(output, uncertain) {
				return false // gc may have sent its request before losing the response.
			}
		}
		return true // gc completed and returned a nonzero status.
	}
	var start *exec.Error
	var path *os.PathError
	return errors.As(err, &start) || errors.As(err, &path)
}

func ingestionAlertMessage(rows []inboundJournalRecord) (string, string) {
	subject, body := ingestionAlertMessageWithBudget(rows, 0)
	if len(body) <= ingestionAlertBatchBudget {
		return subject, body
	}
	return ingestionAlertMessageWithBudget(rows, ingestionAlertBatchBudget)
}

// The union across unresolved fanout targets, in deterministic message order.
func ingestionAlertWindows(r inboundJournalRecord) []injectionWindow {
	windows := r.UnseenWindows
	if windows == nil {
		windows = ingestionMessageWindows(r)
	}
	unique := make(map[string]injectionWindow)
	for _, w := range windows {
		unique[w.MessageTS+"\x00"+w.ThreadTS] = w
	}
	keys := make([]string, 0, len(unique))
	for key := range unique {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]injectionWindow, 0, len(keys))
	for _, key := range keys {
		result = append(result, unique[key])
	}
	return result
}

// A zero budget measures a new batch without truncation. Saved legacy batches
// may be larger; summarize those under their original dedup identity instead
// of permanently failing the retry or inventing subset identities.
func ingestionAlertMessageWithBudget(rows []inboundJournalRecord, budget int) (string, string) {
	if len(rows) == 0 {
		return "", ""
	}
	windows := make([][]injectionWindow, len(rows))
	count := 0
	for i, r := range rows {
		windows[i] = ingestionAlertWindows(r)
		count += len(windows[i])
	}
	subject := fmt.Sprintf("Slack delivered_unseen: %d lines in %s", count, rows[0].Channel)
	if rows[0].SecondMail {
		subject = fmt.Sprintf("Slack delivered_unseen, given up now: %d lines in %s", count, rows[0].Channel)
	}
	footer := fmt.Sprintf("No rendered input, explicit session reaction, or session reply was found within %s of hand-off (%s for a line gc queued for its session). Read these Slack threads now. Transport delivery is not ingestion; the dead-letter file is unchanged.", ingestionWindow, ingestionQueuedWindow)
	key := rows[0].AlertBatchID
	if key == "" {
		key = ingestionAlertID(ingestionAlertMembers(rows))
	}
	omitted := func(n int) string {
		return fmt.Sprintf("%d additional lines omitted from this mail; full receipt membership is in the inbound journal ingestion_batch id=%s.\n", n, key)
	}
	var body strings.Builder
	body.WriteString(subject + "\n")
	written := 0
writeLines:
	for i, r := range rows {
		// Session fanout can grow after preparation. Only immutable receipt
		// member coordinates belong in the retry payload; targets stay in the journal.
		for _, w := range windows[i] {
			line := fmt.Sprintf("message_ts=%s thread_ts=%s receipt=%s\n", w.MessageTS, w.ThreadTS, r.ReceiptID)
			if budget > 0 && body.Len()+len(line)+len(footer)+len(omitted(count-written)) > budget {
				body.WriteString(omitted(count - written))
				break writeLines
			}
			body.WriteString(line)
			written++
		}
	}
	body.WriteString(footer)
	return subject, body.String()
}

// Accept actual user input, rendered queued-command attachments, and
// deferred-reminder hook_success attachments only. Queue enqueue/remove, API
// snapshots, assistant quotations and tool results (including a manual Slack
// read) are not evidence that an injection surfaced.
func ingestionProof(raw json.RawMessage, r inboundJournalRecord) *ingestionEvidence {
	proof, _, _ := ingestionEntryProof(raw, r)
	return proof
}

func ingestionEntryProof(raw json.RawMessage, r inboundJournalRecord) (*ingestionEvidence, string, string) {
	in, ok := readTranscriptInput(raw)
	if !ok {
		return nil, "", ""
	}
	// The receipt may wait for gc's bounded fanout before returning. Claude's
	// attachment timestamp is input creation time, a few seconds before it.
	start := r.StartedAt
	if start.IsZero() {
		start = r.DeliveredAt
	}
	if in.EntryID == "" || in.At.Before(start.Add(-30*time.Second)) || in.At.After(r.DeliveredAt.Add(ingestionLateWindow)) {
		return nil, "", in.Conv
	}
	proven := false
	for _, text := range slices.Concat(in.Texts, in.Rendered) {
		proven = proven || ingestionMatches(text, r) || ingestionMatchesQueued(text, r)
	}
	for _, text := range in.Hook {
		proven = proven || ingestionMatchesHook(text, r)
	}
	for _, text := range in.ToolContext {
		proven = proven || ingestionMatchesToolContext(text, r)
	}
	if !proven {
		return nil, "", in.Conv
	}
	return &ingestionEvidence{SessionID: r.TargetSessions[0], EntryID: in.EntryID, Timestamp: in.At, Kind: in.Type}, in.Subtype, in.Conv
}

// transcriptInput is what one transcript entry put before the model.
type transcriptInput struct {
	At                           time.Time
	EntryID, Type, Subtype, Conv string
	Texts                        []string
	// Rendered holds Claude's own copy of a queued prompt, in a reminder of
	// Claude's.
	Rendered []string
	// Hook holds a prompt hook's output, which proves ingestion only in gc's
	// queued-reminder form; see ingestionMatchesHook.
	Hook []string
	// HookWhole is all of that output, where the entry keeps it. The session
	// was given Hook, which can be only its beginning.
	HookWhole string
	// ToolContext holds what gc's tool hook handed over during the turn.
	ToolContext []string
}

// readTranscriptInput reads one entry. ok is false for an entry that cannot be
// read, has no time or belongs to a subagent. EntryID is empty when nothing in
// the entry can serve as evidence.
func readTranscriptInput(raw json.RawMessage) (in transcriptInput, ok bool) {
	var entry struct {
		Type        string    `json:"type"`
		UUID        string    `json:"uuid"`
		SessionID   string    `json:"sessionId"`
		SessionID2  string    `json:"session_id"`
		Timestamp   time.Time `json:"timestamp"`
		IsSidechain bool      `json:"isSidechain"`
		Message     struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Attachment struct {
			Type      string          `json:"type"`
			HookName  string          `json:"hookName"`
			HookEvent string          `json:"hookEvent"`
			Prompt    json.RawMessage `json:"prompt"`
			Content   json.RawMessage `json:"content"`
			Stdout    json.RawMessage `json:"stdout"`
			ExitCode  json.RawMessage `json:"exitCode"`
		} `json:"attachment"`
		Rendered []struct {
			Content string `json:"content"`
		} `json:"rendered"`
		Payload struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &entry) != nil || entry.IsSidechain || entry.Timestamp.IsZero() {
		return in, false
	}
	in.At, in.Type, in.Subtype, in.Conv = entry.Timestamp, entry.Type, entry.Type, entry.SessionID
	if in.Conv == "" {
		in.Conv = entry.SessionID2
	}
	if entry.Type == "response_item" && entry.Payload.Type == "message" && entry.Payload.Role == "user" {
		// Native Codex records have no UUID or ordinal. Hash the complete
		// record after removing insignificant JSON whitespace for a stable
		// evidence identifier across raw transcript formatting changes.
		var compact bytes.Buffer
		if json.Compact(&compact, raw) != nil {
			return in, true
		}
		entry.UUID = "codex-sha256:" + ingestionDigest(compact.String())
		for _, b := range entry.Payload.Content {
			if b.Type == "input_text" || b.Type == "text" {
				in.Texts = append(in.Texts, b.Text)
			}
		}
	} else if entry.Type == "attachment" && entry.Attachment.Type == "queued_command" {
		in.Subtype = "queued_command"
		if len(entry.Attachment.Prompt) > 0 {
			var promptText string
			if json.Unmarshal(entry.Attachment.Prompt, &promptText) == nil {
				if promptText != "" {
					in.Texts = append(in.Texts, promptText)
				}
			} else {
				var blocks []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				}
				if json.Unmarshal(entry.Attachment.Prompt, &blocks) == nil {
					for _, b := range blocks {
						if b.Type == "text" && b.Text != "" {
							in.Texts = append(in.Texts, b.Text)
						}
					}
				}
			}
		}
		for _, rendered := range entry.Rendered {
			in.Rendered = append(in.Rendered, rendered.Content)
		}
	} else if entry.Type == "attachment" && entry.Attachment.Type == "hook_success" &&
		ingestionQueueHook(entry.Attachment.HookEvent, entry.Attachment.HookName, entry.Attachment.ExitCode) {
		// gc drains a session's queue through its prompt hook at the next
		// safe boundary (gp-ffcs: a redrive queued for the replacement
		// session landed this way). Only these two hook events put their
		// output in front of the model. Hook output is model input, but
		// other hook text (mail, clocks) can quote a line without
		// delivering it, so it proves ingestion only in gc's queued form.
		in.Subtype = "hook_success"
		in.HookWhole = ingestionJSONString(entry.Attachment.Stdout)
		if content := ingestionJSONString(entry.Attachment.Content); content != "" {
			in.Hook = append(in.Hook, content)
		} else if in.HookWhole != "" {
			in.Hook = append(in.Hook, in.HookWhole)
		}
	} else if entry.Type == "attachment" && entry.Attachment.Type == toolContextEntry &&
		isToolContextHook(entry.Attachment.HookEvent, entry.Attachment.HookName) {
		in.Subtype = toolContextEntry
		in.ToolContext = toolContextTexts(entry.Attachment.Content)
	} else if entry.Type == "user" && entry.Message.Role == "user" {
		var text string
		if json.Unmarshal(entry.Message.Content, &text) == nil {
			in.Texts = append(in.Texts, text)
		} else {
			var blocks []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			}
			if json.Unmarshal(entry.Message.Content, &blocks) != nil {
				return in, true
			}
			for _, b := range blocks {
				if b.Type == "text" {
					in.Texts = append(in.Texts, b.Text)
				}
			}
		}
	}
	in.EntryID = entry.UUID
	return in, true
}

// ingestionQueueHook reports whether a hook_success attachment is one gc's
// queue drain shows the model: a UserPromptSubmit or SessionStart hook, named
// by its event or, when the entry records no event, by its name (or a name's
// "Event:" prefix), that exited 0 where the entry records an exit code. A
// tool hook's output (PreToolUse, PostToolUse) is not put in front of the
// model, so it proves nothing. What such a hook gives the model has an entry
// of its own (toolContextEntry).
func ingestionQueueHook(event, name string, exitCode json.RawMessage) bool {
	if event == "" {
		event, _, _ = strings.Cut(name, ":")
	}
	if event != "UserPromptSubmit" && event != "SessionStart" {
		return false
	}
	if len(exitCode) == 0 || string(exitCode) == "null" {
		return true
	}
	var code float64
	return json.Unmarshal(exitCode, &code) == nil && code == 0
}

// ingestionJSONString decodes an attachment field that holds a JSON string;
// any other value reads as no text.
func ingestionJSONString(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// ingestionQueuedOneItemAlt is a one-item opening the pack's deferred-reminder
// reader (PR 163, ingestionMatchesDeferred) also took in hook output. gc itself
// writes "a deferred reminder" (formatNudgeInjectOutput).
const ingestionQueuedOneItemAlt = "<system-reminder>\nYou have 1 deferred reminder that was queued until a safe boundary:\n\n"

// ingestionMatchesHook finds r's line in a queue-drain hook's output. A
// session-kind line (an alias or direct send) proves by its whole body as a
// deferred item (ingestionMatchesDeferred). An extmsg line proves only by its
// own item in gc's queued block, read as ingestionMatchesQueued reads it: a
// hook's text can quote a line, its footer or a whole item without delivering
// it. A sender's text never holds a reminder tag (ingestionSanitize), so the
// one-item opening is read only where a block opens.
func ingestionMatchesHook(text string, r inboundJournalRecord) bool {
	if r.ProofKind == "session" {
		return ingestionMatchesDeferred(text, r)
	}
	text = strings.ReplaceAll(text, ingestionQueuedOneItemAlt,
		"<system-reminder>\nYou have a deferred reminder that was queued until a safe boundary:\n\n")
	return ingestionMatchesQueued(text, r)
}

func ingestionMatches(text string, r inboundJournalRecord) bool {
	const open = "<system-reminder>"
	const close = "</system-reminder>"
	provider := r.Provider
	if provider == "" {
		provider = "slack" // compatibility with journal rows before provider recording
	}
	for offset := 0; offset < len(text); {
		i := strings.Index(text[offset:], open)
		if i < 0 {
			break
		}
		i += offset
		offset = i + len(open) // also examine nested reminder starts
		end := strings.Index(text[offset:], close)
		if end < 0 {
			continue
		}
		block := text[i : offset+end+len(close)]
		if r.ProofKind == "session" && isLine(block, r.PayloadSHA256) {
			return true
		}
		if r.ProofKind != "extmsg" {
			continue
		}
		for _, env := range extmsgEnvelopes {
			body, ok := strings.CutPrefix(block, open+"\n"+env.header(provider, r.Channel))
			if !ok {
				continue
			}
			if last, ok := ingestionOwnFooter(env, body, r); ok && ingestionPayloadBefore(body, last, r) {
				return true
			}
		}
	}
	return false
}

// ingestionOwnFooter finds the footer that ends one extmsg item. body is the
// item from just after its "- " to the item's end, in envelope env. gc writes
// the footer after the sender's text, and only gc's reply line follows it (the
// adapter's reply templates and gc's default carry no footer), so the item's
// own footer is the last footer label in it. A footer quoted in the text, this
// line's or any other, is never the last one. It reports where that footer
// starts when it names r's line.
func ingestionOwnFooter(env extmsgEnvelope, body string, r inboundJournalRecord) (int, bool) {
	footer := env.footer(r.MessageTS, r.ThreadTS) + "\n\n"
	last := strings.LastIndex(body, env.footerLabel())
	if last < 0 || !strings.HasPrefix(body[last:], footer) {
		return 0, false
	}
	return last, true
}

// ingestionPayloadBefore reports whether body, an extmsg reminder from just
// after its "- " up to last (where its footer starts), carries r's payload.
// Display names and message text may themselves contain actor-like
// separators. The complete payload digest selects the real boundary.
func ingestionPayloadBefore(body string, last int, r inboundJournalRecord) bool {
	for _, kind := range []string{"human", "agent"} {
		separator := " (" + kind + "): "
		for from := 0; from < last; {
			n := strings.Index(body[from:last], separator)
			if n < 0 || strings.Contains(body[:from+n], "\n") {
				break
			}
			actorEnd := from + n + len(separator)
			if isLine(body[actorEnd:last], r.PayloadSHA256) {
				return true
			}
			from = actorEnd
		}
	}
	return false
}

// ingestionMatchesQueued finds r's line in gc's queued-reminder block. gc
// queues a reminder its session cannot take now (gp-ffcs: "queued for the
// replacement session; do not resend") and drains the queue at the next safe
// boundary as one block (gascity cmd/gc formatNudgeInjectOutput):
//
//	<system-reminder>
//	You have N deferred reminders that were queued until a safe boundary:
//
//	- [source] <a reminder with its system-reminder tags stripped>
//	...
//
//	Handle them after this turn.
//	</system-reminder>
//
// An item keeps the extmsg reminder's header, body and footer, so the same
// payload digest selects r's body, and the footer that ends r's own item must
// name r's line (ingestionOwnFooter). A block proves only what
// ingestionQueuedItems can delimit.
func ingestionMatchesQueued(text string, r inboundJournalRecord) bool {
	if r.ProofKind != "extmsg" {
		return false
	}
	const open = "<system-reminder>\n"
	const close = "</system-reminder>"
	provider := r.Provider
	if provider == "" {
		provider = "slack" // compatibility with journal rows before provider recording
	}
	for offset := 0; offset < len(text); {
		i := strings.Index(text[offset:], open)
		if i < 0 {
			break
		}
		offset = i + offset + len(open)
		end := strings.Index(text[offset:], close)
		if end < 0 {
			// Claude Code keeps only a preview of a long hook output. A block
			// cut before its closing line cannot show its item count, so a
			// cut block proves nothing (ingestionQueuedItems).
			break
		}
		for _, item := range ingestionQueuedItems(text[offset : offset+end]) {
			nl := strings.IndexByte(item, '\n')
			if nl < 0 || queuedItemLine.FindString(item[:nl]) != item[:nl] {
				continue // a text that quotes an item behind its own first words
			}
			for _, env := range extmsgEnvelopes {
				body, ok := strings.CutPrefix(item[nl:], "\n"+env.header(provider, r.Channel))
				if !ok {
					continue
				}
				// gc's reply line alone follows its footer. Where a list does, a text
				// goes on: the item has no footer of its own, and this one is quoted.
				if last, ok := ingestionOwnFooter(env, body, r); ok && !strings.Contains(body[last:], "\n- [") && ingestionPayloadBefore(body, last, r) {
					return true
				}
			}
		}
	}
	return false
}

// ingestionQueuedClosing ends gc's queued-reminder block, after its last item.
const ingestionQueuedClosing = "\nHandle them after this turn.\n"

// queuedItemLine matches a line that can begin an item of gc's queued block, all
// of it where a chat line follows. gc names an item's source with one word of its
// own (session, mail), or with the name of a chat's provider. A chat line begins
// with a line break, so behind a provider's name stands nothing more, or gc's note
// that this may be a repeat. So "- [ ] call", "- [x] done", "- [link](url)" and
// "- [two words] more" are somebody's text, and "- [milk] two bottles" can be either.
var queuedItemLine = regexp.MustCompile(`(?m)^- \[(?:[^\]\s][^\]\n]*\] (?:\[possible repeat: [^\]\n]*\] )*$|[^\]\s]{2,}\] )`)

// ingestionQueuedItems splits a reminder block in gc's queued form into its
// items, each from its "- [source] " line to the next item's. One item is the
// whole block. With several, every item gc wrote begins with a queuedItemLine, and
// gc's preamble counts them. So when that many lines match, they are the items'
// own. When more do, a sender's text holds one too, and nobody can say which. A
// block without gc's closing line (cut by a preview) cannot be counted. Either way
// it yields no item: a line it holds stays unproven and keeps its unseen alarm.
func ingestionQueuedItems(block string) []string {
	n, rest, ok := ingestionQueuedPreamble(block)
	if !ok {
		return nil
	}
	if rest, ok = strings.CutSuffix(rest, ingestionQueuedClosing); !ok || !strings.HasPrefix(rest, "- [") {
		return nil
	}
	if n == 1 {
		return []string{rest}
	}
	starts := queuedItemLine.FindAllStringIndex(rest, -1)
	if len(starts) != n || starts[0][0] != 0 {
		return nil
	}
	items := make([]string, n)
	for k, start := range starts {
		end := len(rest)
		if k+1 < n {
			end = starts[k+1][0]
		}
		items[k] = rest[start[0]:end]
	}
	return items
}

// ingestionQueuedPreamble reads the opening of gc's queue drain, for one item
// or for N, and returns the item count it states and the block after it.
func ingestionQueuedPreamble(block string) (int, string, bool) {
	if rest, ok := strings.CutPrefix(block, "You have a deferred reminder that was queued until a safe boundary:\n\n"); ok {
		return 1, rest, true
	}
	rest, ok := strings.CutPrefix(block, "You have ")
	if !ok {
		return 0, "", false
	}
	digits := 0
	for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
		digits++
	}
	n, err := strconv.Atoi(rest[:digits])
	if err != nil || n < 1 {
		return 0, "", false
	}
	rest, ok = strings.CutPrefix(rest[digits:], " deferred reminders that were queued until a safe boundary:\n\n")
	return n, rest, ok
}
