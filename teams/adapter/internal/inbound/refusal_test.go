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

// marker stands in every place that comes from the wire. None of it may get
// into the log or the status.
const marker = "MARKER-from-the-wire"

var fiveFields = []string{"subscriptionId", "subscriptionExpirationDateTime", "tenantId", "clientState", "lifecycleEvent"}

type refused struct {
	kind   string
	reason string
	change func(item, collection object)
	event  string // of a lifecycle row, reauthorizationRequired when empty
}

func (f *fixture) refusals() []refused {
	tokens := func(list ...any) func(object, object) {
		return func(_, collection object) { collection["validationTokens"] = list }
	}
	set := func(name string, v any) func(object, object) {
		return func(item, _ object) { item[name] = v }
	}
	signedOther := func() string {
		a, b := strings.Split(f.jwt(nil), "."), strings.Split(f.jwt(object{"oid": marker}), ".")
		return a[0] + "." + b[1] + "." + a[2]
	}
	var all []refused
	for _, kind := range []string{"lifecycle", "notification"} {
		all = append(all,
			refused{kind, "company absent", func(item, _ object) { delete(item, "tenantId") }, ""},
			refused{kind, "company not ours", set("tenantId", marker), ""},
			refused{kind, "token list shape", tokens(object{marker: marker}), ""},
			refused{kind, "token unreadable", tokens(marker), ""},
			refused{kind, "token key or signature", tokens(f.jwt(nil), signedOther()), ""},
			refused{kind, "token time", tokens(f.jwt(object{"exp": f.now.Add(-time.Second).Unix(), "sub": marker})), ""},
			refused{kind, "token audience", tokens(f.jwt(object{"aud": marker})), ""},
			refused{kind, "token company", tokens(f.jwt(object{"tid": marker})), ""},
			refused{kind, "token issuer or version", tokens(f.jwt(object{"iss": marker})), ""},
			refused{kind, "token publisher", tokens(f.jwt(object{"appid": marker})), ""},
			refused{kind, "clientState", set("clientState", marker), ""},
			refused{kind, "item shape", set("subscriptionId", object{marker: marker}), ""},
		)
	}
	return append(all,
		refused{"notification", "token missing", func(_, collection object) { delete(collection, "validationTokens") }, ""},
		refused{"notification", "resource", set("resource", marker), ""},
		refused{"lifecycle", "obsolete subscription", set("subscriptionId", marker), ""},
		refused{"lifecycle", "obsolete subscription", func(item, _ object) {
			item["subscriptionId"], item["lifecycleEvent"] = marker, "subscriptionRemoved"
		}, "subscriptionRemoved"},
		refused{"lifecycle", "lifecycle", set("lifecycleEvent", "missed"), "missed"},
		refused{"lifecycle", "lifecycle", set("lifecycleEvent", marker), "other"},
		refused{marker, "kind", func(object, object) {}, ""},
	)
}

// lifecycleRow is a request as Microsoft's page shows it, with two fields
// that the page does not show.
func (f *fixture) lifecycleRow(id int) (item, collection object) {
	f.lifecycle(id, "reauthorizationRequired")
	collection = f.rows[len(f.rows)-1]["payload"].(object)
	item = collection["value"].([]object)[0]
	item["subscriptionExpirationDateTime"] = marker
	item[marker], item[marker+"-too"] = marker, object{marker: marker}
	return item, collection
}

func quoted(s string) string {
	if strings.Contains(s, " ") {
		return `"` + s + `"`
	}
	return s
}

