package inbound

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"teams-adapter/internal/keyholder"
	"teams-adapter/internal/token"
)

const (
	domain  = "company.example"
	theirs  = "cccccccc-1111-4222-" + "8333-dddddddddddd" // another company
	askedAt = "GET /" + domain + "/v2.0/.well-known/openid-configuration"
)

// named is a box whose key holder is set to a domain that Microsoft knows.
func named(t *testing.T, company string) *fixture {
	f := enrolled(t, company)
	f.companies = map[string]string{domain: ours}
	return f
}

// said is the word for the sender of the last message that gc got.
func (f *fixture) said() string {
	f.t.Helper()
	if len(f.sent) == 0 {
		f.t.Fatalf("gc got nothing; the log:\n%s", f.log.String())
	}
	return strings.Split(f.sent[len(f.sent)-1]["text"].(string), " | ")[1]
}

func upper(v any) any { return strings.ToUpper(v.(string)) }

// The box is set to a domain, and Microsoft writes the company's id on the
// notice, in the token's two places and on the members of the chat.
func TestACompanyNamedByItsDomainIsHeard(t *testing.T) {
	for _, setting := range []string{domain, "Company.Example"} {
		t.Run(setting, func(t *testing.T) {
			f := named(t, setting)
			f.poll()
			f.members = []object{{"userId": "member", "tenantId": ours, "roles": []string{"owner"}}}
			for i, change := range []object{nil, {"ver": "2.0", "azp": caller, "iss": "https://login.microsoftonline.com/" + ours + "/v2.0"}} {
				f.notice(i+1, f.message(strconv.Itoa(i)), "created")
				f.rows[0]["payload"].(object)["validationTokens"] = []string{f.jwt(change)}
				f.poll()
				if len(f.sent) != i+1 || f.said() != "organization" {
					t.Fatalf("message %d: gc got %d of %d", i, len(f.sent), i+1)
				}
			}
			if n := f.count(askedAt); n != 1 || f.r.Status().NotHearing != "" {
				t.Errorf("Microsoft was asked %d times; %q", n, f.r.Status().NotHearing)
			}
			// The id is kept: the next start asks nobody and hears.
			f.fail = askedAt
			f.restart()
			f.notice(3, f.message("3"), "created")
			f.poll()
			if len(f.sent) != 3 || f.count(askedAt) != 1 {
				t.Errorf("after a restart gc got %d of 3 messages, and Microsoft was asked %d times", len(f.sent), f.count(askedAt))
			}
		})
	}
}

// Capital letters say nothing in an id, on either side.
func TestCapitalLettersOfAnIDDoNotMatter(t *testing.T) {
	for _, setting := range []string{ours, strings.ToUpper(ours)} {
		f := enrolled(t, setting)
		f.poll()
		for i, large := range []bool{false, true} {
			f.members = []object{{"userId": "member", "tenantId": ours, "roles": []string{"owner"}}}
			claims := object{}
			item := f.notice(i+1, f.message(strconv.Itoa(i)), "created")
			if large {
				f.members[0]["tenantId"] = upper(ours)
				item["tenantId"] = upper(ours)
				claims = object{"tid": upper(ours), "iss": "https://sts.windows.net/" + strings.ToUpper(ours) + "/"}
			}
			f.rows[0]["payload"].(object)["validationTokens"] = []string{f.jwt(claims)}
			f.poll()
			if len(f.sent) != i+1 || f.said() != "organization" {
				t.Errorf("set to %s, capitals on the notice %v: gc got %d of %d\n%s", setting, large, len(f.sent), i+1, f.log.String())
			}
		}
		if f.r.s.Account != digest([]byte("our-app\x00"+ours+"\x00self")) {
			t.Error("the capitals went into the account's mark")
		}
	}
}

