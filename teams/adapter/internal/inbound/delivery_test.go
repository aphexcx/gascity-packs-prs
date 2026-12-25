package inbound

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const receipt = "GET /v0/city/test/extmsg/inbound/receipts/receipt"

// What gc answers, in the shapes of its InboundReceiptStatus and
// InboundDelivery. A receipt carries a delivery only once gc has finished.
var (
	running = object{"receipt_id": "receipt", "state": "pending"}
	lost    = object{"receipt_id": "receipt", "state": "unknown"}
	taken   = object{"receipt_id": "receipt", "status": "pending", "delivered_bytes": 0, "expected_bytes": 0}
	held    = object{"receipt_id": "receipt", "status": "held", "delivered_bytes": 0, "expected_bytes": 90,
		"members": []object{{"session_id": "mayor", "status": "held", "delivered_bytes": 0, "expected_bytes": 90}}}
	delivered = ended("delivered", member1("delivered", 90))
)

func member1(status string, bytes int) object {
	return object{"session_id": "mayor", "status": status, "delivered_bytes": bytes, "expected_bytes": 90}
}

func ended(status string, members ...object) object {
	return object{"receipt_id": "receipt", "status": status, "delivered_bytes": 90, "expected_bytes": 90, "members": members}
}

func concluded(d object) object {
	return object{"receipt_id": "receipt", "state": "concluded", "delivery": d}
}

func (f *fixture) count(event string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range f.events {
		if e == event {
			n++
		}
	}
	return n
}

// expect compares what a person reads in the status after one more cycle.
func (f *fixture) expect(when string, rows, waiting, kept, unconfirmed, rejected int) {
	f.t.Helper()
	f.poll()
	s := f.r.Status()
	if len(f.rows) != rows || s.Waiting != waiting || s.Kept != kept || s.Unconfirmed != unconfirmed || s.Rejected != rejected {
		f.t.Fatalf("%s: rows at the ingress %d, waiting %d, kept %d, unconfirmed %d, rejected %d %v; want %d, %d, %d, %d, %d",
			when, len(f.rows), s.Waiting, s.Kept, s.Unconfirmed, s.Rejected, f.r.s.Drops, rows, waiting, kept, unconfirmed, rejected)
	}
}

// The first run on a box: the mayor was at work, so gc put the whole text
// into its terminal without seeing it start a turn. gc never says more.
func TestMessageToABusyMayorIsDelivered(t *testing.T) {
	for name, set := range map[string]func(*fixture){
		"at once": func(f *fixture) { f.delivery = ended("pending", member1("pending", 90)) },
		"later":   func(f *fixture) { f.delivery, f.receipt = taken, concluded(ended("pending", member1("pending", 90))) },
		"one of two": func(f *fixture) {
			f.delivery = ended("pending", member1("pending", 90), member1("delivered", 90))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			set(f)
			f.notice(1, f.message("42"), "created")
			f.expect("busy", 0, 0, 0, 0, 0)
			if len(f.sent) != 1 || strings.Contains(f.log.String(), "level=WARN") {
				t.Fatalf("posted %d times, log %s", len(f.sent), f.log.String())
			}
		})
	}
}

func TestMessageStillAtGCWaits(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.delivery, f.receipt = taken, running
	f.notice(1, f.message("42"), "created")
	good := f.message("43")
	good["chatId"] = "second"
	f.notice(2, good, "created")
	f.expect("gc at work", 1, 1, 0, 0, 0)
	if f.rows[0]["id"] != 1 || len(f.sent) != 2 {
		t.Fatalf("the other chat did not go on: left %v, posted %d", f.rows[0]["id"], len(f.sent))
	}
	// Graph may tell the box about the same message twice.
	f.notice(3, f.message("42"), "created")
	for range 3 {
		f.now = f.now.Add(19 * time.Minute)
		f.restart()
		f.expect("gc still at work", 2, 1, 0, 0, 0)
	}
	if len(f.sent) != 2 {
		t.Fatalf("a waiting message was posted again: %d", len(f.sent))
	}
	f.receipt = concluded(delivered)
	f.expect("gc finished", 0, 0, 0, 0, 0)
	if len(f.sent) != 2 || strings.Contains(f.log.String(), "dropped") {
		t.Fatalf("posted %d times, log %s", len(f.sent), f.log.String())
	}
}

func TestMessageWaitsOneHour(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.delivery, f.receipt = taken, running
	f.notice(1, f.message("42"), "created")
	f.expect("gc at work", 1, 1, 0, 0, 0)
	f.now = f.now.Add(maxWait - time.Second)
	f.expect("just under an hour", 1, 1, 0, 0, 0)
	f.now = f.now.Add(time.Second)
	f.expect("an hour", 0, 0, 0, 1, 0)
	f.restart()
	f.expect("after a restart", 0, 0, 0, 1, 0)
	if len(f.sent) != 1 || !strings.Contains(f.log.String(), "Teams item unconfirmed") {
		t.Fatalf("posted %d times, log %s", len(f.sent), f.log.String())
	}
}

