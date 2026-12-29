package main

import (
	"cmp"
	"log"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// named_seats.go: a person's line that names a seat reaches that seat (gp-tbsgf).
//
// A person names a seat in one of three ways:
//
//   - by the mention of the seat's own Slack app. Slack writes the bot user's id
//     into the text, whichever app brings the line;
//   - by the display name the seat posts under (gc slack identity), with or
//     without "@". Of "Name, Title" the name alone counts too. Slack makes no
//     mention of such a name when the seat posts by the shared app;
//   - by its handle, only with "@": a handle alias, a handle that "gc slack
//     bind-room" gave in any room, or the agent's name in the company directory.
//     Handles are ordinary words such as "ops". The room of the line goes first: when
//     it gave the handle itself, the same handle of another room does not count.
//
// The seat gets a copy of its own on the mention-only lane, in every channel the
// adapter reads. Everybody else gets the line as before. A seat that has the line
// already (gc gives it the room, a handle address reaches it, it is a member of the
// directory room) gets no second one. In a directory room a member that is named
// is woken as targeted, and a mention keeps the rules it has there
// (company_routing.go).

// seatRef is a seat that a line names, by what the adapter's own records say.
type seatRef struct {
	agent   string // the directory agent, for a mention or the agent's name
	session string // gc's id of a session, or a name of it
	// durable is a name that outlives the session (lastingName): gc finds the
	// seat's present session by it. The line is posted to it.
	durable string
	others  []string // further names of the session
	word    int      // the refs of one name in the line share it
	handle  bool     // the name is a handle: the seat was given it on purpose
	// claim is the session as the record names it that gave the ref. Slack's two
	// copies of a line claim the seat by it, so it takes nothing from gc: gc can
	// answer for one copy and be silent for the other.
	claim  string
	room   string // the room that "gc slack bind-room" gave the handle in
	fromGC bool   // gc's list has the handle (room_handles.go)
}

func (r seatRef) binding() mentionOnlyBinding {
	b := mentionOnlyBinding{SessionID: cmp.Or(r.durable, r.session), namedAs: r.claim}
	return mergeBindingIdentifiers(b, append([]string{r.session}, r.others...))
}

// seatName is one name a seat answers to.
type seatName struct {
	words  []string
	atOnly bool // a handle
	ref    seatRef
}

// slackTokenRE matches what Slack puts in angle brackets: mentions, channels and
// links, with their labels. An "<" that a person typed arrives as "&lt;".
var slackTokenRE = regexp.MustCompile(`<[^<>]*>`)

var slackUnescape = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")

type lineWord struct {
	text string
	at   bool // "@" stands before it
}

func inWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) }

// lineWords cuts text into words. One of the signs in "ops-lead", "ops_lead",
// "Robin's" and "robin.example" does not end a word, so that a name inside a
// longer word is none. The host of "x@robin" is left empty.
func lineWords(text, prefix string) (words []lineWord) {
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if !inWord(r) {
			i += size
			continue
		}
		start, end := i, i
		for end < len(text) {
			r, size := utf8.DecodeRuneInString(text[end:])
			if inWord(r) {
				end += size
				continue
			}
			next, _ := utf8.DecodeRuneInString(text[end+size:])
			if !strings.ContainsRune("-_'’.", r) || !inWord(next) {
				break
			}
			end += size
		}
		w := lineWord{text: text[start:end]}
		for _, sign := range []string{"@", prefix} {
			if before, found := strings.CutSuffix(text[:start], sign); found && sign != "" {
				if last, _ := utf8.DecodeLastRuneInString(before); inWord(last) {
					w.text = ""
				}
				w.at = true
			}
		}
		words = append(words, w)
		i = end
	}
	return words
}

func nameWords(name string) (words []string) {
	for _, w := range lineWords(name, "") {
		words = append(words, w.text)
	}
	return words
}

