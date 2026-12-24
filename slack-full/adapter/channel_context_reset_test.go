package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// channel_context_reset_test.go — the channel path's context record follows
// the contexts of the sessions gc names in its receipts: a handoff, a reset,
// a pending reset, a shrunk context or the context-reset verb drops the
// record, the thread cursor, the once-per-channel how-to and the
// once-per-thread parent lines; a failed read or an unknown session quotes;
// a session's own post counts as delivered; a thread whose every prior was
// delivered carries no preamble.

// fakeMarks serves context marks per session to a tracker.
type fakeMarks struct {
	mu    sync.Mutex
	marks map[string]companySessionContextRead
	fail  bool
}

func (f *fakeMarks) set(session string, r companySessionContextRead) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.marks == nil {
		f.marks = make(map[string]companySessionContextRead)
	}
	r.ID = session
	f.marks[session] = r
}

func (f *fakeMarks) read(session string) (companySessionContextRead, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return companySessionContextRead{}, errors.New("gc unreachable")
	}
	r, ok := f.marks[session]
	if !ok {
		return companySessionContextRead{}, errors.New("no such session")
	}
	return r, nil
}

func newTestChannelContext(marks *fakeMarks) (*channelContextTracker, *threadContextCache, *oncePerChannel) {
	threads, help := newThreadContextCache(), newOncePerChannel()
	return newChannelContextTracker(marks.read, threads, help), threads, help
}

// TestChannelContextResetDropsRecordOnce — each reset cause drops the
// channel audience's record, its thread cursor, its how-to mark and its
// parent marks; a resume that keeps the marks keeps them all.
func TestChannelContextResetDropsRecordOnce(t *testing.T) {
	pct := func(n int) *int { return &n }
	base := companySessionContextRead{SessionKey: "k1", Epoch: "1", ContextPct: pct(40)}
	cases := []struct {
		name  string
		reset func(tr *channelContextTracker, m *fakeMarks)
		drop  bool
	}{
		{"handoff", func(tr *channelContextTracker, m *fakeMarks) {
			m.set("s1", companySessionContextRead{SessionKey: "k2", Epoch: "2"})
		}, true},
		{"reset pending", func(tr *channelContextTracker, m *fakeMarks) {
			m.set("s1", companySessionContextRead{SessionKey: "k1", Epoch: "1", ResetPending: true})
		}, true},
		{"context shrank", func(tr *channelContextTracker, m *fakeMarks) {
			m.set("s1", companySessionContextRead{SessionKey: "k1", Epoch: "1", ContextPct: pct(9)})
		}, true},
		{"context-reset verb", func(tr *channelContextTracker, m *fakeMarks) {
			if n := tr.dropSession("s1"); n != 1 {
				panic("verb matched no session")
			}
		}, true},
		{"resume keeps the context", func(tr *channelContextTracker, m *fakeMarks) {
			m.set("s1", companySessionContextRead{SessionKey: "k1", Epoch: "1", ContextPct: pct(60)})
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			marks := &fakeMarks{}
			marks.set("s1", base)
			tr, threads, help := newTestChannelContext(marks)
			cfg := config{threadContextCache: threads}
			tr.settle(channelContextView{channel: "C1"}, []string{"s1"}, "")
			view := tr.observe("", "C1", "")
			if !view.ok {
				t.Fatal("view not ok with a known session")
			}
			tr.settle(view, nil, "T1", "100.000001")
			threads.markDelivered("", "C1", "T1", "100.000002")
			if !help.first("C1") {
				t.Fatal("how-to already claimed")
			}
			tc.reset(tr, marks)
			view = tr.observe("", "C1", "")
			if !view.ok {
				t.Fatal("view not ok after the reset cause")
			}
			if tc.name == "reset pending" {
				// Still pending at the next render: which context gets it
				// is unknown, so it drops again.
				tr.settle(view, nil, "T1", "100.000001")
				threads.markDelivered("", "C1", "T1", "100.000002")
				help.first("C1")
				view = tr.observe("", "C1", "")
			}
			kept := tr.delivered(cfg, view, "100.000001")
			cursor := tr.sinceTS(cfg, view, "T1") != ""
			parent := tr.parentShown(view, "T1")
			helpRearmed := help.first("C1")
			if kept == tc.drop || cursor == tc.drop || parent == tc.drop || helpRearmed != tc.drop {
				t.Errorf("after %s: record kept %v, cursor kept %v, parent kept %v, how-to re-armed %v; want drop=%v",
					tc.name, kept, cursor, parent, helpRearmed, tc.drop)
			}
		})
	}
}