// No company, and Microsoft away: nothing is read, the box does not say that
// it hears, and no notice is lost. Both end by themselves.
func TestACompanyThatIsNotFound(t *testing.T) {
	const nobody = `Microsoft knows no company by the domain "company.example" that the key holder is set to, so no message from Teams is read; ` +
		`set the key holder to the company's id or to one of its domains, and restart the service`
	const silent = `Microsoft did not say which company the domain "company.example" belongs to, so no message from Teams is read yet; ` +
		`the adapter asks again by itself, and nobody has to act unless this lasts`
	for _, tc := range []struct {
		name, want string
		change     func(*fixture)
	}{
		{"unknown", nobody, func(f *fixture) { f.companies = nil }},
		{"404", nobody, func(f *fixture) { f.fail, f.failCode = askedAt, 404 }},
		{"503", silent, func(f *fixture) { f.fail = askedAt }},
		{"429", silent, func(f *fixture) { f.fail, f.failCode = askedAt, 429 }},
		{"no answer", silent, func(f *fixture) { f.drop = askedAt }},
		{"an answer for every company", silent, func(f *fixture) { f.companies[domain] = "{tenantid}" }},
		{"an answer without an id", silent, func(f *fixture) { f.companies[domain] = "common" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := named(t, domain)
			tc.change(f)
			f.sub = object{"clientState": "", "encryptionCertificate": ""}
			for range 2 {
				if f.r.cycle(t.Context()) == nil {
					t.Fatal("the cycle went on without a company")
				}
			}
			st := f.r.Status()
			if st.NotHearing != tc.want || !st.Stalled || st.pause() != 30*time.Second {
				t.Errorf("the status says %q, retrying %v\nwant %q", st.NotHearing, st.Stalled, tc.want)
			}
			if f.count(create) != 0 || f.count("GET /v1/inbox") != 0 || f.count(ack) != 0 {
				t.Errorf("went on without a company: %v", f.events)
			}
			if log := f.log.String(); strings.Count(log, "Teams messages not read") != 1 || strings.Contains(log, domain) || strings.Contains(log, "private body") {
				t.Errorf("the log says\n%s", log)
			}
			f.companies, f.fail, f.failCode, f.drop = map[string]string{domain: ours}, "", 0, ""
			f.now = f.now.Add(retryAfter)
			f.poll()
			if st := f.r.Status(); st.NotHearing != "" {
				t.Errorf("one cycle after Microsoft's answer: %q", st.NotHearing)
			}
			f.notice(1, f.message("42"), "created")
			f.poll()
			if st := f.r.Status(); st.NotHearing != "" || len(f.sent) != 1 {
				t.Errorf("after Microsoft's answer: %q, gc got %d messages", st.NotHearing, len(f.sent))
			}
		})
	}
}

// A setting that is no name of one company is never put into an address.
func TestASettingThatNamesNoCompany(t *testing.T) {
	for _, setting := range []string{"common", "organizations", "company.example/../common", "company.example?x=y", "company .example", "-a.example",
		strings.Repeat("a.", 130) + "example", ours + "0", "https://company.example"} {
		f := named(t, setting)
		if f.r.cycle(t.Context()) == nil {
			t.Errorf("%q was taken for a company", setting)
		}
		want := "The key holder is set to " + strconv.Quote(setting) + ", which is neither a company's id nor a domain, so no message from Teams is read; " +
			"set the key holder to the company's id or to one of its domains, and restart the service"
		if got := f.r.Status().NotHearing; got != want {
			t.Errorf("the status says %q\nwant %q", got, want)
		}
		if slices.ContainsFunc(f.events, func(e string) bool { return strings.Contains(e, "openid") || e == create }) {
			t.Errorf("%q: %v", setting, f.events)
		}
	}
}

// A box that ran an older version keeps its subscription, its cursors and its
// history, whatever way its setting named the company. After that the domain
// and the id are one company.
func TestTheStateFileOfAnOlderVersionStays(t *testing.T) {
	for _, setting := range []string{domain, "Company.Example", strings.ToUpper(ours), ours} {
		f := named(t, setting)
		f.poll()
		f.older(setting)
		for _, next := range []string{setting, ours, domain, strings.ToUpper(ours)} {
			f.events = nil
			f.set(next)
			if err := f.r.cycle(t.Context()); err != nil {
				t.Fatalf("from %q to %q: %v", setting, next, err)
			}
			if f.count(create) != 0 {
				t.Errorf("from %q to %q: a second subscription", setting, next)
			}
		}
	}
}

