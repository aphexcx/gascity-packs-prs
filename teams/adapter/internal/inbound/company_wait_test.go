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

// waiting gives a test a box that nobody has enrolled yet, and the way to
// enrol it.
func inWaiting(t *testing.T, company string, test func(q *quiet, enrol func())) {
	inQuiet(t, time.Hour, time.Hour, func(q *quiet) {
		q.stop()
		key, err := os.ReadFile(q.cfg.Credential)
		must(t, err)
		must(t, os.Remove(q.cfg.Credential))
		must(t, os.Remove(q.r.path))
		q.holder.company, q.holder.ends = company, time.Now().Add(time.Hour)
		q.src = token.New(q.holder, token.Options{Scopes: keyholder.GraphScopes})
		q.sub, q.until, q.events = nil, time.Time{}, nil
		test(q, func() { must(t, os.WriteFile(q.cfg.Credential, key, 0600)) })
		// A box that waits asks for its wake socket once more when it stops.
		q.hang = ""
		q.turn.Unlock()
		q.stop()
		q.stop = func() {}
	})
}

// The enrolment is noticed within the two seconds of its look, however long
// Microsoft or the key holder takes, and what people write from then on is
// read from the chat's history.
func TestNothingHoldsTheEnrolmentUp(t *testing.T) {
	for _, tc := range []struct {
		name, company string
		slow          time.Duration
	}{{"Microsoft", domain, 0}, {"the key holder", ours, 12 * time.Second}} {
		t.Run(tc.name, func(t *testing.T) {
			inWaiting(t, tc.company, func(q *quiet, enrol func()) {
				q.companies, q.holder.slow = map[string]string{domain: ours}, tc.slow
				if tc.slow == 0 {
					q.hang = askedAt
				}
				q.start()
				q.pass(3 * time.Second)
				enrol()
				enrolled := time.Now()
				q.pass(3 * time.Second)
				if !q.r.Status().Enrolled {
					t.Error("the enrolment was not noticed within three seconds")
				}
				q.pass(time.Second)
				q.line()
				q.hang = ""
				q.pass(2 * time.Minute)
				if got := q.arrived(); !slices.Equal(got, numbers(1)) || q.r.Status().NotHearing != "" {
					t.Errorf("gc got %v, and the status says %q", got, q.r.Status().NotHearing)
				}
				if late := q.r.s.Started.Sub(enrolled); late < 0 || late > 2*time.Second {
					t.Errorf("the history begins %v after the enrolment", late)
				}
			})
		})
	}
}

// A box says ready only when it knows its company: not while the first look
// is under way, and not when the key holder names none.
func TestNeverReadyWithoutACompany(t *testing.T) {
	const none = "The key holder does not say which company the box is set to, so no message from Teams is read; " +
		"set the key holder to the company's id or to one of its domains, and restart the service"
	const looking = "The adapter does not know yet whose messages this box takes, so no message from Teams is read yet; " +
		"it asks again by itself, and nobody has to act unless this lasts"
	for _, enrolled := range []bool{false, true} {
		name := "waiting"
		if enrolled {
			name = "enrolled"
		}
		t.Run(name, func(t *testing.T) {
			for company, want := range map[string]string{"none": none, domain: looking} {
				inWaiting(t, company, func(q *quiet, enrol func()) {
					q.companies, q.hang = map[string]string{domain: ours}, askedAt
					if enrolled {
						enrol()
					}
					q.start()
					for range 7 {
						if st := q.r.Status(); st.NotHearing == "" {
							t.Errorf("%s: ready without a company", company)
						}
						q.pass(2 * time.Second)
					}
					if st := q.r.Status(); st.NotHearing != want {
						t.Errorf("%s: the status says %q\nwant %q", company, st.NotHearing, want)
					}
				})
			}
		})
	}
}

