package inbound

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// zero empties a value. The tests do not name the counter's type.
func zero[T any](p *T) { *p = *new(T) }

// red holds the status against the words for notices that were thrown away,
// all of them for one reason. The newest came now.
func (f *fixture) red(count int, reason string) {
	f.t.Helper()
	f.redSince(count, reason, f.now)
}

func (f *fixture) redSince(count int, reason string, newest time.Time) {
	f.t.Helper()
	want := ""
	if count > 0 {
		notices := " Teams notices "
		were := " were dropped"
		if count == 1 {
			notices, were = " Teams notice ", " was dropped"
		}
		came, step := "failed a check of this pack", "Tell whoever runs the box."
		switch reason {
		case "token missing":
			came = "came without Microsoft's proof token"
			step = "Microsoft names one cause: the company's administrator has limited the app to certain accounts. " +
				"Tell whoever runs the box: the pack's README has the step, under \"Notices without a proof token\"."
		case "company not ours", "token company":
			came = "did not name the company that this box is set to"
			step = "Check that company at the key holder (after a change restart the service), and if it is right, tell whoever runs the box."
		case "token issuer or version":
			came = "had a token whose issuer or version this pack does not know"
		}
		want = strconv.Itoa(count) + notices + came + " (\"" + reason + "\") and" + were + ", the newest at " + newest.Format(time.RFC3339) +
			", so messages may not arrive. " + step + " The next message that gets through clears this"
	}
	if got := f.r.Status().NotHearing; got != want {
		f.t.Errorf("the status says %q\nwant %q", got, want)
	}
}

// without are the ways to send no token. Microsoft's page says "null".
var without = map[string]func(collection object){
	"absent":        func(c object) { delete(c, "validationTokens") },
	"null":          func(c object) { c["validationTokens"] = nil },
	"empty":         func(c object) { c["validationTokens"] = []string{} },
	"a null in it":  func(c object) { c["validationTokens"] = []any{nil} },
	"empty text":    func(c object) { c["validationTokens"] = []string{""} },
	"null as words": func(c object) { c["validationTokens"] = json.RawMessage(" null ") },
}

// tokenless is a line whose notice comes without a proof token. Line 3 begins
// a chat of its own.
func (f *fixture) tokenless(id int, list string) {
	f.t.Helper()
	m := f.message(strconv.Itoa(id))
	if id == 3 {
		m["chatId"] = "second"
		f.began = []object{m}
	} else {
		f.messages = append(f.messages, m)
	}
	f.notice(id, m, "created")
	without[list](f.rows[len(f.rows)-1]["payload"].(object))
}

// Every notice of a company comes without its token: the box says so with the
// count and the time of the newest, over a restart. Nothing of them is taken.
// The first message that is taken ends it and brings the lines from before.
func TestNoticesWithoutATokenAreSaid(t *testing.T) {
	for list := range without {
		t.Run(list, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.now = f.now.Add(time.Second)
			first := f.now
			f.tokenless(1, list)
			f.poll()
			f.red(1, "token missing")
			f.now = f.now.Add(time.Minute)
			f.tokenless(2, list)
			f.tokenless(3, list)
			f.poll()
			f.red(3, "token missing")
			newest := f.now
			f.restart()
			f.now = f.now.Add(time.Minute)
			f.poll()
			f.redSince(3, "token missing", newest)
			if st := f.r.Status(); !st.Since.Equal(first) || st.Rejected != 3 || len(f.sent) != 0 || len(f.rows) != 0 {
				t.Errorf("since %v, want %v; %d dropped, %d at gc, %d in the inbox", st.Since, first, st.Rejected, len(f.sent), len(f.rows))
			}
			m := f.message("4")
			f.messages = append(f.messages, m)
			f.notice(4, m, "created")
			f.poll()
			f.red(0, "")
			if got := f.texts(); !slices.Equal(got, numbers(4)) {
				t.Errorf("gc got %v", got)
			}
			f.poll()
			if len(f.sent) != 4 || f.r.Status().NotHearing != "" {
				t.Errorf("one more cycle: %d messages at gc, %q", len(f.sent), f.r.Status().NotHearing)
			}
		})
	}
}