// older gives the state file the form of an older version that ran with the
// setting.
func (f *fixture) older(setting string) {
	f.t.Helper()
	s := &f.r.s
	s.Account, s.Person, s.Domain, s.Company, s.Foreign = digest([]byte("our-app\x00"+setting+"\x00self")), "", "", "", foreign{}
	must(f.t, f.r.save())
	f.restart()
}

// Whoever does what a sentence says gets a box that hears, and the lines that
// were thrown away before.
func TestTheAdviceWorks(t *testing.T) {
	hears := func(t *testing.T, f *fixture, want ...string) {
		t.Helper()
		f.now = f.now.Add(time.Minute)
		m := f.message("9")
		f.messages = append(f.messages, m)
		f.notice(9, m, "created")
		f.poll()
		if st := f.r.Status(); st.NotHearing != "" || !slices.Equal(f.texts(), append(want, "9")) {
			t.Errorf("%q, gc got %v", st.NotHearing, f.texts())
		}
		if f.count(create) != 1 {
			t.Errorf("%d subscriptions", f.count(create))
		}
	}
	other := func(t *testing.T, f *fixture, older bool) {
		t.Helper()
		for range 2 {
			if f.r.cycle(t.Context()) == nil {
				t.Fatal("went on with another account's state")
			}
		}
		want := "The state file " + f.r.path + " belongs to another account or app than the one that is signed in now, so no message from Teams is read. " +
			"If the sign-in is right, move that file away and restart the service; what people wrote before that restart does not come in"
		if older {
			want = "The state file " + f.r.path + " was written by an older version for another account or app, or under another name of the company, so no message from Teams is read. " +
				"If only the company's name was changed, set the key holder back to the old one and restart the service once; after that it can be changed. " +
				"If the account or the app is a new one, move that file away and restart the service; what people wrote before that restart does not come in"
		}
		if st := f.r.Status(); st.NotHearing != want {
			t.Errorf("the status says %q\nwant %q", st.NotHearing, want)
		}
	}
	for _, name := range []string{"common", "mistyped.example"} {
		t.Run("a name that does not work, "+name, func(t *testing.T) {
			f := named(t, ours)
			f.poll()
			f.lost()
			f.older(name)
			f.set(name)
			if f.r.cycle(t.Context()) == nil || f.r.Status().NotHearing == "" {
				t.Fatal("a wrong name was taken")
			}
			f.set(ours)
			hears(t, f, "1", "2")
		})
	}
	t.Run("another company", func(t *testing.T) {
		f := named(t, theirs)
		f.poll()
		f.now = f.now.Add(time.Second)
		m := f.message("1")
		f.messages = append(f.messages, m)
		f.notice(1, m, "created")
		f.poll()
		f.red(1, "company not ours")
		f.set(domain)
		hears(t, f, "1")
	})
	t.Run("the id was changed to the domain before the first start", func(t *testing.T) {
		f := named(t, ours)
		f.poll()
		f.older(ours)
		f.set(domain)
		hears(t, f)
	})
	t.Run("the name was changed too early", func(t *testing.T) {
		f := named(t, domain)
		f.poll()
		f.lost()
		f.older(domain)
		f.set(ours)
		other(t, f, true)
		f.set(domain)
		f.poll()
		f.set(ours)
		hears(t, f, "1", "2")
	})
	t.Run("another account", func(t *testing.T) {
		for _, old := range []bool{false, true} {
			f := setup(t)
			f.r.s.Person, f.r.s.Account = digest([]byte("our-app\x00another")), digest([]byte("our-app\x00"+ours+"\x00another"))
			if old {
				f.r.s.Person = ""
			}
			must(t, f.r.save())
			f.restart()
			other(t, f, old)
			must(t, os.Rename(f.r.path, f.r.path+".away"))
			f.events = nil
			f.restart()
			hears(t, f)
		}
	})
}