// TestChannelContextUnknownOrUnreadableQuotes — with no session known for the
// audience, or a failed read, the view counts nothing and has no cursor.
func TestChannelContextUnknownOrUnreadableQuotes(t *testing.T) {
	marks := &fakeMarks{}
	marks.set("s1", companySessionContextRead{SessionKey: "k1", Epoch: "1"})
	tr, threads, _ := newTestChannelContext(marks)
	cfg := config{threadContextCache: threads, deliveredIDs: newDeliveredIDs()}
	cfg.deliveredIDs.record("", "C1", "100.000001")
	threads.markDelivered("", "C1", "T1", "100.000002")
	if view := tr.observe("", "C1", ""); view.ok || tr.delivered(cfg, view, "100.000001") || tr.sinceTS(cfg, view, "T1") != "" {
		t.Errorf("no known session: view %+v should quote", view)
	}
	tr.settle(channelContextView{channel: "C1"}, []string{"s1"}, "")
	view := tr.observe("", "C1", "")
	tr.settle(view, nil, "", "100.000001")
	marks.mu.Lock()
	marks.fail = true
	marks.mu.Unlock()
	if view := tr.observe("", "C1", ""); view.ok || tr.delivered(cfg, view, "100.000001") || tr.sinceTS(cfg, view, "T1") != "" {
		t.Errorf("failed read: view %+v should quote", view)
	}
	// A handle's audience reaches the session its alias names.
	marks.mu.Lock()
	marks.fail = false
	marks.mu.Unlock()
	if view := tr.observe("mayor", "C1", "s1"); !view.ok {
		t.Error("alias audience with a readable session should be ok")
	}
}

// TestChannelContextSettleOnlyIntoTheSameRecord — a delivery rendered before
// a reset records nothing into the record that replaced it, and a change in
// the sessions gc names starts a new record.
func TestChannelContextSettleOnlyIntoTheSameRecord(t *testing.T) {
	marks := &fakeMarks{}
	marks.set("s1", companySessionContextRead{SessionKey: "k1", Epoch: "1"})
	marks.set("s2", companySessionContextRead{SessionKey: "k9", Epoch: "1"})
	tr, threads, _ := newTestChannelContext(marks)
	cfg := config{threadContextCache: threads}
	tr.settle(channelContextView{channel: "C1"}, []string{"s1"}, "")
	stale := tr.observe("", "C1", "")
	marks.set("s1", companySessionContextRead{SessionKey: "k2", Epoch: "2"})
	fresh := tr.observe("", "C1", "")
	tr.settle(stale, nil, "T1", "100.000001")
	if tr.delivered(cfg, fresh, "100.000001") || tr.parentShown(fresh, "T1") {
		t.Error("a delivery rendered before the reset settled into the new record")
	}
	tr.settle(fresh, nil, "", "100.000002")
	tr.settle(channelContextView{channel: "C1"}, []string{"s1", "s2"}, "")
	if view := tr.observe("", "C1", ""); tr.delivered(cfg, view, "100.000002") {
		t.Error("a new session set kept the old record")
	}
}

// TestChannelContextOwnPostCounts — a post by a session that receives the
// channel's deliveries counts as delivered to the channel audience; a post by
// a session the channel's receipts never named does not.
func TestChannelContextOwnPostCounts(t *testing.T) {
	marks := &fakeMarks{}
	marks.set("s1", companySessionContextRead{SessionKey: "k1", Epoch: "1"})
	tr, threads, _ := newTestChannelContext(marks)
	cfg := config{threadContextCache: threads}
	tr.settle(channelContextView{channel: "C1"}, []string{"s1"}, "")
	view := tr.observe("", "C1", "")
	tr.recordOwnPost("s1", "C1", "100.000005")
	tr.recordOwnPost("s-other", "C1", "100.000006")
	if !tr.delivered(cfg, view, "100.000005") {
		t.Error("the receiving session's own post was not counted")
	}
	if tr.delivered(cfg, view, "100.000006") {
		t.Error("a post by an unknown session was counted")
	}
}