// at reports whether the line has this name at words[i:]. After an "@" the case of
// the letters does not matter. Without one the name is written as registered:
// "robin" is a bird.
func (n seatName) at(words []lineWord, i int) bool {
	if len(n.words) == 0 || len(words)-i < len(n.words) || (n.atOnly && !words[i].at) {
		return false
	}
	for j, want := range n.words {
		got := words[i+j].text
		if got != want && !(words[i].at && strings.EqualFold(got, want)) {
			return false
		}
	}
	return true
}

// namesOfSeats lists every name the seats of this city answer to.
func namesOfSeats(cfg config, g *companyGateway) (names []seatName) {
	add := func(name string, atOnly bool, ref seatRef) {
		names = append(names, seatName{words: nameWords(name), atOnly: atOnly, ref: ref})
	}
	for id, rec := range cfg.identities.all() {
		if lastingName(id, rec.Alias, rec.SessionName) == "" && cfg.identities.hasEnded(id) {
			continue
		}
		ref := seatRef{claim: id, session: id, durable: lastingName(id, rec.Alias, rec.SessionName), others: []string{rec.SessionName}}
		add(rec.Username, false, ref)
		if name, _, titled := strings.Cut(rec.Username, ","); titled {
			add(name, false, ref)
		}
	}
	if cfg.handlePrefix == "" {
		return names // this city takes no handles
	}
	for handle, session := range cfg.handleAliases.all() {
		add(handle, true, knownSeat(cfg, seatRef{claim: session, session: session}))
	}
	for room, bindings := range cfg.mentionOnly.All() {
		for _, b := range bindings {
			add(b.Handle, true, knownSeat(cfg, seatRef{claim: b.SessionID, session: b.SessionID, durable: lastingName(b.SessionID, "", b.SessionName), others: b.identifiers(), room: room}))
		}
	}
	for _, r := range cfg.roomHandles.all() {
		add(r.Handle, true, r.seat(cfg))
	}
	if g != nil {
		for _, a := range g.dirStore.Snapshot().Agents() {
			if ref, ok := agentSeat(cfg, g, a.Name); ok {
				add(a.Name, true, ref)
			}
		}
	}
	return names
}

// lastingName is the name of a session that its successor bears too. A worker's
// session name holds its id: the display name it posts under ends with it, also when
// the next worker gets its alias.
func lastingName(id, alias, name string) string {
	if id != "" && strings.Contains(name, id) {
		return ""
	}
	return cmp.Or(alias, name)
}

// knownSeat puts the session's id and lasting name into ref when the display names'
// store has them, so that a seat is the same one by whichever name a line has it.
func knownSeat(cfg config, ref seatRef) seatRef {
	id, rec, ok := cfg.identities.sessionCalled(append([]string{ref.session, ref.durable}, ref.others...))
	if !ok {
		return ref
	}
	ref.others = append(slices.Clone(ref.others), ref.session, rec.SessionName)
	ref.session, ref.durable = id, cmp.Or(lastingName(id, rec.Alias, rec.SessionName), ref.durable)
	return ref
}

// agentSeat is the seat of a directory agent: the session its direct messages go
// to, else the one that all its rooms name. A posts-only row wakes nobody. A seat
// whose direct messages go to another city lives there.
func agentSeat(cfg config, g *companyGateway, agent string) (seatRef, bool) {
	ours := func(city string) bool { return city == "" || city == cfg.cityName }
	session := ""
	if g.dmBindStore != nil {
		if bd, ok := g.dmBindStore.Snapshot().BindingFor(agent); ok {
			if !ours(bd.City) {
				return seatRef{}, false
			}
			session = bd.Session
		}
	}
	if rows := g.bindStore; session == "" && rows != nil && rows.Snapshot() != nil {
		for _, bd := range rows.Snapshot().byPair {
			if bd.Agent != agent || !ours(bd.City) {
				continue
			}
			if session != "" && canonicalSessionKey(session) != canonicalSessionKey(bd.Session) {
				return seatRef{}, false
			}
			session = bd.Session
		}
	}
	return knownSeat(cfg, seatRef{claim: session, agent: agent, session: session, durable: session}), session != ""
}