// Every refusal is one line with its own cause, in fixed words and numbers.
func TestARefusalNamesItsCause(t *testing.T) {
	f := setup(t)
	lines := map[string]string{}
	for i, c := range f.refusals() {
		var item, collection object
		if c.kind == "notification" {
			item = f.notice(i+1, f.message(marker), "created")
			item[marker] = marker
			collection = f.rows[0]["payload"].(object)
		} else {
			item, collection = f.lifecycleRow(i + 1)
			f.rows[0]["kind"] = c.kind
			if c.kind == marker {
				collection["validationTokens"] = []string{f.jwt(nil)}
			}
		}
		c.change(item, collection)
		want := "reason=" + quoted(c.reason) + " kind=" + c.kind
		switch c.kind {
		case marker:
			want = "reason=kind kind=other"
		case "notification":
			_, listed := collection["validationTokens"]
			want += " token_list=" + strconv.FormatBool(listed) + " names_message=" + strconv.FormatBool(c.reason != "resource") + " sealed_content=true"
		case "lifecycle":
			event := c.event
			if event == "" {
				event = "reauthorizationRequired"
			}
			there := slices.DeleteFunc(slices.Clone(fiveFields), func(name string) bool { return item[name] == nil })
			list := "false"
			if collection["validationTokens"] != nil {
				list = "true"
			}
			want += " event=" + event + " fields=" + quoted(strings.Join(there, " ")) + " token_list=" + list + " other_fields=2"
		}
		f.log.Reset()
		f.events = nil
		f.r.s.Confirmed = f.now.Add(-answers) // a request that passed would be answered
		before := f.r.Status().Rejected
		f.poll()
		got := strings.TrimSpace(f.log.String())
		_, line, _ := strings.Cut(got, `msg="Teams item dropped" `)
		if line != want {
			t.Errorf("%s, %s: the log says\n%s\nwant\n%s", c.kind, c.reason, got, want)
		}
		if was, ok := lines[line]; ok {
			t.Errorf("%q and %q give one line: %s", was, c.reason, line)
		}
		lines[line] = c.reason
		if len(f.rows) != 0 || f.count(post) != 0 || f.count(renew)+f.count(create) != 0 || f.r.Status().Rejected != before+1 {
			t.Errorf("%s, %s: not refused as before: %v", c.kind, c.reason, f.events)
		}
		status, _ := json.Marshal(f.r.Status())
		for _, secret := range []string{marker, f.sub["clientState"].(string)} {
			if strings.Contains(f.log.String()+string(status), secret) {
				t.Errorf("%s, %s: a value from the wire: %s %s", c.kind, c.reason, f.log.String(), status)
			}
		}
	}
}

// Go reads a field's name in any capitals, and so does the line in the log.
func TestAFieldInOtherCapitalsIsNamed(t *testing.T) {
	f := setup(t)
	item, _ := f.lifecycleRow(1)
	delete(item, "tenantId")
	delete(item, "clientState")
	item["TENANTID"], item["ClientState"] = marker, f.sub["clientState"]
	f.log.Reset()
	f.poll()
	want := `reason="company not ours" kind=lifecycle event=reauthorizationRequired fields="` + strings.Join(fiveFields, " ") + `" token_list=false other_fields=2` + "\n"
	if !strings.Contains(f.log.String(), want) || strings.Contains(f.log.String(), "TENANTID") {
		t.Errorf("the log says\n%swant\n%s", f.log.String(), want)
	}
}

func TestATokenOfAnotherVersionIsNamed(t *testing.T) {
	f := setup(t)
	f.notice(1, f.message("42"), "created")
	f.rows[0]["payload"].(object)["validationTokens"] = []string{f.jwt(object{"ver": marker})}
	f.poll()
	if !strings.Contains(f.log.String(), `reason="token issuer or version" kind=notification token_list=true names_message=true sealed_content=true`+"\n") || len(f.sent) != 0 {
		t.Errorf("the log says %s", f.log.String())
	}
}