// gc cannot be asked. That says nothing about the message, however long it takes.
func TestMessageWaitsWhileGCIsAway(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.delivery, f.receipt = taken, running
	f.notice(1, f.message("42"), "created")
	f.expect("gc at work", 1, 1, 0, 0, 0)
	f.now = f.now.Add(2 * time.Hour)
	f.fail = receipt
	if f.r.cycle(t.Context()) == nil || len(f.rows) != 1 || f.r.Status().Unconfirmed != 0 {
		t.Fatal("gave up on a message without an answer from gc")
	}
	f.fail, f.receipt = "", concluded(delivered)
	f.expect("gc back", 0, 0, 0, 0, 0)
}

// gc is done, but nobody can say that the mayor read the message. Sending it
// again could show it twice.
func TestMessageInDoubtIsNeverRepeated(t *testing.T) {
	stuck := member1("pending", 90)
	stuck["terminal"] = true
	uncounted := member1("pending", 0)
	uncounted["expected_bytes"] = 0
	stuckAll := ended("pending", member1("pending", 90))
	stuckAll["terminal"] = true
	for name, answer := range map[string]object{
		"gc started again":        lost,
		"never submitted":         concluded(ended("pending", stuck)),
		"terminal as a whole":     concluded(stuckAll),
		"part of the text":        concluded(ended("pending", member1("pending", 40))),
		"truncated":               concluded(ended("partial", member1("partial", 40))),
		"one of two did not land": concluded(ended("pending", member1("delivered", 90), member1("failed", 0))),
		"queued elsewhere":        concluded(ended("pending", member1("pending", 0))),
		"nothing was counted":     concluded(ended("pending", uncounted)),
		"no word on any terminal": concluded(ended("pending")),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.delivery, f.receipt = taken, answer
			f.notice(1, f.message("42"), "created")
			f.expect("in doubt", 0, 0, 0, 1, 0)
			f.restart()
			f.notice(2, f.message("42"), "created")
			f.expect("told again", 0, 0, 0, 1, 0)
			if len(f.sent) != 1 || !strings.Contains(f.log.String(), "Teams item unconfirmed") {
				t.Fatalf("posted %d times, log %s", len(f.sent), f.log.String())
			}
		})
	}
}

// A draft in the mayor's input line: gc delivered nothing and says so. The
// message waits here until gc takes it, longer than its tokens live.
func TestHeldMessageIsKept(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.delivery = held
	f.notice(1, f.message("42"), "created")
	later := f.message("44")
	later["lastModifiedDateTime"] = f.now.Add(time.Second).Format(time.RFC3339Nano)
	f.notice(2, later, "created")
	good := f.message("43")
	good["chatId"] = "second"
	f.notice(3, good, "created")
	f.expect("held", 2, 0, 1, 0, 0)
	for range 3 {
		f.now = f.now.Add(3 * time.Hour)
		f.restart()
		f.expect("still held", 2, 0, 1, 0, 0)
	}
	for _, m := range f.sent {
		if strings.Contains(m["text"].(string), "/44]") {
			t.Fatal("a later message went first")
		}
	}
	if log := f.log.String(); strings.Contains(log, "dropped") || strings.Count(log, "Teams chat waits behind a draft") != 1 {
		t.Fatalf("log %s", log)
	}
	f.sent, f.delivery = nil, nil
	f.expect("the draft is gone", 0, 0, 0, 0, 0)
	if len(f.sent) != 2 || !strings.Contains(f.sent[0]["text"].(string), "/42]") || !strings.Contains(f.sent[1]["text"].(string), "/44]") {
		t.Fatalf("delivered %d messages", len(f.sent))
	}
	f.expect("next read", 0, 0, 0, 0, 0)
	if len(f.sent) != 2 {
		t.Fatal("delivered twice")
	}
}

// The same word can come late, on the receipt. By then the reader has moved
// on, and a message found in the chat's history has no row at the ingress.
func TestHeldAfterAWait(t *testing.T) {
	for _, from := range []string{"notice", "history"} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.delivery, f.receipt = taken, running
			first := f.message("42")
			next := f.message("43")
			next["lastModifiedDateTime"] = f.now.Add(time.Second).Format(time.RFC3339Nano)
			f.messages = []object{next, first}
			rows := 1
			if from == "notice" {
				f.notice(1, first, "created")
			} else {
				rows = 0
				f.now = f.now.Add(5 * time.Hour) // a gap makes the reader look
			}
			f.expect("gc at work", rows, 2, 0, 0, 0)
			if len(f.sent) != 2 {
				t.Fatalf("posted %d messages", len(f.sent))
			}
			f.receipt, f.delivery = concluded(held), held
			f.expect("held", rows, 0, 1, 0, 0)
			f.restart()
			f.sent, f.delivery = nil, nil
			f.expect("the draft is gone", 0, 0, 0, 0, 0)
			if len(f.sent) != 2 || !strings.Contains(f.sent[0]["text"].(string), "/42]") {
				t.Fatalf("delivered %d messages", len(f.sent))
			}
			f.expect("next read", 0, 0, 0, 0, 0)
			if len(f.sent) != 2 {
				t.Fatal("delivered twice")
			}
		})
	}
}