// groupDM reports whether ev is a line of a group direct message, and whether a
// seat's own app is in it. An app_mention and a replayed line do not say so: then
// the adapter knows a group when it once had to say which seats' apps are in it.
func (g *companyGateway) groupDM(ev slackMessageEvent) (group, seatApp bool) {
	group = ev.ChannelType == "mpim"
	if g == nil {
		return group, false
	}
	g.mpimMembersMu.Lock()
	defer g.mpimMembersMu.Unlock()
	for key, app := range g.mpimMembers {
		if strings.HasPrefix(key, ev.Channel+"|") {
			group, seatApp = true, seatApp || app.member
		}
	}
	return group, seatApp
}

// seatsNamed lists the seats that ev names. It asks nobody. With mentions false
// those by the mention of their app are left out.
//
// In a group direct message a typed name counts only with "@": what people say there
// about a seat is not for the seat. Where a seat's own app is in the group, a mention
// reaches its seat by that app (company_mpim.go).
func seatsNamed(cfg config, g *companyGateway, ev slackMessageEvent, mentions bool) (refs []seatRef) {
	if ev.BotID != "" || ev.User == "" {
		return nil
	}
	word := 0
	group, seatApp := g.groupDM(ev)
	if mentions && g != nil && !seatApp {
		dir := g.dirStore.Snapshot()
		for _, id := range ExtractMentionIDs(ev.Blocks, ev.Text) {
			agent, ok := dir.AgentByBotUserID(id)
			if !ok {
				continue
			}
			ref, ok := agentSeat(cfg, g, agent.Name)
			if !ok {
				log.Printf("named seat: chan=%s ts=%s mentions agent %s, which has no one session in this city", ev.Channel, ev.TS, agent.Name)
				continue
			}
			word--
			ref.word = word
			refs = append(refs, ref)
		}
	}
	words := lineWords(slackUnescape.Replace(slackTokenRE.ReplaceAllString(ev.Text, " ")), cfg.handlePrefix)
	if len(words) == 0 {
		return refs
	}
	names := namesOfSeats(cfg, g)
	var late []seatRef
	for i := 0; i < len(words); {
		longest := 0
		var here []seatRef
		for _, n := range names {
			if (group && !words[i].at) || len(n.words) < longest || !n.at(words, i) {
				continue
			}
			if len(n.words) > longest {
				longest, here = len(n.words), nil
			}
			ref := n.ref
			ref.word, ref.handle = i, n.atOnly
			here = append(here, ref)
		}
		if slices.ContainsFunc(here, func(r seatRef) bool { return r.room == ev.Channel }) {
			here = slices.DeleteFunc(here, func(r seatRef) bool { return r.room != "" && r.room != ev.Channel })
		}
		// The names come out of maps. Slack's two copies of a line must find the
		// seats in the same order (claim).
		slices.SortFunc(here, func(a, b seatRef) int {
			return cmp.Or(cmp.Compare(a.claim, b.claim), cmp.Compare(a.agent, b.agent))
		})
		// A session has the same handle in many rooms. Two records of one seat that
		// differ in more than the room both stay: one can have a name that the other lacks.
		here = slices.CompactFunc(here, func(a, b seatRef) bool {
			a.room = b.room
			return reflect.DeepEqual(a, b)
		})
		for _, r := range here {
			if r.fromGC {
				late = append(late, r)
			} else {
				refs = append(refs, r)
			}
		}
		i += max(longest, 1)
	}
	// gc's list can change between Slack's two copies. A seat that the line names in
	// another way too is claimed by that one.
	return append(refs, late...)
}