// foreign puts a notice of another company into the inbox.
func (f *fixture) foreign(id int) {
	f.notice(id, f.message(strconv.Itoa(id)), "created")["tenantId"] = theirs
}

func (f *fixture) red(count int, reason string) {
	f.t.Helper()
	want := ""
	if count > 0 {
		why, cure := "they are not for the company that this box is set to", "check that company at the key holder (after a change restart the service), and if it is right, tell whoever runs the box"
		if reason == "token issuer or version" {
			why, cure = "the issuer or the version of their token is not one that this pack knows", "tell whoever runs the box"
		}
		want = "Teams notices are thrown away (" + strconv.Itoa(count) + " so far, \"" + reason + "\"): " + why + ", so messages may not arrive; " + cure + ". The next message that gets through clears this"
	}
	if got := f.r.Status().NotHearing; got != want {
		f.t.Errorf("the status says %q\nwant %q", got, want)
	}
}

// A notice of another company is dropped as before, and now it is seen: with
// the count, over a restart, until a notice is taken.
func TestAnotherCompanysNoticeIsDroppedAndSeen(t *testing.T) {
	f := setup(t)
	f.red(0, "")
	first := f.now
	f.foreign(1)
	f.poll()
	f.red(1, "company not ours")
	f.now = f.now.Add(time.Minute)
	f.foreign(2)
	f.foreign(3)
	f.poll()
	f.restart()
	f.poll()
	f.red(3, "company not ours")
	if st := f.r.Status(); !st.Since.Equal(first) || st.Rejected != 3 || len(f.sent) != 0 || len(f.rows) != 0 {
		t.Errorf("since %v, want %v; %d dropped, %d at gc, %d in the inbox", st.Since, first, st.Rejected, len(f.sent), len(f.rows))
	}
	// Microsoft's request to confirm is no message.
	f.lifecycle(4, "reauthorizationRequired")
	f.poll()
	f.red(3, "company not ours")
	f.notice(5, f.message("5"), "created")
	f.poll()
	f.red(0, "")
	if len(f.sent) != 1 || f.r.Status().Rejected != 3 {
		t.Errorf("gc got %d messages, %d dropped", len(f.sent), f.r.Status().Rejected)
	}
	f.foreign(6)
	f.poll()
	f.red(1, "company not ours")
}

// The three checks that compare with the box's company show. No other drop does.
func TestWhichDropsAreSeen(t *testing.T) {
	seen := map[string]int{}
	f := setup(t)
	for i, c := range f.refusals() {
		f.r.s.Foreign = foreign{}
		var item, collection object
		if c.kind == "lifecycle" {
			item, collection = f.lifecycleRow(i + 1)
		} else {
			item = f.notice(i+1, f.message(marker), "created")
			collection = f.rows[0]["payload"].(object)
			f.rows[0]["kind"] = c.kind
		}
		c.change(item, collection)
		f.poll()
		switch c.reason {
		case "company not ours", "token company", "token issuer or version":
			f.red(1, c.reason)
			seen[c.reason]++
		default:
			f.red(0, "")
		}
	}
	for _, refusal := range []string{"no_route", "409"} {
		f.refusal = refusal
		f.notice(100, f.message(refusal), "created")
		f.r.wait = 0
		f.poll()
		f.red(0, "")
	}
	if len(seen) != 3 {
		t.Errorf("seen: %v", seen)
	}
}

// A message that gc holds is read again at every cycle. It came before the
// notice that was thrown away, so it says nothing about what came after.
func TestAnOlderNoticeDoesNotClear(t *testing.T) {
	f := setup(t)
	f.delivery = ended("held", member1("held", 0))
	f.notice(1, f.message("1"), "created")
	f.poll()
	f.foreign(2)
	f.poll()
	f.poll()
	f.red(1, "company not ours")
	f.delivery = nil
	f.poll()
	if len(f.sent) == 0 || len(f.rows) != 0 {
		t.Fatal("the held message did not go")
	}
	f.red(1, "company not ours")
	// A gateway that begins to count again: the time decides.
	f.now = f.now.Add(time.Second)
	f.notice(1, f.message("new"), "created")
	f.poll()
	f.red(0, "")
}