func TestAnEmptyNoticeNamesItsKind(t *testing.T) {
	f := setup(t)
	f.log.Reset()
	for i, kind := range []string{"lifecycle", "notification"} {
		f.rows = append(f.rows, object{"id": i + 1, "kind": kind, "received_at": f.now.Unix(), "payload": object{"value": []object{}, marker: marker}})
	}
	f.poll()
	for _, want := range []string{
		`reason="empty collection" kind=lifecycle event=other fields="" token_list=false other_fields=0` + "\n",
		`reason="empty collection" kind=notification token_list=false names_message=false sealed_content=false` + "\n",
	} {
		if !strings.Contains(f.log.String(), want) || strings.Contains(f.log.String(), marker) {
			t.Errorf("the log says\n%swant\n%s", f.log.String(), want)
		}
	}
}

// What a notice without a token still holds, in yes and no: Microsoft may leave
// the sealed content out too.
func TestADroppedNoticeSaysWhatItHeld(t *testing.T) {
	f := setup(t)
	bare := func(id int, list any, drop ...string) {
		item := f.notice(id, f.message(marker), "created")
		for _, field := range drop {
			delete(item, field)
		}
		f.rows[0]["payload"].(object)["validationTokens"] = list
		f.poll()
	}
	f.log.Reset()
	bare(1, nil)
	bare(2, nil, "encryptedContent")
	bare(3, []string{}, "encryptedContent", "resource")
	for _, want := range []string{
		"token_list=false names_message=true sealed_content=true\n",
		"token_list=false names_message=true sealed_content=false\n",
		"token_list=true names_message=false sealed_content=false\n",
	} {
		if strings.Count(f.log.String(), `reason="token missing" kind=notification `+want) != 1 || strings.Contains(f.log.String(), marker) {
			t.Errorf("the log says\n%swant\n%s", f.log.String(), want)
		}
	}
}

// A request that passes is answered as before, with and without tokens.
func TestAGoodRequestToConfirmStillPasses(t *testing.T) {
	f := setup(t)
	f.now = f.now.Add(answers)
	f.lifecycleRow(1)
	_, collection := f.lifecycleRow(2)
	collection["validationTokens"] = []string{f.jwt(nil)}
	f.log.Reset()
	f.events = nil
	f.poll()
	if f.count(renew) != 1 || len(f.rows) != 0 || f.log.Len() != 0 {
		t.Fatalf("renewals %d, rows %d, log %s", f.count(renew), len(f.rows), f.log.String())
	}
}

// The fields of a state file that 0ad6650b wrote. Its counts stay, and new
// ones add up with them.
func TestStateFileOfTheReleaseBefore(t *testing.T) {
	f := setup(t)
	data, err := os.ReadFile(f.r.path)
	must(t, err)
	var now, old object
	must(t, json.Unmarshal(data, &now))
	old = object{}
	for _, name := range []string{"Key", "Certificate", "ClientState", "Subscription", "Account", "Retiring", "Expires", "Started", "LastRead",
		"LastDaily", "LastAck", "LastNotice", "Gap", "LastGap", "Cursor", "Results", "Order", "Rows", "Rejected", "Drops", "Waiting", "Kept",
		"Checked", "Unconfirmed"} {
		v, ok := now[name]
		if !ok {
			t.Fatalf("the state file lost %s", name)
		}
		old[name] = v
	}
	old["Drops"] = object{"validation token": 3, "clientState": 1, "self": 9, "system event": 4}
	data, err = json.Marshal(old)
	must(t, err)
	must(t, os.WriteFile(f.r.path, data, 0o600))
	f.restart()
	f.events = nil
	item := f.notice(1, f.message("42"), "created")
	delete(item, "tenantId")
	f.poll()
	if got := f.r.Status().Rejected; got != 5 || f.r.s.Drops["company absent"] != 1 || f.r.s.Drops["validation token"] != 3 {
		t.Errorf("dropped %d, by reason %v", got, f.r.s.Drops)
	}
	// It does not say when Microsoft last heard from the box.
	if f.count(renew) != 1 || f.count(create) != 0 {
		t.Errorf("the first cycle: %v", f.events)
	}
}