// A repeated or corrected message is two rows and one message in the chat's
// list. With fewer messages than rows, too, every row waits behind the draft.
func TestHeldChatKeepsEveryRow(t *testing.T) {
	type version struct {
		id     string
		second int
	}
	for name, rows := range map[string][]version{
		"three in five, one told three times": {{"42", 0}, {"42", 0}, {"42", 0}, {"43", 1}, {"44", 2}},
		"three in five, two edited once":      {{"42", 0}, {"42", 1}, {"43", 2}, {"43", 3}, {"44", 4}},
		"seven in nine, one told three times": {{"42", 0}, {"42", 0}, {"42", 0}, {"43", 1}, {"44", 2}, {"45", 3}, {"46", 4}, {"47", 5}, {"48", 6}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.delivery = held
			for i, v := range rows {
				m := f.message(v.id)
				m["lastModifiedDateTime"] = f.now.Add(time.Duration(v.second) * time.Second).Format(time.RFC3339Nano)
				f.notice(i+1, m, "created")
				// Graph lists each message once, as it stands now, newest first.
				f.messages = slices.DeleteFunc(f.messages, func(o object) bool { return o["id"] == v.id })
				f.messages = slices.Insert(f.messages, 0, m)
			}
			f.expect("a draft stands", len(rows), 0, 1, 0, 0)
			f.restart()
			f.expect("the draft still stands", len(rows), 0, 1, 0, 0)
			f.sent, f.delivery = nil, nil
			f.expect("the draft is gone", 0, 0, 0, 0, 0)
			var got []string
			for _, m := range f.sent {
				got = append(got, m["provider_message_id"].(string))
			}
			var want []string
			for _, v := range slices.Compact(rows) {
				at := f.now.Add(time.Duration(v.second) * time.Second).Format(time.RFC3339Nano)
				want = append(want, "teams:"+chat+"/"+v.id+"#"+at)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("handed over %v, want %v", got, want)
			}
		})
	}
}

// gc can say at once, in its answer to the POST, that a part of the text
// landed. A refusal is posted again after one second and after two more. This
// is none: a second POST would show the agent the text twice.
func TestPartialAtOnceIsNeverRepeated(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.delivery = ended("partial", member1("partial", 40))
	m := f.message("42")
	f.notice(1, m, "created")
	for second := range 4 {
		f.expect("second "+strconv.Itoa(second), 0, 0, 0, 1, 0)
		if len(f.sent) != 1 {
			t.Fatalf("second %d: posted %d times", second, len(f.sent))
		}
		f.now = f.now.Add(time.Second)
	}
	f.restart()
	f.notice(2, m, "created")
	f.expect("told again", 0, 0, 0, 1, 0)
	if log := f.log.String(); len(f.sent) != 1 || !strings.Contains(log, `"gc partial"`) || strings.Contains(log, "dropped") {
		t.Fatalf("posted %d times, log %s", len(f.sent), log)
	}
}

// Each answer of the agent comes back as a notice. Nobody lost anything by
// it, nor by a system event, so the status must not call them dropped.
func TestDroppedCountsOnlyLosses(t *testing.T) {
	for name, tc := range map[string]struct {
		answer  object
		dropped int
	}{
		"gc delivers": {delivered, 0},
		"gc fails":    {ended("failed", member1("failed", 0)), 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.delivery = tc.answer
			own := f.message("42")
			own["from"].(object)["user"].(object)["id"] = "self"
			f.notice(1, own, "created")
			event := f.message("43")
			event["messageType"] = "systemEventMessage"
			f.notice(2, event, "created")
			f.notice(3, f.message("44"), "created")
			f.expect("read", 0, 0, 0, 0, tc.dropped)
			f.restart()
			f.expect("after a restart", 0, 0, 0, 0, tc.dropped)
			if f.r.s.Drops["self"] != 1 || f.r.s.Drops["system event"] != 1 {
				t.Fatalf("the reader did not see both: %v", f.r.s.Drops)
			}
		})
	}
}