// lost is a line in each of two chats whose notices were thrown away and
// acknowledged. The chats' history still has them. The second chat began with
// its line.
func (f *fixture) lost() {
	f.t.Helper()
	f.now = f.now.Add(time.Second)
	m := f.message("1")
	f.messages = append(f.messages, m)
	f.notice(1, m, "created")["tenantId"] = theirs
	other := f.message("2")
	other["chatId"] = "second"
	f.began = []object{other}
	f.notice(2, other, "created")["tenantId"] = theirs
	f.poll()
	if len(f.rows) != 0 || len(f.sent) != 0 {
		f.t.Fatalf("%d rows left, %d at gc", len(f.rows), len(f.sent))
	}
}

func (f *fixture) texts() (ids []string) {
	for _, m := range f.sent {
		item, _, _ := strings.Cut(m["provider_message_id"].(string), "#")
		ids = append(ids, item[strings.LastIndex(item, "/")+1:])
	}
	slices.Sort(ids)
	return ids
}

// The first message that gets through brings what was thrown away before it,
// from the other chats too. The status is green again only with them.
func TestThrownAwayLinesComeWithTheNextOne(t *testing.T) {
	f := setup(t)
	f.lost()
	f.red(2, "company not ours")
	f.now = f.now.Add(time.Second)
	m := f.message("3")
	f.messages = append(f.messages, m)
	f.notice(3, m, "created")
	f.poll()
	f.red(0, "")
	if got := f.texts(); !slices.Equal(got, numbers(3)) {
		t.Errorf("gc got %v", got)
	}
	f.poll()
	if len(f.sent) != 3 {
		t.Errorf("gc got %d messages after one more cycle", len(f.sent))
	}
}

// A box that ran an older version with a domain gets them at the first good
// start of this one, and nobody has to write again.
func TestLinesThatAnOlderVersionThrewAwayComeBack(t *testing.T) {
	f := named(t, domain)
	f.poll()
	f.lost()
	f.older(domain)
	f.poll()
	if got := f.texts(); !slices.Equal(got, numbers(2)) {
		t.Errorf("gc got %v", got)
	}
	f.restart()
	f.poll()
	if len(f.sent) != 2 {
		t.Errorf("gc got %d messages after one more start", len(f.sent))
	}
}

// Nobody has to act when only Microsoft was away, before the enrolment too.
func TestTheCompanyIsFoundWithoutAPerson(t *testing.T) {
	inQuiet(t, time.Hour, time.Hour, func(q *quiet) {
		q.stop()
		key, err := os.ReadFile(q.cfg.Credential)
		must(t, err)
		must(t, os.Remove(q.cfg.Credential))
		must(t, os.Remove(q.r.path))
		q.holder.company = domain
		q.src = token.New(q.holder, token.Options{Scopes: keyholder.GraphScopes})
		q.start()
		q.pass(5 * time.Second)
		if st := q.r.Status(); st.Enrolled || !strings.HasPrefix(st.NotHearing, "Microsoft knows no company by the domain") {
			t.Errorf("before the enrolment the status says %q", st.NotHearing)
		}
		q.fail = askedAt
		q.pass(time.Minute)
		if st := q.r.Status(); !strings.HasPrefix(st.NotHearing, "Microsoft did not say which company") {
			t.Errorf("with Microsoft away the status says %q", st.NotHearing)
		}
		must(t, os.WriteFile(q.cfg.Credential, key, 0600))
		q.pass(time.Minute)
		if st := q.r.Status(); !st.Enrolled || !strings.HasPrefix(st.NotHearing, "Microsoft did not say which company") {
			t.Errorf("enrolled %v, and the status says %q", st.Enrolled, st.NotHearing)
		}
		q.fail, q.companies = "", map[string]string{domain: ours}
		q.pass(time.Minute)
		q.line()
		q.pass(10 * time.Minute)
		if st := q.r.Status(); st.NotHearing != "" || !slices.Equal(q.arrived(), numbers(1)) {
			t.Errorf("Microsoft is back: %q, gc got %v", st.NotHearing, q.arrived())
		}
		if n := strings.Count(q.log.String(), "waits for gc teams enroll"); n != 1 {
			t.Errorf("the log says %d times that the service waits, want once", n)
		}
		q.stop()
		q.fail = askedAt
		q.start()
		q.line()
		q.pass(10 * time.Minute)
		if st := q.r.Status(); st.NotHearing != "" || !slices.Equal(q.arrived(), numbers(2)) {
			t.Errorf("after a start with Microsoft away: %q, gc got %v", st.NotHearing, q.arrived())
		}
	})
}