// A good token does not make up for a null or an empty text beside it: every
// entry of the list has to be good, as before.
func TestAGoodTokenDoesNotCoverAnEmptyOne(t *testing.T) {
	t.Parallel()
	f := setup(t)
	for i, list := range [][]any{{nil, f.jwt(nil)}, {f.jwt(nil), nil}, {"", f.jwt(nil)}, {f.jwt(nil), ""}} {
		f.notice(i+1, f.message(strconv.Itoa(i)), "created")
		f.rows[0]["payload"].(object)["validationTokens"] = list
		f.poll()
		f.red(i+1, "token unreadable")
		if len(f.sent) != 0 || len(f.rows) != 0 {
			t.Errorf("list %d: %d at gc, %d rows left", i, len(f.sent), len(f.rows))
		}
	}
}

// Microsoft's request to confirm comes without a token list, and on a box that
// hears well it came without a company too. Neither turns the box red, and
// neither is a message that would end the red.
func TestALifecycleNoticeIsNoLostMessage(t *testing.T) {
	t.Parallel()
	f := setup(t)
	id := 0
	ask := func(change func(item, collection object)) {
		id++
		f.lifecycle(id, "reauthorizationRequired")
		collection := f.rows[len(f.rows)-1]["payload"].(object)
		change(collection["value"].([]object)[0], collection)
		f.poll()
	}
	all := func() {
		ask(func(_, _ object) {})
		for _, list := range without {
			ask(func(_, c object) { list(c) })
		}
		ask(func(item, _ object) { delete(item, "tenantId") })
		ask(func(_, c object) { c["validationTokens"] = []string{"no token"} })
	}
	all()
	f.red(0, "")
	f.tokenless(100, "null")
	id = 100
	newest := f.now
	f.poll()
	f.now = f.now.Add(time.Minute)
	all()
	f.redSince(1, "token missing", newest)
}

// sealed are faults of the sealed content and of what it belongs to.
func (f *fixture) sealed() map[string]func(item, collection object) {
	content := func(name string, v any) func(object, object) {
		return func(item, _ object) { item["encryptedContent"].(object)[name] = v }
	}
	return map[string]func(item, collection object){
		"encoding":  content("data", "!"),
		"key":       content("dataKey", "AAAA"),
		"signature": content("dataSignature", "AAAA"),
		"resource":  content("encryptionCertificateId", ""),
		"identity":  func(item, _ object) { item["resource"] = "chats('" + chat + "')/messages('43')" },
	}
}

// Which reasons count and which do not.
func TestWhichDropsAreSeen(t *testing.T) {
	t.Parallel()
	f := setup(t)
	id := 0
	try := func(kind, reason string, seen bool, change func(item, collection object)) {
		t.Helper()
		id++
		zero(&f.r.s.Foreign)
		var item, collection object
		if kind == "lifecycle" {
			item, collection = f.lifecycleRow(id)
		} else {
			item = f.notice(id, f.message("42"), "created")
			collection = f.rows[0]["payload"].(object)
			f.rows[0]["kind"] = kind
		}
		change(item, collection)
		f.log.Reset()
		f.poll()
		if !strings.Contains(f.log.String(), "reason="+quoted(reason)+" ") || len(f.sent) != 0 {
			t.Fatalf("%s, %s: %d at gc, and the log says\n%s", kind, reason, len(f.sent), f.log.String())
		}
		if seen {
			f.red(1, reason)
		} else {
			f.red(0, "")
		}
	}
	reasons := map[string]bool{}
	for _, c := range f.refusals() {
		if c.kind != "notification" {
			// Of the other kinds only another company's notice shows.
			company := c.reason == "company not ours" || c.reason == "token company" || c.reason == "token issuer or version"
			try(c.kind, c.reason, company, c.change)
			continue
		}
		// Nothing shows that an item without our clientState was meant for this box.
		try(c.kind, c.reason, c.reason != "clientState", c.change)
		reasons[c.reason] = true
	}
	for reason, change := range f.sealed() {
		try("notification", reason, true, change)
		reasons[reason] = true
	}
	for _, kind := range []string{"lifecycle", "notification"} {
		try(kind, "token list shape", kind == "notification", func(_, collection object) { collection["validationTokens"] = object{marker: marker} })
	}
	try("notification", "item shape", false, func(item, _ object) { item["resource"], item["clientState"] = object{}, marker })
	try("notification", "clientState", false, func(item, collection object) {
		item["clientState"], collection["validationTokens"] = marker, object{}
	})
	id++
	zero(&f.r.s.Foreign)
	undated := f.message("42")
	undated["lastModifiedDateTime"] = nil
	f.notice(id, undated, "created")
	f.poll()
	f.red(1, "version")
	if len(reasons) != 18 {
		t.Errorf("%d reasons were tried: %v", len(reasons), reasons)
	}
}