// The account changes while the reader runs, and the key holder names no
// company for the new one. What the reader knew belongs to the old account: it
// reads no chat with the new one's token, hands nothing on and acknowledges
// nothing.
func TestAnotherAccountWithoutACompanyIsNotRead(t *testing.T) {
	for _, setting := range []string{ours, domain} {
		t.Run(setting, func(t *testing.T) {
			f := named(t, setting)
			f.poll()
			sign := func(id string, info object) {
				info["client_id"], info["signed_in"], info["subject"] = "our-app", true, object{"id": id}
				f.kh.SetInfo(info)
				f.who, f.now = id, f.now.Add(time.Hour)
			}
			sign("other", object{})
			f.fail, f.failCode = renew, 403
			f.r.s.LastDaily = f.now.Add(-25 * time.Hour)
			m := f.message("1")
			f.messages = append(f.messages, m)
			f.notice(1, m, "created")
			f.rows[0]["payload"].(object)["validationTokens"] = []string{f.jwt(object{"exp": f.now.Add(24 * time.Hour).Unix()})}
			f.events = nil
			for range 3 {
				if f.r.cycle(t.Context()) == nil {
					t.Error("the cycle went on")
				}
				f.now = f.now.Add(time.Minute)
			}
			for _, e := range f.events {
				if e != "GET /v1.0/me" {
					t.Errorf("without a company the reader asked for %s", e)
				}
			}
			if len(f.sent) != 0 || len(f.rows) != 1 {
				t.Errorf("gc got %d messages, and %d rows wait", len(f.sent), len(f.rows))
			}
			if got := f.r.Status().NotHearing; !strings.HasPrefix(got, "The key holder does not say which company") {
				t.Errorf("the status says %q", got)
			}
			// The first account is back. The notice that waited brings the
			// message: the history does not have it any more.
			sign("self", object{"tenant": setting})
			f.fail, f.messages = "", nil
			f.poll()
			if st := f.r.Status(); st.NotHearing != "" || len(f.sent) != 1 || len(f.rows) != 0 || st.Rejected != 0 {
				t.Errorf("%q, gc got %d messages, %d rows wait, %d dropped", st.NotHearing, len(f.sent), len(f.rows), st.Rejected)
			}
		})
	}
	t.Run("waiting", func(t *testing.T) {
		inWaiting(t, ours, func(q *quiet, _ func()) {
			q.start()
			q.pass(5 * time.Second)
			if got := q.r.Status().NotHearing; got != "" {
				t.Errorf("with a company the status says %q", got)
			}
			q.holder.mu.Lock()
			q.holder.company = "none"
			q.holder.mu.Unlock()
			q.pass(time.Hour)
			if got := q.r.Status().NotHearing; !strings.HasPrefix(got, "The key holder does not say which company") {
				t.Errorf("without one the status says %q", got)
			}
		})
	})
}

// Microsoft is asked for the company's id again when the next try is due. A
// wake from the gateway brings a cycle and no such question. The test counts
// these questions alone: every cycle without a company also asks /me.
func TestAWakeDoesNotAskMicrosoftAgain(t *testing.T) {
	for _, tc := range []struct {
		after string
		want  int // questions for the company's id within three minutes
	}{{"", 6}, {"60", 3}, {"100000", 1}} {
		f := setup(t)
		f.set(domain)
		f.fail, f.failCode, f.after = askedAt, 429, tc.after
		for range 36 {
			if f.r.cycle(t.Context()) == nil {
				t.Fatal("went on without a company")
			}
			f.now = f.now.Add(5 * time.Second)
		}
		if n := f.count(askedAt); n != tc.want {
			t.Errorf("Retry-After %q: Microsoft was asked for the company's id %d times in three minutes, want %d", tc.after, n, tc.want)
		}
		f.fail, f.after, f.companies = "", "", map[string]string{domain: ours}
		f.now = f.now.Add(time.Hour)
		f.poll()
	}
}

// The wait for the next question belongs to the domain that was asked for. A
// mended one is asked for at once.
func TestAMendedDomainIsAskedForAtOnce(t *testing.T) {
	f := setup(t)
	f.companies = map[string]string{domain: ours}
	if f.r.findCompany(t.Context(), "mistyped.example") == nil {
		t.Fatal("a wrong domain was found")
	}
	if err := f.r.findCompany(t.Context(), domain); err != nil {
		t.Errorf("the right domain waited: %v", err)
	}
}

// The organization is the company of the account itself, as its own row in
// the chat has it. The key holder's company is the app's, and that can be
// another one.
func TestTheOrganizationIsTheAccountsOwnCompany(t *testing.T) {
	f := setup(t)
	for i, tc := range []struct{ own, sender, want string }{
		{theirs, ours, "external"},
		{theirs, theirs, "organization"},
		{strings.ToUpper(theirs), theirs, "organization"},
		{ours, ours, "organization"},
		{ours, theirs, "external"},
		{"", ours, "external"},
	} {
		f.own = tc.own
		f.members = []object{{"userId": "member", "tenantId": tc.sender, "roles": []string{"owner"}}}
		m := f.message(strconv.Itoa(i))
		m["from"].(object)["user"].(object)["tenantId"] = tc.sender
		f.notice(i+1, m, "created")
		f.poll()
		if len(f.sent) != i+1 || f.said() != tc.want {
			t.Errorf("the account is of %q, the sender of %q: %s, want %s", tc.own, tc.sender, f.said(), tc.want)
		}
	}
}

// Between two daily looks the chats are listed once more. A line that was
// thrown away in a chat that began after that comes with the next daily look.
func TestAThrownAwayLineInANewChatCanWaitForTheDailyLook(t *testing.T) {
	f := setup(t)
	f.r.s.LastExtra = f.now.Add(time.Second)
	f.lost()
	f.now = f.now.Add(time.Minute)
	m := f.message("3")
	f.messages = append(f.messages, m)
	f.notice(3, m, "created")
	f.poll()
	if got := f.texts(); !slices.Equal(got, []string{"1", "3"}) {
		t.Errorf("gc got %v", got)
	}
	f.now = f.now.Add(24 * time.Hour)
	f.poll()
	if got := f.texts(); !slices.Equal(got, numbers(3)) {
		t.Errorf("after the daily look gc got %v", got)
	}
}