// A row that was checked once is not checked against the clock again. One that
// was never checked still is, and an item that failed its check stays out.
func TestKeptRowIsCheckedOnce(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.delivery = held
	item := f.notice(1, f.message("42"), "created")
	forged := f.notice(2, f.message("43"), "created")
	forged["clientState"] = "wrong"
	f.rows = f.rows[:1]
	f.rows[0]["payload"].(object)["value"] = []object{item, forged}
	f.expect("held", 1, 0, 1, 0, 1)
	f.now = f.now.Add(2 * time.Hour)
	f.restart()
	f.expect("tokens expired", 1, 0, 1, 0, 1)
	f.notice(2, f.message("44"), "created")
	f.rows[1]["payload"].(object)["validationTokens"] = []string{f.jwt(object{"exp": f.now.Add(-time.Second).Unix()})}
	f.expect("a new row with an old token", 1, 0, 1, 0, 2)
	f.delivery = nil
	f.sent = nil
	f.expect("the draft is gone", 0, 0, 0, 0, 2)
	if len(f.sent) != 1 || !strings.Contains(f.sent[0]["text"].(string), "/42]") || len(f.r.s.Checked) != 0 || len(f.r.s.Rejected) != 0 {
		t.Fatalf("delivered %d, checked %v, rejected %v", len(f.sent), f.r.s.Checked, f.r.s.Rejected)
	}
}

// A state file from before knows only the receipt.
func TestOlderStateResumesAReceipt(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.delivery, f.receipt = taken, running
	f.notice(1, f.message("42"), "created")
	f.fail = receipt
	if f.r.cycle(t.Context()) == nil {
		t.Fatal("expected an unavailable receipt")
	}
	data, err := os.ReadFile(f.r.path)
	must(t, err)
	var old map[string]any
	must(t, json.Unmarshal(data, &old))
	for _, field := range []string{"Waiting", "Kept", "Checked", "Unconfirmed"} {
		if _, ok := old[field]; !ok {
			t.Fatalf("no %s in the state", field)
		}
		delete(old, field)
	}
	data, err = json.Marshal(old)
	must(t, err)
	must(t, os.WriteFile(f.r.path, data, 0600))
	f.restart()
	f.fail = ""
	f.expect("gc at work", 1, 1, 0, 0, 0)
	for key, w := range f.r.s.Waiting {
		if w.Receipt != "receipt" || w.Chat != chat || !w.Modified.Equal(f.now) || !slices.Equal(w.Rows, []int64{1}) || !w.Since.Equal(f.now) {
			t.Fatalf("%s resumed as %+v", key, w)
		}
	}
	f.now = f.now.Add(maxWait)
	f.receipt = concluded(delivered)
	f.expect("gc finished", 0, 0, 0, 0, 0)
	if len(f.sent) != 1 {
		t.Fatalf("posted %d times", len(f.sent))
	}
}

// Such a file names no chat. Without a row the message cannot be read again,
// so the reader says that it did not arrive.
func TestOlderStateHeldWithoutARow(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.r.s.Results["old"], f.r.s.Order = pendingPrefix+"receipt", append(f.r.s.Order, "old")
	f.r.s.resume(f.now)
	f.receipt = concluded(held)
	f.expect("held", 0, 0, 0, 0, 1)
	if f.r.s.Drops["gc held"] != 1 {
		t.Fatalf("drops %v", f.r.s.Drops)
	}
}

// The history of results is bounded. A message that waits outlives it.
func TestWaitingOutlivesTheHistory(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.delivery, f.receipt = taken, running
	f.notice(1, f.message("42"), "created")
	f.expect("gc at work", 1, 1, 0, 0, 0)
	first := f.r.s.Order[0]
	for i := range maxVersions - 1 {
		id := strconv.Itoa(i)
		f.r.s.Order = append(f.r.s.Order, id)
		f.r.s.Results[id] = "delivered"
	}
	must(t, f.r.remember("latest", "delivered"))
	if _, ok := f.r.s.Results[first]; ok {
		t.Fatal("the history did not retire the first result")
	}
	f.notice(2, f.message("42"), "created")
	f.expect("still at work", 2, 1, 0, 0, 0)
	f.receipt = concluded(delivered)
	f.expect("gc finished", 0, 0, 0, 0, 0)
	if len(f.sent) != 1 {
		t.Fatalf("posted %d times", len(f.sent))
	}
}

// The reader comes back within a minute while something is unfinished.
func TestUnfinishedWorkComesBackSoon(t *testing.T) {
	for want, s := range map[time.Duration][]Status{
		5 * time.Minute:  {{}, {Unconfirmed: 3, Rejected: 2}},
		30 * time.Second: {{Waiting: 1}, {Kept: 1}, {Stalled: true}},
	} {
		if !slices.ContainsFunc(s, func(s Status) bool { return s.pause() == want }) || slices.ContainsFunc(s, func(s Status) bool { return s.pause() != want }) {
			t.Errorf("pause %v: %+v", want, s)
		}
	}
}
