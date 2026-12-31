package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Who may take a thread, who may give one away, and what a line does when the
// seat that took its thread cannot get it.

// offTheRoster leaves riley to Slack's member list, as in a room whose roster
// names fewer seats than its channel has. riley is bound for the room.
func offTheRoster(df *companyDirectoryFile, _ *companyBindingsFile) {
	df.Rooms[0].Members, df.Rooms[0].MentionWake = []string{"ollie", "sam"}, []string{"ollie", "sam"}
}

type memberAnswer func() (map[string]bool, bool)

func slackIsSilent() (map[string]bool, bool) { return nil, false }

func inChannel(bots ...string) memberAnswer {
	return func() (map[string]bool, bool) {
		members := map[string]bool{botOllie: true, botSam: true}
		for _, bot := range bots {
			members[bot] = true
		}
		return members, true
	}
}

// slackMembers answers for Slack who is in the channel and counts the questions.
type slackMembers struct {
	mu      sync.Mutex
	answers []memberAnswer // one for each question, the last one for all that follow
	asked   int
	short   int // the questions with a limit in all
}

func (m *slackMembers) questions() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.asked
}

// wantOneLook checks that Slack was asked once, and whether that look had to end
// within companyChannelMembersMaxWait.
func (m *slackMembers) wantOneLook(t *testing.T, who string, short bool) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.asked != 1 || (m.short == 1) != short {
		t.Errorf("%s: %d looks, %d of them short, want one, short %t", who, m.asked, m.short, short)
	}
}

// slackSays sets Slack's answers from here on. The kept member list goes.
func (r *handOverRoom) slackSays(answers ...memberAnswer) *slackMembers {
	m := &slackMembers{answers: answers}
	r.gw.channelMembersMu.Lock()
	r.gw.channelMembersCache = make(map[string]channelMemberSet)
	r.gw.channelMembersMu.Unlock()
	r.gw.channelMembersProbe = func(ctx context.Context, _ string) (map[string]bool, bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.asked++
		if end, limited := ctx.Deadline(); limited && time.Until(end) <= companyChannelMembersMaxWait {
			m.short++
		}
		return m.answers[min(m.asked, len(m.answers))-1]()
	}
	return m
}

