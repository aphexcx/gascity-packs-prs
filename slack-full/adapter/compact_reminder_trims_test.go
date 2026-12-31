package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// compact_reminder_trims_test.go — one test per trim of the Slack reminder
// (the short envelope, the one-line reply command, Slack's own link labels,
// the company Reply line with the ref alone and mentions by name), each
// failing on the form before it.

// shortEnvelopeReminder renders a line the way gc does with envelope_format
// "short" and this pack's compact reply template.
func shortEnvelopeReminder(r inboundJournalRecord, payload string) string {
	return fmt.Sprintf("<system-reminder>\nSlack %s:\n\n- Example (human): %s\n\nts=%s (thread=%s)\n\nreply-to %s\n</system-reminder>",
		r.Channel, payload, r.MessageTS, r.ThreadTS, r.ThreadTS)
}

// registrationBodies runs registerAdapterOnStart against a fake gc that
// answers each request with the next of responses (status, body) and records
// every request body.
func registrationBodies(t *testing.T, responses ...[2]string) ([]map[string]any, error) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]any
	fakeGC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		mu.Lock()
		n := len(bodies)
		bodies = append(bodies, body)
		mu.Unlock()
		if n < len(responses) {
			var status int
			fmt.Sscan(responses[n][0], &status)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, responses[n][1])
		}
	}))
	defer fakeGC.Close()
	err := registerAdapterOnStart(context.Background(), config{gcAPIBase: fakeGC.URL, cityName: "test-city"},
		&startupGate{}, registrationRetryPolicy{time.Millisecond, time.Millisecond, 5 * time.Second})
	mu.Lock()
	defer mu.Unlock()
	return bodies, err
}

// TestRegistrationSendsShortEnvelope — the adapter asks gc for its short
// labels beside the reply template.
func TestRegistrationSendsShortEnvelope(t *testing.T) {
	bodies, err := registrationBodies(t)
	if err != nil || len(bodies) != 1 {
		t.Fatalf("registration: bodies=%v err=%v", bodies, err)
	}
	if got := bodies[0]["envelope_format"]; got != "short" {
		t.Errorf("envelope_format = %v, want short", got)
	}
	if got, _ := bodies[0]["reply_instructions"].(string); got == "" {
		t.Errorf("reply_instructions missing beside envelope_format: %v", bodies[0])
	}
}

// TestRegistrationEnvelopeCompatibility — a gc that knows the reply template
// but not envelope_format keeps the template and loses only the envelope; a
// gc that knows neither loses both, in one retry each.
func TestRegistrationEnvelopeCompatibility(t *testing.T) {
	const unknownEnvelope = `{"status":422,"code":"validation-failed","errors":[{"message":"unexpected property","location":"body.envelope_format"}]}`
	const unknownBoth = `{"status":422,"code":"validation-failed","errors":[{"message":"unexpected property","location":"body.reply_instructions"},{"message":"unexpected property","location":"body.envelope_format"}]}`
	for _, tc := range []struct {
		name     string
		response [2]string
		second   string
	}{
		{"envelope only", [2]string{"422", unknownEnvelope}, "template"},
		{"envelope 400", [2]string{"400", `json: unknown field "envelope_format"`}, "template"},
		{"both", [2]string{"422", unknownBoth}, "neither"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodies, err := registrationBodies(t, tc.response)
			if err != nil || len(bodies) != 2 {
				t.Fatalf("want one compatibility retry: bodies=%v err=%v", bodies, err)
			}
			if bodies[0]["envelope_format"] != "short" {
				t.Errorf("first attempt without the short envelope: %v", bodies[0])
			}
			_, envelope := bodies[1]["envelope_format"]
			_, template := bodies[1]["reply_instructions"]
			if envelope {
				t.Errorf("retry still sends envelope_format: %v", bodies[1])
			}
			if template != (tc.second == "template") {
				t.Errorf("retry reply_instructions present=%v, want %v: %v", template, tc.second == "template", bodies[1])
			}
		})
	}
}