// channelContextE2E drives the channel path through processSlackEvent with a
// Slack stub serving one thread and a gc stub whose receipts name one
// session, and returns each delivered text.
type channelContextE2E struct {
	t       *testing.T
	cfg     config
	marks   *fakeMarks
	mu      sync.Mutex
	replies []slackThreadMessage
	texts   []string
}

func newChannelContextE2E(t *testing.T) *channelContextE2E {
	e := &channelContextE2E{t: t, marks: &fakeMarks{}}
	e.marks.set("s-main", companySessionContextRead{SessionKey: "k1", Epoch: "1"})
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		resp := slackConversationsRepliesResp{OK: true, Messages: append([]slackThreadMessage(nil), e.replies...)}
		e.mu.Unlock()
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(slack.Close)
	prev := slackAPIBase
	slackAPIBase = slack.URL
	t.Cleanup(func() { slackAPIBase = prev })
	gc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var env struct {
			Message externalInboundMessage `json:"message"`
		}
		if json.Unmarshal(body, &env) == nil && env.Message.ProviderMessageID != "" {
			e.mu.Lock()
			e.texts = append(e.texts, env.Message.Text)
			e.mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"TargetSessionID":"s-main","delivery":{"status":"delivered"}}`)
	}))
	t.Cleanup(gc.Close)
	threads := newThreadContextCache()
	help := newOncePerChannel()
	e.cfg = config{
		gcAPIBase: gc.URL, cityName: "test-city", provider: "slack", accountID: "T1", handlePrefix: "@",
		slackBotToken: "xoxb-fake", slackThreadContextLimit: 20, threadContextCache: threads,
		dispatchSem: defaultTestDispatchSem, deliveredIDs: newDeliveredIDs(), replyHelp: help,
		channelContext: newChannelContextTracker(e.marks.read, threads, help),
	}
	return e
}

func (e *channelContextE2E) post(ts, threadTS, user, text string) string {
	e.t.Helper()
	m := slackThreadMessage{User: user, Text: text, TS: ts}
	e.mu.Lock()
	if threadTS != "" {
		e.replies = append(e.replies, m)
	}
	before := len(e.texts)
	e.mu.Unlock()
	ev, _ := json.Marshal(slackMessageEvent{Type: "message", Channel: "C1", User: user, TS: ts, ThreadTS: threadTS, Text: text})
	processSlackEvent(e.cfg, newTestHandleAliasRegistry(e.t), nil, nil, nil, nil, slackEventEnvelope{Type: "event_callback", Event: ev}, func() {})
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.texts) != before+1 {
		e.t.Fatalf("message %s: %d deliveries, want 1", ts, len(e.texts)-before)
	}
	return e.texts[len(e.texts)-1]
}

// TestChannelContextHandoffQuotesThreadOnce — the main session's thread
// replies against its context: its own post counts as delivered (P3), a
// thread whose every prior it had carries no preamble (P5), the anchor names
// the parent once per thread (P4); after a handoff between the post and the
// next reply, that reply quotes the whole thread, own post included, once,
// and the reply after it quotes nothing again.
func TestChannelContextHandoffQuotesThreadOnce(t *testing.T) {
	e := newChannelContextE2E(t)
	root := "300.000001"
	e.post("299.000001", "", "U_BOB", "morning")
	e.mu.Lock()
	e.replies = []slackThreadMessage{{User: "U_ALICE", Text: "the plan", TS: root}}
	e.mu.Unlock()
	e.post(root, "", "U_ALICE", "the plan")
	// The session answers in the thread; the adapter posted it for the
	// session gc named.
	e.mu.Lock()
	e.replies = append(e.replies, slackThreadMessage{User: "U_SELF", Text: "my long answer", TS: "300.000002"})
	e.mu.Unlock()
	e.cfg.channelContext.recordOwnPost("s-main", "C1", "300.000002")

	withParent := "[reply in thread " + root + "; parent @U_ALICE: \"the plan\"]\n"
	bare := "[reply in thread " + root + "]\n"

	first := e.post("300.000003", root, "U_BOB", "first reply")
	if !strings.HasPrefix(first, withParent) || strings.Contains(first, "Thread context") || strings.Contains(first, "my long answer") {
		t.Errorf("first reply: want the parent in the anchor, no preamble, own post not quoted:\n%s", first)
	}
	second := e.post("300.000004", root, "U_BOB", "second reply")
	if !strings.HasPrefix(second, bare) || strings.Contains(second, "Thread context") {
		t.Errorf("second reply: want a bare anchor and no preamble:\n%s", second)
	}

	e.marks.set("s-main", companySessionContextRead{SessionKey: "k2", Epoch: "2"})
	third := e.post("300.000005", root, "U_BOB", "third reply")
	if !strings.HasPrefix(third, bare) {
		t.Errorf("after the handoff the parent is quoted, so the anchor is bare:\n%s", third)
	}
	for _, want := range []string{"@U_ALICE: the plan", "my long answer", "first reply", "second reply"} {
		if !strings.Contains(third, want) {
			t.Errorf("after the handoff the reply should quote %q:\n%s", want, third)
		}
	}
	fourth := e.post("300.000006", root, "U_BOB", "fourth reply")
	if !strings.HasPrefix(fourth, bare) || strings.Contains(fourth, "Thread context") {
		t.Errorf("the reply after the re-quote should quote nothing:\n%s", fourth)
	}

	// gc cannot say which context the session holds: quote the thread
	// whole, the thread cursor ignored.
	e.marks.mu.Lock()
	e.marks.fail = true
	e.marks.mu.Unlock()
	fifth := e.post("300.000007", root, "U_BOB", "fifth reply")
	for _, want := range []string{"@U_ALICE: the plan", "my long answer", "first reply", "fourth reply"} {
		if !strings.Contains(fifth, want) {
			t.Errorf("a failed context read should quote %q:\n%s", want, fifth)
		}
	}
}

// TestPublishCountsOwnPostForChannelContext — the adapter's publish hook
// (recordDeliveredPublish, for every confirmed session post) feeds the
// session's own post into the channel's context record.
func TestPublishCountsOwnPostForChannelContext(t *testing.T) {
	marks := &fakeMarks{}
	marks.set("s1", companySessionContextRead{SessionKey: "k1", Epoch: "1"})
	tr, threads, _ := newTestChannelContext(marks)
	cfg := config{threadContextCache: threads, channelContext: tr}
	tr.settle(channelContextView{channel: "C1"}, []string{"s1"}, "")
	view := tr.observe("", "C1", "")
	recordDeliveredPublish(cfg, "C1", "100.000001", "100.000009", "s1")
	if !tr.delivered(cfg, view, "100.000009") {
		t.Error("a published post of the channel's session was not counted as delivered")
	}
}

// TestContextResetVerbDropsChannelContext — `gc slack context-reset` drops
// the calling session's channel-path context too, by its gc id.
func TestContextResetVerbDropsChannelContext(t *testing.T) {
	marks := &fakeMarks{}
	marks.set("s1", companySessionContextRead{SessionKey: "k1", Epoch: "1"})
	tr, _, _ := newTestChannelContext(marks)
	tr.settle(channelContextView{channel: "C1"}, []string{"s1"}, "")
	tr.observe("", "C1", "")
	rec := httptest.NewRecorder()
	handleContextReset(config{channelContext: tr})(rec, httptest.NewRequest(http.MethodPost, "/internal/session/context-reset", strings.NewReader(`{"session_id":"s1"}`)))
	var resp contextResetResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.OK || resp.Channel != 1 {
		t.Fatalf("context-reset response %q: %v", rec.Body.String(), err)
	}
}

// TestChannelContextOwnPostOnlyForTheWholeAudience — a session's own post
// counts as delivered only where that session is the channel's whole
// audience: not when gc names two sessions for the channel, and not when a
// mention-only session in the room gets the channel's preamble.
func TestChannelContextOwnPostOnlyForTheWholeAudience(t *testing.T) {
	marks := &fakeMarks{}
	marks.set("s1", companySessionContextRead{SessionKey: "k1", Epoch: "1"})
	marks.set("s2", companySessionContextRead{SessionKey: "k2", Epoch: "1"})
	tr, threads, _ := newTestChannelContext(marks)
	cfg := config{threadContextCache: threads, channelContext: tr}
	tr.settle(channelContextView{channel: "C1"}, []string{"s1", "s2"}, "")
	view := tr.observe("", "C1", "")
	recordDeliveredPublish(cfg, "C1", "100.000001", "100.000009", "s1")
	if tr.delivered(cfg, view, "100.000009") {
		t.Error("a post of one of two sessions was counted for both")
	}

	reg, err := newMentionOnlyRegistry(filepath.Join(t.TempDir(), "mention_only.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Set("C2", mentionOnlyBinding{SessionID: "s-quiet"}); err != nil {
		t.Fatal(err)
	}
	cfg.mentionOnly = reg
	tr.settle(channelContextView{channel: "C2"}, []string{"s1"}, "")
	view = tr.observe("", "C2", "")
	recordDeliveredPublish(cfg, "C2", "100.000001", "100.000010", "s1")
	if tr.delivered(cfg, view, "100.000010") {
		t.Error("a post was counted for a room whose mention-only session never saw it")
	}
}

// TestChannelContextBudgetKeepsTheParentVisible — when the reminder budget
// drops the quoted parent of a long thread (the whole-thread quote after a
// handoff is the largest), the anchor carries the parent line, and the
// parent is not recorded as shown, so the next reply shows it again.
func TestChannelContextBudgetKeepsTheParentVisible(t *testing.T) {
	e := newChannelContextE2E(t)
	e.cfg.reminderTextBudget = 1500
	root := "300.000001"
	e.post("299.000001", "", "U_BOB", "morning")
	e.mu.Lock()
	e.replies = []slackThreadMessage{{User: "U_ALICE", Text: "the plan", TS: root}}
	e.mu.Unlock()
	e.post(root, "", "U_ALICE", "the plan")
	long := strings.Repeat("a long reply line ", 12)
	for i := 0; i < 10; i++ {
		e.post("300.0000"+string(rune('1'+i/10))+string(rune('0'+i%10)), root, "U_BOB", long)
	}
	e.marks.set("s-main", companySessionContextRead{SessionKey: "k2", Epoch: "2"})
	after := e.post("300.000050", root, "U_BOB", "after the handoff")
	if !strings.Contains(after, "the plan") {
		t.Errorf("after the handoff the parent is in neither the anchor nor the quote:\n%s", after)
	}
	next := e.post("300.000051", root, "U_BOB", "the reply after")
	if !strings.Contains(next, "the plan") {
		t.Errorf("a parent the budget dropped was recorded as shown:\n%s", next)
	}
}

// TestChannelContextClippedRootShownOnce — a root longer than the reminder
// budget is clipped, not dropped: it was shown, so after a handoff it is
// quoted (clipped) once and the next reply carries neither it nor the
// parent line.
func TestChannelContextClippedRootShownOnce(t *testing.T) {
	e := newChannelContextE2E(t)
	e.cfg.reminderTextBudget = 1500
	root := "300.000001"
	long := strings.Repeat("x", 2000)
	e.post("299.000001", "", "U_BOB", "morning")
	e.mu.Lock()
	e.replies = []slackThreadMessage{{User: "U_ALICE", Text: long, TS: root}}
	e.mu.Unlock()
	e.post(root, "", "U_ALICE", long)
	e.marks.set("s-main", companySessionContextRead{SessionKey: "k2", Epoch: "2"})
	first := e.post("300.000002", root, "U_BOB", "first after the handoff")
	if !strings.Contains(first, "[truncated]") {
		t.Fatalf("the first reply after the handoff should quote the clipped root:\n%s", first)
	}
	next := e.post("300.000003", root, "U_BOB", "the reply after")
	if strings.Contains(next, "[truncated]") || strings.Contains(next, "parent @") {
		t.Errorf("a clipped root was shown once; the next reply should carry neither it nor the parent:\n%s", next)
	}
}

// TestRootQuoteKeptMatchesTheWholeLine — the root counts as kept only as a
// whole line or as its own clipped head, never because a later line begins
// with the same words.
func TestRootQuoteKeptMatchesTheWholeLine(t *testing.T) {
	preamble := "Thread context (2 earlier messages):\n@U_ALICE: ship it\n@U_ALICE: ship it after the freeze\n\n---\n\n"
	for composed, want := range map[string]bool{
		"[reply in thread 1.0]\n" + preamble + "body":                                                                 true,
		"[reply in thread 1.0]\n[1 omitted — thread context over budget]\n@U_ALICE: ship it after the freeze\n\nbody": false,
		"[reply in thread 1.0]\n@U_ALICE: sh… [truncated]\nbody":                                                      true,
	} {
		if got := rootQuoteKept(composed, preamble); got != want {
			t.Errorf("rootQuoteKept(%q) = %v, want %v", composed, got, want)
		}
	}
}