// One message that Graph does not give, or gc does not take, is no sign that
// others do not arrive.
func TestOneRefusedMessageIsNoSign(t *testing.T) {
	for _, refusal := range []string{"Graph 403", "Graph 404", "gc no_route", "gc 409"} {
		t.Run(refusal, func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			item := f.notice(1, f.message("42"), "created")
			from, word, _ := strings.Cut(refusal, " ")
			if from == "Graph" {
				item["encryptedContent"].(object)["encryptionCertificateId"] = "old"
				f.fail = read + "/42"
				f.failCode, _ = strconv.Atoi(word)
			} else {
				f.refusal = word
			}
			f.poll()
			f.red(0, "")
			if f.r.s.Drops[refusal] != 1 {
				t.Errorf("dropped %v", f.r.s.Drops)
			}
		})
	}
}

// short is a line whose token ends a minute after it came.
func (f *fixture) short(id int, room string) {
	f.t.Helper()
	m := f.message(strconv.Itoa(id))
	m["chatId"] = room
	if room == chat {
		f.messages = append(f.messages, m)
	} else {
		f.began = append(f.began, m)
	}
	f.notice(id, m, "created")
	f.rows[len(f.rows)-1]["payload"].(object)["validationTokens"] = []string{f.jwt(object{"exp": f.now.Add(time.Minute).Unix()})}
}

// hears lets time go by as on a box that is there: it reads and renews.
func (f *fixture) hears(d time.Duration) {
	f.t.Helper()
	f.r.sync = func(*os.File) error { return nil }
	for end := f.now.Add(d); f.now.Before(end); {
		f.now = f.now.Add(min(29*time.Minute, end.Sub(f.now)))
		f.poll()
	}
}

func (f *fixture) has(want ...string) {
	f.t.Helper()
	if got := f.texts(); !slices.Equal(got, want) {
		f.t.Errorf("gc got %v, want %v; dropped %v", got, want, f.r.s.Drops)
	}
}

// A box that was away finds notices whose tokens have ended meanwhile. The
// status says so only until the chat's history has brought the line. Mostly
// that is the same cycle.
func TestTokensThatEndedWhileTheBoxWasAway(t *testing.T) {
	for _, tc := range []struct {
		away  time.Duration
		start bool // the service was off
		red   bool // the history is not read yet
	}{
		{away - time.Second, false, true}, // the line came a second after the last reading, so this is ten minutes to the second
		{40 * time.Minute, true, true}, {40 * time.Minute, false, true},
		{46 * time.Minute, false, false}, {46 * time.Minute, true, false},
		{2 * time.Hour, false, false}, {2 * time.Hour, true, false},
		{5 * time.Hour, false, false}, {30 * time.Hour, true, false},
	} {
		t.Run(fmt.Sprintf("%v, started again %v", tc.away, tc.start), func(t *testing.T) {
			t.Parallel()
			f := setup(t)
			f.now = f.now.Add(time.Second)
			f.short(1, chat)
			received := f.now
			f.now = f.now.Add(tc.away)
			if tc.start {
				f.restart()
			}
			f.poll()
			if tc.red {
				f.redSince(1, "token time", received)
				f.has()
				f.restart()
				f.poll()
				f.redSince(1, "token time", received)
				f.hears(24 * time.Hour) // with the daily look
			}
			f.red(0, "")
			f.has("1")
		})
	}
}