// TestIngestionMatchesShortEnvelope — the transcript proofs of acked delivery
// read a line delivered in gc's short envelope, direct, queued and deferred,
// and still read the long form; a footer naming another line proves nothing.
func TestIngestionMatchesShortEnvelope(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	payload := "the actual ask"
	r := ingestionTestRecord("100.5", at, payload)
	short := shortEnvelopeReminder(r, payload)
	long := ingestionTestReminder(r, payload)
	for name, text := range map[string]string{"short": short, "long": long} {
		if !ingestionMatches(text, r) {
			t.Errorf("%s envelope: direct reminder not matched", name)
		}
		block := gcDeferredBlock(text)
		if !ingestionMatchesQueued(block, r) {
			t.Errorf("%s envelope: queued item not matched:\n%s", name, block)
		}
		if !ingestionMatchesDeferred(block, r) {
			t.Errorf("%s envelope: deferred session item not matched:\n%s", name, block)
		}
	}
	other := r
	other.MessageTS = "100.6"
	if ingestionMatches(short, other) || ingestionMatchesQueued(gcDeferredBlock(short), other) || ingestionMatchesDeferred(gcDeferredBlock(short), other) {
		t.Error("a short reminder for another line proved this one")
	}
}

// TestCompanyReplyLineCarriesRefAlone — K1 prints the turn ref alone; a seat
// whose prompt lacks the fragment's command (View.FullReply) gets the whole
// command on every reminder.
func TestCompanyReplyLineCarriesRefAlone(t *testing.T) {
	turn := companyCurrentTurn{
		SchemaVersion: 1, TurnRef: "gct-0123456789abcdef0123", Session: "ollie-main",
		ChannelID: testChannel, TS: "1700000000.000500", ThreadRootTS: "1700000000.000500", Kind: wakeKindAmbient, Agent: "ollie",
	}
	in := companyReminderInput{Kind: wakeKindAmbient, AuthorID: "Uhuman", Text: "status", Turn: &turn,
		Hydration: companyHydration{ContextStatus: companyContextAvailable}}
	got := renderCompanyReminder(in)
	if !strings.HasSuffix(got, "\nReply: --turn-ref "+turn.TurnRef+"\n</system-reminder>") || strings.Contains(got, "gc slack reply-current") {
		t.Errorf("K1 is not the ref alone:\n%s", got)
	}
	in.View = &companyRenderView{FullReply: true}
	got = renderCompanyReminder(in)
	if !strings.HasSuffix(got, "\nReply: gc slack reply-current --turn-ref "+turn.TurnRef+" --body-file <file>\n</system-reminder>") {
		t.Errorf("a seat without the fragment lost the whole command:\n%s", got)
	}
}

// TestPromptReplyCheck — the gateway's per-agent prompt check: an agent
// whose rendered prompt carries the fragment's sentence gets the short line;
// one without it, one whose check failed and one whose check has not
// finished get the whole command; a nil check (bare test gateways) none.
func TestPromptReplyCheck(t *testing.T) {
	release := make(chan struct{})
	c := &promptReplyCheck{
		results: make(map[string]promptReplyResult),
		pending: make(map[string]bool),
		marker:  promptCompanyReplyMarker,
		path:    "company",
		now:     time.Now,
		render: func(_ context.Context, agent string) (string, error) {
			switch agent {
			case "with":
				return "You are bound to Slack.\n" + promptCompanyReplyMarker + " (or the whole command).", nil
			case "without":
				return "A prompt with no Slack fragment.", nil
			case "slow":
				<-release
				return promptCompanyReplyMarker, nil
			}
			return "", errors.New("agent not in city config")
		},
	}
	for _, agent := range []string{"with", "without", "broken"} {
		c.check(agent)
	}
	for agent, want := range map[string]bool{"with": false, "without": true, "broken": true, "": true} {
		if got := c.lacksCommand(agent); got != want {
			t.Errorf("lacksCommand(%q) = %v, want %v", agent, got, want)
		}
	}
	if !c.lacksCommand("slow") {
		t.Error("an unfinished check must give the whole command")
	}
	close(release)
	waitFor(t, "slow check", func() bool { return !c.lacksCommand("slow") })
	snap := c.snapshot()
	if !snap["with"].HasCommand || snap["without"].HasCommand || snap["broken"].Error == "" {
		t.Errorf("snapshot = %+v", snap)
	}
	var none *promptReplyCheck
	if none.lacksCommand("anyone") {
		t.Error("a nil check must not force the whole command")
	}
}