// liveSeats asks gc which of refs have a session, and gives each seat once, under
// every name its session has. A display name is on record under the session that
// registered it, and stays there when that session ends: such a record names the
// seat only when it has a name that outlives the session.
func liveSeats(cfg config, g *companyGateway, refs []seatRef) (seats []seatRef) {
	type answered struct {
		ref  seatRef
		keep bool
	}
	answers := make([]answered, len(refs))
	var wg sync.WaitGroup
	for i, ref := range refs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i].ref, answers[i].keep = askLiveSeat(cfg, ref)
		}()
	}
	wg.Wait()
	refs = nil
	for _, a := range answers {
		if a.keep {
			refs = append(refs, a.ref)
		}
	}
	// One name can belong to several seats ("Robin" to two titles). A worker that
	// posts under a seat's name leaves the line to the seat, and a seat that only
	// posts by another one's app leaves it to the others. A handle is no such loan.
	postsOnly := func(r seatRef) bool { return g.onlyPosts(r.binding().identifiers()) }
	for _, r := range refs {
		if !r.handle && slices.ContainsFunc(refs, func(o seatRef) bool {
			if o.word != r.word || (o.durable == "") != (r.durable == "") {
				return o.word == r.word && r.durable == ""
			}
			return postsOnly(r) && !postsOnly(o)
		}) {
			continue
		}
		same := func(o seatRef) bool { return bindingMatchesAnyIdentifier(o.binding(), r.binding().identifiers()) }
		if !slices.ContainsFunc(seats, same) {
			seats = append(seats, r)
		}
	}
	return seats
}

func askLiveSeat(cfg config, ref seatRef) (seatRef, bool) {
	if cfg.gcAPIBase == "" || cfg.cityName == "" {
		return ref, true
	}
	// gc answers a question by id at once, and one by name in seconds (knownSeat).
	answer := askGCSessionIdentity(cfg, ref.session, seatSessionLookupTimeout)
	if answer.found && answer.rec.live() {
		cfg.identities.remember(answer.rec)
		ref.durable = cmp.Or(ref.durable, lastingName(answer.rec.ID, answer.rec.Alias, answer.rec.Name))
		ref.others = append(slices.Clone(ref.others), answer.rec.ID, answer.rec.Name, answer.rec.Alias)
		return ref, true
	}
	if !answer.failed {
		cfg.identities.end(ref.session)
	}
	if ref.durable != "" {
		return ref, true
	}
	if answer.failed {
		log.Printf("named seat: gc did not say whether session %s is alive, and no lasting name of its seat is on record; the seat gets no copy", ref.session)
	}
	return ref, false
}

// onlyPosts reports whether a posts-only row names the session.
func (g *companyGateway) onlyPosts(names []string) bool {
	if g == nil || g.bindStore == nil || g.bindStore.Snapshot() == nil {
		return false
	}
	rows := g.bindStore.Snapshot().postsOnly
	return slices.ContainsFunc(names, func(n string) bool { return rows[canonicalSessionKey(n)] != "" })
}

// withNamedSeats marks the bindings whose seat the line names, and adds one for
// each named seat that has none in the channel.
func withNamedSeats(bindings []mentionOnlyBinding, seats []seatRef) []mentionOnlyBinding {
	out := slices.Clone(bindings)
	for _, s := range seats {
		b := s.binding()
		i := slices.IndexFunc(out, func(o mentionOnlyBinding) bool { return bindingMatchesAnyIdentifier(o, b.identifiers()) })
		if i < 0 {
			out = append(out, b)
		} else if out[i].namedAs == "" {
			out[i] = mergeBindingIdentifiers(out[i], b.identifiers())
			out[i].namedAs = b.namedAs
		}
	}
	return out
}

// namedSeatBindings is withNamedSeats for a channel that is no directory room. A
// seat that gc gives the room to has the room's own copy.
func namedSeatBindings(cfg config, msg slackMessageEvent, bindings []mentionOnlyBinding) []mentionOnlyBinding {
	var seats []seatRef
	for _, s := range liveSeats(cfg, cfg.companyGateway, seatsNamed(cfg, cfg.companyGateway, msg, true)) {
		// gc's binding of a room can name the agent. Until gc said how the session
		// is called, the directory's name for it is the best guess.
		names := append(s.binding().identifiers(), s.agent)
		listens := slices.ContainsFunc(bindings, func(b mentionOnlyBinding) bool { return bindingMatchesAnyIdentifier(b, names) })
		if !listens && sessionIsGCParticipantInRoom(cfg, names, msg.Channel) {
			continue
		}
		log.Printf("named seat: chan=%s ts=%s names session=%s", msg.Channel, msg.TS, cmp.Or(s.durable, s.session))
		seats = append(seats, s)
	}
	return withNamedSeats(bindings, seats)
}