// A chat that begins in the second absence of a day is found only by the next
// daily look. Until then nobody has the line, and the status says so.
func TestALateLineOfANewChatIsNotSilent(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.now = f.now.Add(2 * time.Hour)
	f.poll()
	f.hears(time.Hour)
	f.now = f.now.Add(time.Second)
	f.short(1, "second")
	received := f.now
	f.now = f.now.Add(2 * time.Hour)
	f.poll()
	f.has()
	f.redSince(1, "token time", received)
	f.hears(20 * time.Hour)
	f.has("1")
	f.red(0, "")
}

// Microsoft does not answer the first renewal after an absence. The next one
// brings the line, and the red ends with it.
func TestALateLineAfterAFailedRenewal(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.now = f.now.Add(time.Second)
	f.short(1, chat)
	received := f.now
	f.now = f.now.Add(2 * time.Hour)
	f.fail = renew
	f.poll()
	f.has()
	f.redSince(1, "token time", received)
	f.fail = ""
	f.now = f.now.Add(35 * time.Second)
	f.poll()
	f.has("1")
	f.red(0, "")
}

// On a box that was there the same fault is one: its clock is wrong, for
// example, and the next notice is dropped too. The daily look brings the line
// and does not hide that. What is dropped for another cause stays also when a
// late line has come.
func TestATokenThatEndedOnABoxThatWasThere(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.now = f.now.Add(time.Second)
	f.short(1, chat)
	received := f.now
	f.now = f.now.Add(2 * time.Minute)
	f.poll()
	f.redSince(1, "token time", received)
	f.hears(24 * time.Hour)
	f.has("1")
	f.redSince(1, "token time", received)

	f = setup(t)
	f.now = f.now.Add(time.Second)
	f.tokenless(1, "null")
	received = f.now
	f.now = f.now.Add(time.Minute)
	f.short(2, chat)
	f.now = f.now.Add(2 * time.Hour)
	f.poll()
	f.has("1", "2")
	f.redSince(1, "token missing", received)
	if st := f.r.Status(); !st.Since.Equal(received) {
		t.Errorf("since %v, want %v", st.Since, received)
	}
}

// A box was away, and the token has another fault than an end that came while it
// was. Its line comes from the history, and the red stays: the next notice can
// have the same fault.
func TestAnAbsenceExcusesNoOtherFaultOfAToken(t *testing.T) {
	t.Parallel()
	for name, claims := range map[string]func(now time.Time) object{
		"it is not valid yet":              func(now time.Time) object { return object{"nbf": now.Add(24 * time.Hour).Unix()} },
		"it has no end":                    func(time.Time) object { return object{"exp": nil} },
		"it ended before the last reading": func(now time.Time) object { return object{"exp": now.Add(-time.Minute).Unix()} },
		"it ended and is for another app":  func(now time.Time) object { return object{"exp": now.Add(time.Minute).Unix(), "aud": "another"} },
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.now = f.now.Add(time.Second)
			f.short(1, chat)
			f.rows[0]["payload"].(object)["validationTokens"] = []string{f.jwt(claims(f.now))}
			received := f.now
			f.now = f.now.Add(2 * time.Hour)
			f.poll()
			f.has("1")
			f.redSince(1, "token time", received)
		})
	}
}