// TestSlackV0CarriesReplyCommands — the fragment carries both reply commands
// the short lines rely on, and the sentence the prompt check looks for.
func TestSlackV0CarriesReplyCommands(t *testing.T) {
	b, err := os.ReadFile("../template-fragments/slack-v0.template.md")
	if err != nil {
		t.Fatal(err)
	}
	fragment := string(b)
	for _, want := range []string{
		promptCompanyReplyMarker,
		"gc slack reply-current --conversation-id <channel> --reply-to <ts> --body-file <path>",
		"gc slack reply-current --turn-ref <turn_ref> --body-file <path>",
		"starts with `Slack <channel>:`",
	} {
		if !strings.Contains(fragment, want) {
			t.Errorf("slack-v0 fragment missing %q", want)
		}
	}
}

// TestRewriteSlackAutoLinkLabels — Slack's own labels shrink to the address;
// a label a person chose stays.
func TestRewriteSlackAutoLinkLabels(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"see <https://example.com/a/b|example.com/a/b> now", "see https://example.com/a/b now"},
		{"<https://example.com/|example.com>", "https://example.com/"},
		{"<http://example.com/x|example.com/x>", "http://example.com/x"},
		{"<https://example.com/x|https://example.com/x>", "https://example.com/x"},
		{"mail <mailto:ada@example.com|ada@example.com>", "mail mailto:ada@example.com"},
		{"<https://example.com/r|the report>", "<https://example.com/r|the report>"},
		{"<https://example.com/r|example.com/other>", "<https://example.com/r|example.com/other>"},
		{"<https://example.com/plain>", "<https://example.com/plain>"},
		{"<@U0AAAAAH1|ada> and <#C0AAAAAAA|general>", "<@U0AAAAAH1|ada> and <#C0AAAAAAA|general>"},
		{"two <https://a.example/1|a.example/1> <https://b.example/2|b.example/2>", "two https://a.example/1 https://b.example/2"},
	} {
		if got := rewriteSlackAutoLinkLabels(tc.in); got != tc.want {
			t.Errorf("rewriteSlackAutoLinkLabels(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestMainPathShortensAutoLinkLabels — the main session's text slot prints a
// pasted address once.
func TestMainPathShortensAutoLinkLabels(t *testing.T) {
	stub := &gcRouterStub{}
	gcSrv := httptest.NewServer(stub.handler())
	t.Cleanup(gcSrv.Close)
	cfg := coalescingTestConfig(gcSrv.URL, time.Hour)
	env := humanEnvelope(t, "Ev1", "D0DMCHANNEL", "100.000001",
		"look at <https://example.com/a/b|example.com/a/b> and <https://example.com/r|the report>")
	processSlackEvent(cfg, newTestHandleAliasRegistry(t), nil, nil, nil, nil, env, func() {})
	got := stub.snapshotInbounds()
	if len(got) != 1 {
		t.Fatalf("inbounds = %d, want 1", len(got))
	}
	if !strings.Contains(got[0].Text, "look at https://example.com/a/b and <https://example.com/r|the report>") {
		t.Errorf("main path text slot:\n%s", got[0].Text)
	}
}

// TestCompanyReminderMentionsByNameAndLinks — a company reminder prints a
// mention as @name from the frozen names (an id with no name keeps Slack's
// token) and Slack's own link labels as the address, in the text and in the
// quoted context alike.
func TestCompanyReminderMentionsByNameAndLinks(t *testing.T) {
	hy := companyHydration{
		ContextStatus: companyContextAvailable,
		Excerpt: []companyExcerptLine{
			{TS: "1700000000.000101", User: "U0AAAAAH1", Text: "ping <@U0AAAAAH3> about <https://example.com/a|example.com/a>"},
		},
		Names: map[string]string{"U0AAAAAH1": "Bo", "U0AAAAAH3": "Cy"},
	}
	got := renderCompanyReminder(companyReminderInput{
		Kind: wakeKindAmbient, AuthorID: "U0AAAAAH1", ChannelID: testChannel, OriginTS: "1700000000.000500",
		Text:      "<@U0AAAAAH3> and <@U0NONAME> see <https://example.com/b|example.com/b> or <https://example.com/r|the report>",
		Hydration: hy,
	})
	for _, want := range []string{
		"@Bo: ping @Cy about https://example.com/a",
		// The sender's slot passes through the boundary neutralizer, as
		// every interpolated field does.
		neutralizeMarkupBoundaries("@Cy and <@U0NONAME> see https://example.com/b or <https://example.com/r|the report>"),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("company reminder missing %q:\n%s", want, got)
		}
	}
}

// TestFreezeCompanyNamesResolvesMentions — the names frozen with a
// hydration cover the users its message and context mention.
func TestFreezeCompanyNamesResolvesMentions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := map[string]string{"U0AAAAAH3": "Cy", "U0AAAAAH4": "Di"}[r.URL.Query().Get("user")]
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "user": map[string]any{"profile": map[string]any{"display_name": name}}})
	}))
	t.Cleanup(srv.Close)
	prev := slackAPIBase
	slackAPIBase = srv.URL
	t.Cleanup(func() { slackAPIBase = prev })

	g := &companyGateway{cfg: config{slackBotToken: "xoxb-test", userNames: newUserNameCache()}}
	h := companyHydration{Excerpt: []companyExcerptLine{{TS: "1.0", User: "U0AAAAAH1", Text: "cc <@U0AAAAAH4>"}}}
	g.freezeCompanyNames(nil, CompanyMessage{UserID: "U0AAAAAH1", Text: "hi <@U0AAAAAH3|cy>"}, &h)
	if h.Names["U0AAAAAH3"] != "Cy" || h.Names["U0AAAAAH4"] != "Di" {
		t.Errorf("mentioned users not frozen: %v", h.Names)
	}
}