// A company that is found before the enrolment is not asked for again while
// the box waits, nor when it is enrolled.
func TestOneQuestionWhileTheBoxWaits(t *testing.T) {
	inQuiet(t, time.Hour, time.Hour, func(q *quiet) {
		q.stop()
		key, err := os.ReadFile(q.cfg.Credential)
		must(t, err)
		must(t, os.Remove(q.cfg.Credential))
		must(t, os.Remove(q.r.path))
		q.holder.company, q.companies = domain, map[string]string{domain: ours}
		q.src = token.New(q.holder, token.Options{Scopes: keyholder.GraphScopes})
		q.events = nil
		q.start()
		q.pass(time.Hour)
		if n := q.count(askedAt); n != 1 || q.r.Status().NotHearing != "" {
			t.Errorf("Microsoft was asked %d times; %q", n, q.r.Status().NotHearing)
		}
		if _, err := os.Stat(q.r.path); err == nil {
			t.Error("the state file began before the enrolment")
		}
		q.fail = askedAt
		must(t, os.WriteFile(q.cfg.Credential, key, 0600))
		q.pass(time.Minute)
		if st := q.r.Status(); !st.Enrolled || st.NotHearing != "" || q.count(askedAt) != 1 {
			t.Errorf("enrolled %v: %q, and Microsoft was asked %d times", st.Enrolled, st.NotHearing, q.count(askedAt))
		}
	})
}

// The id that is kept belongs to the domain it was found for.
func TestAnotherDomainIsAskedForAnew(t *testing.T) {
	const second = "second.example"
	f := named(t, domain)
	f.poll()
	f.companies[second] = theirs
	f.set(second)
	f.poll()
	f.notice(1, f.message("1"), "created")
	f.poll()
	f.red(1, "company not ours")
	if n := f.count("GET /" + second + "/v2.0/.well-known/openid-configuration"); n != 1 || len(f.sent) != 0 {
		t.Errorf("Microsoft was asked %d times for the second domain, and gc got %d messages", n, len(f.sent))
	}
}

// Somebody mends the setting at the key holder while the service runs. The
// next token brings it, and the state file stays.
func TestAMendedSettingComesWithTheNextToken(t *testing.T) {
	inQuiet(t, time.Hour, time.Hour, func(q *quiet) {
		q.stop()
		q.holder.company = "common"
		q.src = token.New(q.holder, token.Options{Scopes: keyholder.GraphScopes})
		q.start()
		if st := q.r.Status(); !strings.HasPrefix(st.NotHearing, `The key holder is set to "common"`) {
			t.Errorf("the status says %q", st.NotHearing)
		}
		q.holder.mu.Lock()
		q.holder.company = ours
		q.holder.mu.Unlock()
		q.pass(time.Hour)
		q.line()
		q.pass(10 * time.Minute)
		if st := q.r.Status(); st.NotHearing != "" || !slices.Equal(q.arrived(), numbers(1)) {
			t.Errorf("after the next token the status says %q, and gc got %v", st.NotHearing, q.arrived())
		}
	})
}