// lineBindings returns the channel's mention-only bindings and the seats that a
// directory room's line names, by the adapter's own records alone: admission asks
// for them while Slack waits for its answer (namedOutsiders asks gc).
func (g *companyGateway) lineBindings(ev slackMessageEvent) []mentionOnlyBinding {
	return withNamedSeats(g.cfg.mentionOnly.ForChannel(ev.Channel), seatsNamed(g.cfg, g, ev, false))
}

// namedOutsiders settles, for a directory room's line, which of the bindings that
// lineBindings added are for a live seat that is no member of the room.
func (g *companyGateway) namedOutsiders(ev slackMessageEvent, room *CompanyRoom, bindings []mentionOnlyBinding) []mentionOnlyBinding {
	if !slices.ContainsFunc(bindings, func(b mentionOnlyBinding) bool { return b.namedAs != "" }) {
		return bindings
	}
	here := g.cfg.mentionOnly.ForChannel(ev.Channel)
	registered := bindings[:0:0]
	for _, b := range bindings {
		if slices.ContainsFunc(here, b.sameSession) {
			b.namedAs = ""
			registered = append(registered, b)
		}
	}
	members := slices.Collect(maps.Keys(g.companyMemberSessions(room)))
	var seats []seatRef
	for _, s := range liveSeats(g.cfg, g, seatsNamed(g.cfg, g, ev, false)) {
		// A member's line is its room session's, also when its direct messages go to
		// another one.
		if !slices.Contains(room.Members, s.agent) && !bindingMatchesAnyIdentifier(s.binding(), members) {
			seats = append(seats, s)
		}
	}
	return withNamedSeats(registered, seats)
}

// namedMembers lists the members of a directory room that a person's line names
// without a mention.
func (g *companyGateway) namedMembers(dir *CompanyDirectory, msg CompanyMessage) (agents []string) {
	room, ok := dir.RoomByChannel(msg.TeamID, msg.ChannelID)
	if !ok || isBotAuthored(msg) {
		return nil
	}
	ev := slackMessageEvent{User: msg.UserID, Text: msg.Text, Channel: msg.ChannelID, TS: msg.TS}
	seats := liveSeats(g.cfg, g, seatsNamed(g.cfg, g, ev, false))
	if len(seats) == 0 {
		return nil
	}
	for _, agent := range room.Members {
		bd, bound := g.bindStore.Snapshot().BindingFor(room.Name, agent)
		here := bound && (bd.City == "" || bd.City == g.cfg.cityName)
		if slices.ContainsFunc(seats, func(s seatRef) bool {
			return s.agent == agent || (here && bindingMatchesAnyIdentifier(s.binding(), []string{bd.Session}))
		}) {
			agents = append(agents, agent)
		}
	}
	return agents
}

// learnSeat puts the names gc has for a session beside its display name.
func learnSeat(cfg config, session string) {
	if cfg.gcAPIBase == "" || cfg.cityName == "" {
		return
	}
	answer := askGCSessionIdentity(cfg, session, sessionIdentityAskTimeout)
	if answer.found && answer.rec.live() {
		cfg.identities.remember(answer.rec)
	} else if !answer.failed {
		cfg.identities.end(session)
	}
}

// learnSeats does so for the display names an older version registered.
func learnSeats(cfg config) {
	for id, rec := range cfg.identities.all() {
		if rec.Alias == "" && rec.SessionName == "" {
			learnSeat(cfg, id)
		}
	}
}