// TestCompanyViewChecksOnlyOwnCitySeats — the prompt check renders this
// city's agents (gc prime runs in the adapter's city), so a seat bound in
// another city can never borrow a same-named local agent's result: it gets
// the whole command. A seat of this city gets its own agent's result.
func TestCompanyViewChecksOnlyOwnCitySeats(t *testing.T) {
	c := &promptReplyCheck{
		results: map[string]promptReplyResult{"mayor": {HasCommand: true}},
		pending: make(map[string]bool),
		now:     time.Now,
		render:  func(context.Context, string) (string, error) { return "", errors.New("not rendered in this test") },
	}
	g := &companyGateway{cfg: config{cityName: "home"}, deliveredLines: newDeliveredIDs(), turnRules: newOncePerChannel(), promptCheck: c}
	h := companyHydration{ContextStatus: companyContextAvailable}
	for _, tc := range []struct {
		city string
		want bool
	}{{"", false}, {"home", false}, {"team-b", true}} {
		view := g.companyTargetView(nil, TargetDelivery{City: tc.city, Session: "mayor-main", Agent: "mayor"}, testChannel, "1700000000.000500", h, companyContextObservation{})
		if view.FullReply != tc.want {
			t.Errorf("city %q: FullReply = %v, want %v", tc.city, view.FullReply, tc.want)
		}
	}
	b := &CompanyBindings{byPair: map[string]*CompanyBinding{
		"a": {Room: "r", Agent: "mayor"},
		"b": {Room: "r", Agent: "scout", City: "team-b"},
		"c": {Room: "r", Agent: "clerk", City: "home"},
	}}
	if got := fmt.Sprint(b.boundAgents("home")); got != "[clerk mayor]" {
		t.Errorf("boundAgents(home) = %s, want this city's agents only", got)
	}
}