// rebind changes the room's bindings under the running adapter.
func (r *handOverRoom) rebind(t *testing.T, change func(*companyBindingsFile)) {
	t.Helper()
	change(&r.bf)
	if err := os.WriteFile(r.bindPath, marshalBindings(t, r.bf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.bindStore.StageReload(r.bindPath, r.dirStore.Snapshot()); err != nil {
		t.Fatal(err)
	}
}

func rileyUnbound(bf *companyBindingsFile) {
	bf.Bindings = slices.DeleteFunc(slices.Clone(bf.Bindings), func(b CompanyBinding) bool { return b.Agent == "riley" })
}

func rileyInAnotherCity(bf *companyBindingsFile) {
	bf.Bindings = slices.Clone(bf.Bindings)
	for i := range bf.Bindings {
		if bf.Bindings[i].Agent == "riley" {
			bf.Bindings[i].City = "other-city"
		}
	}
}

func (r *handOverRoom) mustRefuse(t *testing.T, session, to, says string) {
	t.Helper()
	status, answer := r.handOver(t, threadHandOverRequest{Session: session, To: to})
	reason, _ := answer["error"].(string)
	if status < 400 || status >= 500 || !strings.Contains(reason, says) {
		t.Errorf("hand-over from %s to %s: status %d, %v, want a refusal with %q", session, to, status, answer, says)
	}
}

// A seat the roster lacks takes and leaves a thread by Slack's member list.
func TestThreadHandOver_SeatTheRosterLacks(t *testing.T) {
	r := newHandOverRoom(t, offTheRoster)
	r.slackSays(slackIsSilent)
	r.mustRefuse(t, "ollie-main", "riley", "Slack did not say")
	r.slackSays(inChannel(botRiley))
	r.mustHandOver(t, "ollie-main", "riley")
	wantWoken(t, r.says(t, "any update?"), "riley-main")

	// A seat that cannot get the line must not cost the person an answer.
	r.slackSays(slackIsSilent)
	wantWoken(t, r.says(t, "Slack does not say who is here"), "ollie-main")
	r.mustRefuse(t, "ollie-main", "sam", "Slack did not say")
	r.slackSays(inChannel(botRiley))
	if answer := r.mustHandOver(t, "riley-main", "ollie"); answer["from"] != "riley" {
		t.Errorf("answer = %v, want from riley", answer)
	}
	wantWoken(t, r.says(t, "and back"), "ollie-main")
}

// The kept member list is up to five minutes old. A bot that Slack no longer
// names must not get the line, nor keep the thread's other readers from it.
func TestThreadHandOver_TheTakersBotLeavesRightAfter(t *testing.T) {
	r := newHandOverRoom(t, offTheRoster)
	r.slackSays(inChannel(botRiley), inChannel())
	r.mustHandOver(t, "ollie-main", "riley")
	wantWoken(t, r.says(t, "any update?"), "ollie-main")
	r.mustHandOver(t, "ollie-main", "sam")
	wantWoken(t, r.says(t, "and now?"), "sam-main")
}

// The delivery, the mention-only road and the arrival reaction go by one answer.
// The mention-only session is the thread's only other reader here: if its road
// got another answer than the delivery, nobody would hear the line.
func TestThreadHandOver_OneAnswerForEachLine(t *testing.T) {
	start := func(t *testing.T) *handOverRoom {
		r := newHandOverRoom(t, func(df *companyDirectoryFile, bf *companyBindingsFile) {
			offTheRoster(df, bf)
			df.Rooms[0].AmbientWake = nil
		})
		withMentionOnlyLane(t, r.companyHarness, outsiderBinding())
		r.gw.cfg.ownThreads.record(testChannelID, handOverRoot, "outsider-session")
		captureArrivalInputs(t, &r.gw.cfg)
		r.slackSays(inChannel(botRiley))
		wantWoken(t, r.says(t, "<@"+botSam+"> please"), "outsider-session", "sam-main")
		r.mustHandOver(t, "sam-main", "riley")
		return r
	}
	for name, tc := range map[string]struct {
		answers []memberAnswer
		want    string
	}{
		"a lookup fails and the next one answers": {[]memberAnswer{slackIsSilent, inChannel(botRiley)}, "outsider-session"},
		"a lookup answers and the next one fails": {[]memberAnswer{inChannel(botRiley), slackIsSilent}, "riley-main"},
	} {
		t.Run(name, func(t *testing.T) {
			r := start(t)
			slack := r.slackSays(tc.answers...)
			wantWoken(t, r.says(t, "any update?"), tc.want)
			if n := slack.questions(); n != 1 {
				t.Errorf("Slack was asked %d times for one line, want once", n)
			}
		})
	}
	// The process ends when the delivery is through and the mention-only road has
	// not begun. The next process takes the line up by the answer it had.
	t.Run("over a restart", func(t *testing.T) {
		r := start(t)
		r.slackSays(slackIsSilent)
		r.gw.mentionOnlyLaneStart = func() bool { return false }
		wantWoken(t, r.says(t, "any update?"))
		bindings, ownThreads := r.gw.cfg.mentionOnly, r.gw.cfg.ownThreads
		r.reopen(t, r.gc.server.URL, 4)
		r.arm()
		withMentionOnlyLane(t, r.companyHarness)
		r.gw.cfg.mentionOnly, r.gw.cfg.ownThreads = bindings, ownThreads
		r.slackSays(inChannel(botRiley))
		before := len(r.gc.sessionCalls())
		r.gw.replayMentionOnlyPending()
		r.wait()
		lane, other := mentionOnlyInjections(r.gc.sessionCalls()[before:])
		if len(lane["outsider-session"]) != 1 || len(other) != 0 {
			t.Errorf("after the restart: mention-only %v, others %v, want the line for outsider-session", lane, other)
		}
	})
}

// A line that others can get in the taker's place must not keep them waiting for a
// long member list. When it can wake nobody else, a look cut short would lose it.
// The delivery and the mention-only road find the same, whichever asks first. No
// line waits for the command's own look.
func TestThreadHandOver_WhichLookIsAShortOne(t *testing.T) {
	outsider := func(t *testing.T, r *handOverRoom) { withMentionOnlyLane(t, r.companyHarness, outsiderBinding()) }
	for _, tc := range []struct {
		name  string
		room  func(*companyDirectoryFile)
		setUp func(*testing.T, *handOverRoom)
		text  string
		short bool
	}{
		{name: "nobody else"},
		{name: "a configured reader", short: true, room: func(df *companyDirectoryFile) { df.Rooms[0].AmbientWake = []string{"ollie"} }},
		{name: "a participant on the roster", short: true, setUp: func(t *testing.T, r *handOverRoom) {
			r.woken(t, botEvent("B0OLLIE", botOllie, "A0AAAAAA1", r.nextTS(), handOverRoot, "on it", nil))
		}},
		{name: "a participant that the roster lacks", room: func(df *companyDirectoryFile) {
			df.Rooms[0].Members, df.Rooms[0].MentionWake = []string{"sam"}, []string{"sam"}
		}, setUp: func(t *testing.T, r *handOverRoom) {
			r.woken(t, botEvent("B0OLLIE", botOllie, "A0AAAAAA1", r.nextTS(), handOverRoot, "on it", nil))
		}},
		{name: "a mention-only session that posted there", short: true, setUp: func(t *testing.T, r *handOverRoom) {
			outsider(t, r)
			r.gw.cfg.ownThreads.record(testChannelID, handOverRoot, "outsider-session")
		}},
		{name: "a mention-only session that posted elsewhere", setUp: func(t *testing.T, r *handOverRoom) {
			outsider(t, r)
			r.gw.cfg.ownThreads.record(testChannelID, "1600000000.000001", "outsider-session")
		}},
		{name: "a mention-only session by its handle", short: true, setUp: outsider, text: "@outsider: and you?"},
		{name: "a mention-only session by a tag of the switchboard", short: true, setUp: func(t *testing.T, r *handOverRoom) {
			outsider(t, r)
			r.gw.cfg.companySelfBotUserID = companyMOBotUserID
		}, text: "<@" + companyMOBotUserID + "> any update?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHandOverRoom(t, func(df *companyDirectoryFile, bf *companyBindingsFile) {
				offTheRoster(df, bf)
				df.Rooms[0].AmbientWake = nil
				if tc.room != nil {
					tc.room(df)
				}
			})
			wantWoken(t, r.says(t, "<@"+botSam+"> please"), "sam-main")
			command := r.slackSays(inChannel(botRiley))
			r.mustHandOver(t, "sam-main", "riley")
			command.wantOneLook(t, "the command", false)
			if tc.setUp != nil {
				tc.setUp(t, r)
			}

			line := humanMessage(r.nextTS(), tc.text)
			if tc.text == "" {
				line.Text = "any update?"
			}
			line.ThreadTS = handOverRoot
			road := r.slackSays(inChannel(botRiley))
			if _, handedOver := r.gw.outsidersAfterHandOver(testTeamID, line, nil); !handedOver {
				t.Error("the mention-only road does not know that the thread was handed over")
			}
			road.wantOneLook(t, "the mention-only road", tc.short)

			line.TS = r.nextTS()
			r.gw.mentionOnlyLaneStart = func() bool { return false }
			delivery := r.slackSays(inChannel(botRiley))
			wantWoken(t, r.woken(t, line), "riley-main")
			delivery.wantOneLook(t, "the delivery", tc.short)
		})
	}
}

