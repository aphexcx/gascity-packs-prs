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

// tokenless is a line in the chat whose notice comes without a proof token.
func (f *fixture) tokenless(id int, list string) {
	f.t.Helper()
	m := f.message(strconv.Itoa(id))
	f.messages = append(f.messages, m)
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

// A box that was away finds notices whose tokens have ended meanwhile. The
// chats' history brings those lines at once, so nothing is wrong with it. The
// same fault on a box that was there is one: its clock is wrong, for example.
func TestTokensThatEndedWhileTheBoxWasAway(t *testing.T) {
	t.Parallel()
	late := func(f *fixture, id int) {
		m := f.message(strconv.Itoa(id))
		f.messages = append(f.messages, m)
		f.notice(id, m, "created")
	}
	f := setup(t)
	f.now = f.now.Add(time.Second)
	late(f, 1)
	f.now = f.now.Add(5 * time.Hour)
	f.poll()
	f.red(0, "")
	if got := f.texts(); !slices.Equal(got, numbers(1)) || f.r.s.Drops["token time"] != 1 {
		t.Errorf("gc got %v; dropped %v", got, f.r.s.Drops)
	}
	late(f, 2)
	received := f.now
	f.now = f.now.Add(2 * time.Hour)
	f.poll()
	f.redSince(1, "token time", received)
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
	f.foreign(6)
	f.poll()
	f.red(3, "company not ours")
}