// TestChannelReplyGuardFallsBackOnce — the main path's guard learns each
// recipient from gc's receipt, checks its agent once, and when the compact
// line is registered and an agent lacks the command registers the whole line
// once, retrying a failed registration; GET /reply-check reports it all.
func TestChannelReplyGuardFallsBackOnce(t *testing.T) {
	var mu sync.Mutex
	var registrations int
	g := &channelReplyGuard{
		check: &promptReplyCheck{
			results: make(map[string]promptReplyResult), pending: make(map[string]bool),
			marker: promptChannelReplyMarker, path: "channel", now: time.Now,
			render: func(_ context.Context, agent string) (string, error) {
				if agent == "mayor" {
					return "Reply with: " + promptChannelReplyMarker, nil
				}
				return "a prompt without the Slack fragment", nil
			},
		},
		sessions:   make(map[string]bool),
		retryWaits: []time.Duration{0},
		templateOf: func(sid string) (string, error) {
			return map[string]string{"s1": "mayor", "s2": "bare", "s3": "bare"}[sid], nil
		},
		reregister: func() error {
			mu.Lock()
			defer mu.Unlock()
			registrations++
			if registrations == 1 {
				return errors.New("gc restarting")
			}
			return nil
		},
	}
	g.check.onLacks = g.fallBack
	g.registered(slackReplyInstructionsCompactTemplate)
	calls := func() int { mu.Lock(); defer mu.Unlock(); return registrations }

	g.observe(deliveryReceipt{targetSessionID: "s1"})
	waitFor(t, "mayor checked", func() bool { _, ok := g.check.snapshot()["mayor"]; return ok })
	if calls() != 0 {
		t.Fatalf("an agent with the command re-registered the line")
	}
	g.observe(deliveryReceipt{members: []deliveryReceiptMember{{SessionID: "s2"}}})
	waitFor(t, "fallback registered", func() bool { return calls() == 2 })
	waitFor(t, "whole line in effect", func() bool { g.mu.Lock(); defer g.mu.Unlock(); return !g.compact })
	g.observe(deliveryReceipt{targetSessionID: "s3"})
	time.Sleep(50 * time.Millisecond)
	if calls() != 2 {
		t.Errorf("registrations = %d, want one failed and one successful", calls())
	}

	srv := httptest.NewServer(handleReplyCheck(config{channelReplyGuard: g}))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var st replyCheckStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if st.Registered != "full" || !st.FellBack || !st.Channel["mayor"].HasCommand || st.Channel["bare"].HasCommand {
		t.Errorf("reply-check = %+v", st)
	}

	// With the whole line registered (the default), a lacking agent is only
	// reported: nothing is registered again.
	full := &channelReplyGuard{check: &promptReplyCheck{
		results: make(map[string]promptReplyResult), pending: make(map[string]bool),
		marker: promptChannelReplyMarker, path: "channel", now: time.Now,
		render: func(context.Context, string) (string, error) { return "no fragment", nil },
	}, sessions: make(map[string]bool), templateOf: func(string) (string, error) { return "bare", nil },
		reregister: func() error { t.Error("the whole line re-registered while already registered"); return nil }}
	full.check.onLacks = full.fallBack
	full.registered(slackReplyInstructionsTemplate)
	full.observe(deliveryReceipt{targetSessionID: "s9"})
	waitFor(t, "bare checked", func() bool { _, ok := full.check.snapshot()["bare"]; return ok })
	var unarmed *channelReplyGuard
	unarmed.observe(deliveryReceipt{targetSessionID: "s1"})
}