// The first hand-over of a thread needs a sign that the caller holds it.
func TestThreadHandOver_TheFirstNeedsASign(t *testing.T) {
	for name, sign := range map[string]func(*testing.T, *handOverRoom){
		"it posted there": func(t *testing.T, r *handOverRoom) {
			r.woken(t, botEvent("B0SAM", botSam, "A0AAAAAA3", r.nextTS(), handOverRoot, "I looked at it", nil))
		},
		"it was woken there": func(t *testing.T, r *handOverRoom) {
			wantWoken(t, r.says(t, "<@"+botSam+"> please"), "sam-main")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newHandOverRoom(t, nil)
			r.mustRefuse(t, "sam-main", "riley", "nothing shows that sam holds")
			wantWoken(t, r.says(t, "any update?"), "ollie-main")
			sign(t, r)
			r.mustHandOver(t, "sam-main", "riley")
			wantWoken(t, r.says(t, "any update now?"), "riley-main")
		})
	}
	// The hand-over is on record itself: the seat that took a thread can give it
	// back when the thread's messages are no longer kept.
	t.Run("it took the thread", func(t *testing.T) {
		r := newHandOverRoom(t, nil)
		r.mustHandOver(t, "ollie-main", "riley")
		if err := os.Remove(r.receipts.pathForID(receiptID(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: handOverRoot}))); err != nil {
			t.Fatal(err)
		}
		r.mustHandOver(t, "riley-main", "ollie")
	})
}