// Graph refuses the chat, so nobody has the line. The next message that is
// taken ends the red, as always.
func TestALateLineOfARefusedChat(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.now = f.now.Add(time.Second)
	f.short(1, chat)
	received := f.now
	f.now = f.now.Add(2 * time.Hour)
	f.fail, f.failCode = read, 403
	f.poll()
	f.has()
	f.redSince(1, "token time", received)
	other := f.message("2")
	other["chatId"] = "second"
	f.notice(2, other, "created")
	f.poll()
	f.has("2")
	f.red(0, "")
}

// Go's own clock stands still while a machine sleeps. The time of the last
// read is held against the clock on the wall, so that a box that slept knows
// that it was away.
func TestTheLastReadIsByTheClockOnTheWall(t *testing.T) {
	f := setup(t)
	f.r.now = time.Now
	f.poll()
	if at := f.r.s.LastRead; at != at.Round(0) {
		t.Errorf("the last read carries Go's own clock: %v", at)
	}
}

// Microsoft can put several notices into one POST. One that is taken behind a
// bad one ends the red, and a bad one behind it does not.
func TestABadNoticeBesideAGoodOne(t *testing.T) {
	for _, badFirst := range []bool{true, false} {
		f := setup(t)
		good, bad := f.notice(1, f.message("1"), "created"), f.notice(2, f.message("2"), "created")
		bad["resource"] = marker
		items := []object{good, bad}
		if badFirst {
			items = []object{bad, good}
		}
		f.rows = f.rows[:1]
		f.rows[0]["payload"].(object)["value"] = items
		f.poll()
		if badFirst {
			f.red(0, "")
		} else {
			f.red(1, "resource")
		}
		if got := f.texts(); !slices.Equal(got, numbers(1)) {
			t.Errorf("the bad one first %v: gc got %v", badFirst, got)
		}
	}
	// gc holds the good one, so the row is read again. It still came before.
	f := setup(t)
	f.delivery = ended("held", member1("held", 0))
	good, bad := f.notice(1, f.message("1"), "created"), f.notice(2, f.message("2"), "created")
	bad["resource"] = marker
	f.rows = f.rows[:1]
	f.rows[0]["payload"].(object)["value"] = []object{good, bad}
	for range 2 {
		f.poll()
		f.red(1, "resource")
	}
	if len(f.sent) < 2 || len(f.rows) != 1 {
		t.Errorf("the held message was sent %d times, %d rows", len(f.sent), len(f.rows))
	}
}

// Two causes at once: the more frequent one is told, and the other is named.
func TestSeveralReasonsAtOnce(t *testing.T) {
	t.Parallel()
	f := setup(t)
	f.foreign(1)
	for id := 2; id < 5; id++ {
		f.tokenless(id, "null")
	}
	f.notice(5, f.message("5"), "created")["resource"] = marker
	f.poll()
	got := f.r.Status().NotHearing
	want := `3 Teams notices came without Microsoft's proof token ("token missing") and were dropped, and 2 more for other reasons ("company not ours", "resource"), the newest at ` +
		f.now.Format(time.RFC3339) + ", so messages may not arrive. Microsoft names one cause: "
	if !strings.HasPrefix(got, want) || strings.Contains(got, marker) {
		t.Errorf("the status says %q\nwant %q", got, want)
	}
	// What an older version had counted goes on with its reason.
	data, err := os.ReadFile(f.r.path)
	must(t, err)
	var file object
	must(t, json.Unmarshal(data, &file))
	file["Foreign"] = object{"Count": 2, "Reason": "company not ours", "Since": f.now, "Received": f.now.Unix(), "Row": 5}
	data, err = json.Marshal(file)
	must(t, err)
	must(t, os.WriteFile(f.r.path, data, 0o600))
	f.restart()
	f.poll()
	f.red(2, "company not ours")
	f.tokenless(6, "null")
	f.poll()
	want = `2 Teams notices did not name the company that this box is set to ("company not ours") and were dropped, and 1 more for other reasons ("token missing"), `
	if got := f.r.Status().NotHearing; !strings.HasPrefix(got, want) {
		t.Errorf("the status says %q\nwant %q", got, want)
	}
}