// TestCompanyDeliveryFreezesFullReply — a seat whose prompt lacks the command
// gets the whole command, and a redrive repeats the frozen bytes even after
// its check result changes.
func TestCompanyDeliveryFreezesFullReply(t *testing.T) {
	h, gc := companyContextHarness(t, map[string][]companyExcerptLine{})
	check := &promptReplyCheck{results: map[string]promptReplyResult{}, pending: make(map[string]bool), now: time.Now,
		render: func(context.Context, string) (string, error) { return "", errors.New("not rendered in this test") }}
	for _, agent := range []string{"ollie", "riley"} {
		check.results[agent] = promptReplyResult{HasCommand: false}
	}
	h.gw.promptCheck = check
	clk := laterTries(h)
	gc.respStatus = func(n int) int {
		if n == 0 {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	}
	origin := ReceiptOrigin{TeamID: testTeamID, ChannelID: testChannelID, TS: "1700000000.000700"}
	admitAmbient(t, h, origin.TS, "hello")
	check.mu.Lock()
	for agent := range check.results {
		check.results[agent] = promptReplyResult{HasCommand: true}
	}
	check.mu.Unlock()
	clk.advance(time.Minute)
	h.gw.deliverReceipt(origin)
	h.wait()

	calls := gc.sessionCalls()
	if len(calls) != 2 {
		t.Fatalf("attempts = %d, want 2", len(calls))
	}
	if !strings.Contains(calls[0].body, "\nReply: gc slack reply-current --turn-ref ") || !strings.Contains(calls[0].body, " --body-file <file>\n</system-reminder>") {
		t.Errorf("a seat without the command got the short Reply line:\n%s", calls[0].body)
	}
	if calls[0].body != calls[1].body {
		t.Errorf("redrive diverged after the check result changed:\n%s\n---\n%s", calls[0].body, calls[1].body)
	}
}

// TestRedriveMovingSeatToAnotherCityDropsView — a redrive that keeps a
// target's session but moves it to another city drops the view frozen for
// this city (its whole-command decision and its turn-rules claim), so the
// next POST freezes one for the new city.
func TestRedriveMovingSeatToAnotherCityDropsView(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	bf := baseBindingsFile()
	bf.Bindings[0].City = "team-b"
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	key := companyBoundTargetKeyPrefix + "ollie-main"
	r := admitTargetsReceipt(t, h, "1700000000.001040", map[string]TargetDelivery{
		key: {
			Kind: "ambient", Status: companyTargetFailed, Detail: "attempts_exhausted",
			Agent: "ollie", Session: "ollie-main",
			IdempotencyKey: companyIdempotencyKey("in-x", "ollie-main"),
			View:           &companyRenderView{Rules: true},
		},
	})
	h.gw.turnRules.first("ollie-main") // the claim the frozen view holds
	if _, err := h.gw.applyRedrive(r, companyRedriveRequest{Origin: &r.Origin, IncludeFailed: true}); err != nil {
		t.Fatalf("applyRedrive: %v", err)
	}
	got, _ := h.gw.store().Get(r.Origin)
	td := got.Targets[h.gw.boundTargetKey("team-b", "ollie-main")]
	if len(got.Targets) != 1 || td.City != "team-b" || td.View != nil {
		t.Errorf("target after the city move = city %q view %+v, want team-b with no view", td.City, td.View)
	}
	if !h.gw.turnRules.first("ollie-main") {
		t.Error("the old city's turn-rules claim was not re-armed")
	}
}

// TestRedriveMovingCityKeepsFailedAttemptsView — a redrive that moves a
// failed target to another city clears the view it froze for the old one, but
// the stored receipt keeps it with that city: what the failed attempt's body
// counted, whether it carried the turn rules and which Reply line it had can
// still be read. A second move adds its view and loses none, and a target
// that never froze a view gets no entry.
func TestRedriveMovingCityKeepsFailedAttemptsView(t *testing.T) {
	gc := newFakeGC(t)
	df := baseDirectoryFile()
	bf := baseBindingsFile()
	h := newCompanyHarness(t, gc.server.URL, &df, &bf, 4)
	setFixedClock(h)
	// Only team-c can be reached: a POST to team-b fails for good.
	h.gw.cfg.companyCityAPIs = map[string]string{"team-c": gc.server.URL}

	ollie, riley := companyBoundTargetKeyPrefix+"ollie-main", companyBoundTargetKeyPrefix+"riley-main"
	first := &companyRenderView{
		Delivered: []string{"1700000000.001010", "1700000000.001020"},
		Rules:     true, FullReply: true, Mark: "mark-1", Record: "record-1",
	}
	failed := func(agent, session string, view *companyRenderView) TargetDelivery {
		return TargetDelivery{
			Kind: "ambient", Status: companyTargetFailed, Detail: "attempts_exhausted",
			Agent: agent, Session: session, IdempotencyKey: "ingress:frozen:" + session, View: view,
		}
	}
	r := admitTargetsReceipt(t, h, "1700000000.001050", map[string]TargetDelivery{
		ollie: failed("ollie", "ollie-main", first),
		riley: failed("riley", "riley-main", nil),
	})

	type pastView struct {
		City string             `json:"city"`
		View *companyRenderView `json:"view"`
	}
	type storedTarget struct {
		Session   string             `json:"session"`
		City      string             `json:"city"`
		Status    string             `json:"status"`
		View      *companyRenderView `json:"view"`
		PastViews []pastView         `json:"past_views"`
	}
	// redriveTo binds both seats to city, redrives the receipt through the
	// handler, lets the delivery end and reads the targets from the receipt's file,
	// which files them under session and city. The result has them by session.
	redriveTo := func(city string) map[string]storedTarget {
		t.Helper()
		for i := range bf.Bindings {
			bf.Bindings[i].City = city
		}
		if err := os.WriteFile(h.bindPath, marshalBindings(t, bf), 0o600); err != nil {
			t.Fatalf("write bindings: %v", err)
		}
		if err := h.bindStore.Load(h.bindPath, h.dirStore.Snapshot()); err != nil {
			t.Fatalf("load bindings: %v", err)
		}
		if code, out := doRedrive(t, h, map[string]any{"receipt": r.ID, "include_failed": true}); code != http.StatusOK {
			t.Fatalf("redrive to %s: HTTP %d, body=%+v", city, code, out)
		}
		h.wait()
		data, err := os.ReadFile(h.receipts.pathForID(r.ID))
		if err != nil {
			t.Fatalf("read the stored receipt: %v", err)
		}
		var stored struct {
			Targets map[string]storedTarget `json:"targets"`
		}
		if err := json.Unmarshal(data, &stored); err != nil {
			t.Fatalf("decode the stored receipt: %v", err)
		}
		bySession := map[string]storedTarget{}
		for _, td := range stored.Targets {
			bySession[companyBoundTargetKeyPrefix+td.Session] = td
		}
		if len(stored.Targets) != 2 || len(bySession) != 2 {
			t.Fatalf("stored targets = %+v, want one for each seat", stored.Targets)
		}
		return bySession
	}

	b := redriveTo("team-b")
	if b[ollie].City != "team-b" || b[ollie].Status != companyTargetFailed || b[ollie].View == nil {
		t.Fatalf("target after the first move = %+v, want failed in team-b with a view of its own", b[ollie])
	}
	want := []pastView{{City: "", View: first}}
	if !reflect.DeepEqual(b[ollie].PastViews, want) {
		t.Errorf("past views after the first move = %+v, want the failed attempt's view %+v", b[ollie].PastViews, *first)
	}
	if len(b[riley].PastViews) != 0 {
		t.Errorf("a target that had no view got past views %+v", b[riley].PastViews)
	}

	c := redriveTo("team-c")
	if c[ollie].City != "team-c" || c[ollie].Status != companyTargetDelivered {
		t.Fatalf("target after the second move = %+v, want delivered in team-c", c[ollie])
	}
	want = append(want, pastView{City: "team-b", View: b[ollie].View})
	if !reflect.DeepEqual(c[ollie].PastViews, want) {
		t.Errorf("past views after the second move and its delivery = %+v, want both failed attempts' views", c[ollie].PastViews)
	}
}