// A seat known by its direct-message binding alone would be woken, but
// reply-current refuses its answer. The whole way with the pack's own commands:
// refused, bound, handed over, woken, answered.
func TestThreadHandOver_TheTakerCanAnswer(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required to run the real commands")
	}
	type post struct{ token, thread, text string }
	posts := make(chan post, 4)
	slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(req.URL.Path, "/chat.postMessage") {
			var body struct {
				ThreadTS string `json:"thread_ts"`
				Text     string `json:"text"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Errorf("decode post: %v", err)
			}
			posts <- post{strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "), body.ThreadTS, body.Text}
		}
		_, _ = w.Write([]byte(`{"ok":true,"ts":"1700000099.000001"}`))
	}))
	t.Cleanup(slack.Close)

	r := newHandOverRoom(t, func(df *companyDirectoryFile, bf *companyBindingsFile) {
		offTheRoster(df, bf)
		rileyUnbound(bf)
	})
	r.gw.dmBindStore = loadDMBindingsStore(t, r.companyHarness, dmBindingsFile{
		SchemaVersion: 1,
		DMBindings:    []DMBinding{{Agent: "riley", Session: "riley-main"}},
	})
	r.slackSays(inChannel(botRiley))

	city := t.TempDir()
	secrets := filepath.Join(city, "secrets")
	if err := os.MkdirAll(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		filepath.Join(secrets, "bot-token-riley.txt"): "xoxb-riley",
		filepath.Join(city, "answer.txt"):             "done",
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(script string, args ...string) {
		t.Helper()
		cmd := exec.Command(python, append([]string{filepath.Join("..", "scripts", script)}, args...)...)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + city, "GC_CITY_NAME=test-city", "GC_CITY_PATH=" + city,
			"GC_SESSION_ID=gc-riley-main", "GC_SESSION_NAME=riley-main", "SLACK_WORKSPACE_ID=" + testTeamID,
			"SLACK_API_BASE_URL=" + slack.URL, "GC_API_BASE_URL=" + slack.URL,
			"GC_SLACK_ADAPTER_ENV=" + filepath.Join(city, "no-env"),
			"SLACK_COMPANY_DIRECTORY_PATH=" + r.dirPath, "SLACK_COMPANY_BINDINGS_PATH=" + r.bindPath,
			"SLACK_COMPANY_INGRESS_DIR=" + r.ingressDir, "SLACK_COMPANY_TURNS_DIR=" + r.turnsDir,
			"SLACK_COMPANY_LOCKS_DIR=" + r.locksDir, "SLACK_COMPANY_SECRETS_DIR=" + secrets,
			"SLACK_COMPANY_INTENTS_DIR=" + r.intentsDir, "SLACK_COMPANY_DELEGATIONS_DIR=" + r.delegationsDir,
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", script, args, err, out)
		}
	}

	r.mustRefuse(t, "ollie-main", "riley", "gc slack bind-company-agent --room orchestrator-team --agent riley")
	run("slack_company_directory.py", "bind-company-agent", "--room", "orchestrator-team", "--agent", "riley", "--session", "riley-main")
	if err := r.bindStore.StageReload(r.bindPath, r.dirStore.Snapshot()); err != nil {
		t.Fatal(err)
	}
	r.mustHandOver(t, "ollie-main", "riley")
	before := len(r.gc.sessionCalls())
	wantWoken(t, r.says(t, "any update?"), "riley-main")
	if t.Failed() {
		return
	}
	line := r.gc.sessionCalls()[before].body
	_, reply, _ := strings.Cut(line, "Reply: ")
	_, rest, found := strings.Cut(reply, "--turn-ref ")
	if !found {
		t.Fatalf("the taker's line names no turn: %s", line)
	}
	run("slack_chat_reply_current.py", "--turn-ref", strings.Fields(rest)[0], "--body-file", filepath.Join(city, "answer.txt"))
	select {
	case got := <-posts:
		if want := (post{"xoxb-riley", handOverRoot, "done"}); got != want {
			t.Errorf("posted %+v, want %+v", got, want)
		}
	default:
		t.Error("the taker's answer did not reach Slack")
	}
}

// A taker with no usable binding counts as gone: the line goes to the thread's
// usual readers, and another seat of the room may hand the thread on.
func TestThreadHandOver_TheTakersBindingGoesAway(t *testing.T) {
	for name, change := range map[string]func(*companyBindingsFile){
		"removed":               rileyUnbound,
		"moved to another city": rileyInAnotherCity,
	} {
		t.Run(name, func(t *testing.T) {
			r := newHandOverRoom(t, nil)
			r.mustHandOver(t, "ollie-main", "riley")
			wantWoken(t, r.says(t, "any update?"), "riley-main")
			r.rebind(t, change)
			wantWoken(t, r.says(t, "is anybody here?"), "ollie-main")
			if answer := r.mustHandOver(t, "ollie-main", "sam"); answer["from"] != "ollie" {
				t.Errorf("answer = %v, want from ollie", answer)
			}
			wantWoken(t, r.says(t, "and now?"), "sam-main")
		})
	}
}

// A taker whose session is also bound mention-only gets one copy. A line that
// opens with a handle, or tags the switchboard, still wakes whom it names.
func TestThreadHandOver_OneCopyForATakerBoundMentionOnly(t *testing.T) {
	r := newHandOverRoom(t, offTheRoster)
	r.slackSays(inChannel(botRiley))
	withMentionOnlyLane(t, r.companyHarness, outsiderBinding(),
		mentionOnlyBinding{SessionID: "riley-session", SessionName: "riley-main", Handle: "riley"})
	r.gw.cfg.ownThreads.record(testChannelID, handOverRoot, "riley-session")
	r.mustHandOver(t, "ollie-main", "riley")
	for _, line := range []struct {
		text string
		want []string
	}{
		{"any update?", []string{"riley-main"}},
		{"@riley: any update?", []string{"riley-main"}},
		{"<@" + companyMOBotUserID + "> any update?", []string{"outsider-session", "riley-main"}},
		{"@outsider: and you?", []string{"outsider-session", "riley-main"}},
	} {
		if got := r.says(t, line.text); !slices.Equal(got, line.want) {
			t.Errorf("%q woke %v, want %v", line.text, got, line.want)
		}
	}
}

// A message from before receipts named their thread is resolved from its body.
func TestThreadHandOver_AReplyWhoseReceiptHasNoRoot(t *testing.T) {
	r := newHandOverRoom(t, nil)
	reply := humanMessage(r.nextTS(), "a reply")
	reply.ThreadTS = handOverRoot
	r.woken(t, reply)
	old, err := r.receipts.Get(ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: reply.TS})
	if err != nil || old == nil {
		t.Fatalf("receipt = %v, %v", old, err)
	}
	old.ThreadRootTS = ""
	if err := r.receipts.Update(old); err != nil {
		t.Fatal(err)
	}
	status, answer := r.handOver(t, threadHandOverRequest{Session: "ollie-main", To: "riley", ThreadTS: reply.TS})
	if status != http.StatusOK || answer["thread_ts"] != handOverRoot {
		t.Errorf("status %d, answer %v, want thread %s", status, answer, handOverRoot)
	}
	wantWoken(t, r.says(t, "any update?"), "riley-main")
}

// The thread's file keeps each earlier hand-over whole beside the newest.
func TestThreadHandOver_TheFileKeepsEveryHandOver(t *testing.T) {
	r := newHandOverRoom(t, nil)
	r.mustHandOver(t, "ollie-main", "riley")
	r.mustHandOver(t, "riley-main", "sam")
	type one struct {
		From, To string
		At       time.Time
	}
	var kept struct {
		From, To string
		At       time.Time
		Earlier  []one
	}
	data, err := os.ReadFile(r.gw.threadHandOverPath(threadParticipantKey{TeamID: testTeamID, ChannelID: testChannelID, ThreadRootTS: handOverRoot}))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &kept); err != nil {
		t.Fatal(err)
	}
	if kept.From != "riley" || kept.To != "sam" || kept.At.IsZero() {
		t.Errorf("newest = %s to %s at %s, want riley to sam", kept.From, kept.To, kept.At)
	}
	if len(kept.Earlier) != 1 || kept.Earlier[0].From != "ollie" || kept.Earlier[0].To != "riley" || kept.Earlier[0].At.IsZero() || kept.Earlier[0].At.After(kept.At) {
		t.Errorf("earlier = %+v, want ollie to riley", kept.Earlier)
	}
	wantWoken(t, r.says(t, "any update?"), "sam-main")
}
