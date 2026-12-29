package main

import (
	"cmp"
	"log"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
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
// already (gc gives it the room, a handle address reaches it, the directory room
// woke it) gets no second one. In a directory room a member that is named is woken
// as targeted, and a mention keeps the rules it has there (company_routing.go).
//
// The adapter's records say which names there are. Whose a name is, gc says: a
// session can end, and its alias can go to another one. What nobody could say yet
// when the line came in stays with the lane (named_seat_lane.go).

// seatRef is a seat that a line names.
type seatRef struct {
	// claim is the session as the record names it that gave the ref, by its id or by
	// a name. Slack's two copies of a line claim the seat by it, so it takes nothing
	// from gc: gc can answer for one copy and be silent for the other.
	claim string
	// session is what gc is asked about: the claim, or the id that the display names'
	// store has for it. gc answers by id at once, and by name in seconds.
	session string
	// durable is a name that outlives the session (lastingName): gc finds the seat's
	// present session by it. The line is posted to it.
	durable string
	others  []string // further names of the session
	name    string   // as the record has it, for a note about the line
	agent   string   // the directory agent, for a mention or the agent's name
	member  bool     // the agent is a member of the line's directory room
	worker  bool     // a session without a lasting name
	live    bool     // gc said whose the name is: session, durable and others are its words
	bare    bool     // typed without "@"
	word    int      // the refs of one name in the line share it
	given   bool     // the name is a handle: somebody gave it to the seat
	room    string   // the room that "gc slack bind-room" gave the handle in
	// beside holds the other refs of the same name, while gc has not answered about
	// this one: who of them goes first is settled when it has (goesFirst).
	beside []seatRef
}

// names lists what the session is called. Of a ref that gc has said nothing about,
// only what the record itself says counts: its other names can be somebody else's
// by now.
func (r seatRef) names() []string {
	names := []string{r.claim}
	if r.live {
		names = append([]string{cmp.Or(r.durable, r.session), r.session}, r.others...)
	}
	if r.agent != "" {
		names = append(names, r.agent)
	}
	return slices.DeleteFunc(names, func(n string) bool { return n == "" })
}

func (r seatRef) binding() mentionOnlyBinding {
	if !r.live {
		return mentionOnlyBinding{SessionID: r.claim, namedAs: r.claim}
	}
	b := mentionOnlyBinding{SessionID: cmp.Or(r.durable, r.session), namedAs: r.claim}
	return mergeBindingIdentifiers(b, append([]string{r.session}, r.others...))
}

// by takes gc's word for who the session is, and drops every name it had before.
func (r seatRef) by(rec gcSessionIdentityRecord) seatRef {
	r.session, r.others, r.live = rec.ID, []string{rec.Alias, rec.Name}, true
	r.durable = lastingName(rec.ID, rec.Alias, rec.Name)
	r.worker = r.durable == ""
	return r
}

// seatName is one name a seat answers to.
type seatName struct {
	words      []lineWord
	head, tail string // signs before its first word and after its last one, as in "C++"
	atOnly     bool   // a handle
	ref        seatRef
}

// slackTokenRE matches what Slack puts in angle brackets: mentions, channels and
// links, with their labels. An "<" that a person typed arrives as "&lt;".
var slackTokenRE = regexp.MustCompile(`<[^<>]*>`)

// slackToken stands in the text where such a token was. No name has it, so no name
// goes on across a mention or a link.
const slackToken = "\x00"

var slackUnescape = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")

type lineWord struct {
	text       string
	at         bool   // "@" stands before it
	gap        string // the signs between the word before and this one (signsOf)
	start, end int
}

func inWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) }

// signsOf is what stands between two words without the spaces and Slack's marks for
// bold and the like. The end of a line counts as a sign.
func signsOf(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && (unicode.IsSpace(r) || strings.ContainsRune("*_~`", r)) {
			return -1
		}
		return r
	}, s)
}

// lineWords cuts text into words. One of the signs in "ops-lead", "ops_lead",
// "Robin's" and "robin.example" does not end a word, so that a name inside a
// longer word is none. The host of "x@robin" is left empty.
func lineWords(text, prefix string) (words []lineWord) {
	last := 0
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
		w := lineWord{text: text[start:end], start: start, end: end}
		before := text[last:start]
		for _, sign := range []string{"@", prefix} {
			if cut, found := strings.CutSuffix(before, sign); found && sign != "" && !w.at {
				if r, _ := utf8.DecodeLastRuneInString(text[:last+len(cut)]); inWord(r) {
					w.text = ""
				}
				w.at, before = true, cut
			}
		}
		w.gap = signsOf(before)
		words = append(words, w)
		last, i = end, end
	}
	return words
}

func newSeatName(name string, atOnly bool, ref seatRef) seatName {
	n := seatName{words: lineWords(name, ""), atOnly: atOnly, ref: ref}
	if len(n.words) > 0 {
		n.head = strings.TrimSpace(strings.TrimSuffix(name[:n.words[0].start], "@"))
		n.tail = strings.TrimSpace(strings.TrimRight(name[n.words[len(n.words)-1].end:], " .,!?"))
	}
	return n
}

// at reports where the name ends in text when it stands at words[i:], and whether it
// is written there just as it was registered. After an "@" the case of the letters
// does not matter; without one it does: "robin" is a bird. The comma of "Name,
// Title" may be left out. Every other sign tells two names apart, and an address
// that begins inside the name is another seat's.
func (n seatName) at(text string, words []lineWord, i int) (end int, exact bool) {
	if len(n.words) == 0 || len(words)-i < len(n.words) || (n.atOnly && !words[i].at) {
		return 0, false
	}
	exact = true
	for j, want := range n.words {
		got := words[i+j]
		if got.text != want.text {
			if !words[i].at || !strings.EqualFold(got.text, want.text) {
				return 0, false
			}
			exact = false
		}
		if j == 0 {
			continue
		}
		if got.at || strings.ReplaceAll(got.gap, ",", "") != strings.ReplaceAll(want.gap, ",", "") {
			return 0, false
		}
		exact = exact && got.gap == want.gap
		end = got.end
	}
	end = words[i+len(n.words)-1].end
	if !strings.HasPrefix(text[end:], n.tail) || (n.head != "" && !strings.HasSuffix(strings.TrimSpace(text[:words[i].start]), n.head)) {
		return 0, false
	}
	return end + len(n.tail), exact
}

// namesOfSeats lists every name the seats of this city answer to in room, which is
// nil outside the company directory's rooms.
func namesOfSeats(cfg config, g *companyGateway, room *CompanyRoom) (names []seatName) {
	add := func(name string, atOnly bool, ref seatRef) {
		ref.name = name
		names = append(names, newSeatName(name, atOnly, ref))
	}
	for id, rec := range cfg.identities.all() {
		ref := seatRef{claim: id, session: id}.called(rec.Alias, rec.SessionName)
		if ref.durable == "" && cfg.identities.hasEnded(id) {
			continue
		}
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
			ref := knownSeat(cfg, registeredSeat(b))
			ref.room = room
			add(b.Handle, true, ref)
		}
	}
	for _, r := range cfg.roomHandles.all() {
		ref := knownSeat(cfg, registeredSeat(mentionOnlyBinding{SessionID: r.SessionID, SessionName: r.SessionName}))
		ref.room = r.Room
		add(r.Handle, true, ref)
	}
	if g != nil {
		for _, a := range g.dirStore.Snapshot().Agents() {
			if ref, ok := agentSeat(cfg, g, room, a.Name); ok {
				add(a.Name, true, ref)
			}
		}
	}
	return names
}

// registeredSeat is the seat of a mention-only registration, by every name that
// bind-room wrote into it.
func registeredSeat(b mentionOnlyBinding) seatRef {
	return seatRef{claim: b.SessionID, session: b.SessionID}.called(append([]string{b.SessionName}, b.Aliases...)...)
}

// lastingName is the first name of a session that its successor bears too. The name
// of a worker's session holds its id: such a session has none, whatever else it is
// called, because its alias goes to the next worker.
func lastingName(id string, names ...string) (lasting string) {
	for _, n := range names {
		if id != "" && n != id && strings.Contains(n, id) {
			return ""
		}
		lasting = cmp.Or(lasting, n)
	}
	return lasting
}

// called sets what the records say about the session's names.
func (r seatRef) called(names ...string) seatRef {
	r.durable = lastingName(r.session, names...)
	r.worker = r.durable == "" && slices.ContainsFunc(names, func(n string) bool { return n != "" })
	return r
}

// knownSeat finds the id of the session that a record names, when the display names'
// store has it. gc says later whether the name is still that session's.
func knownSeat(cfg config, ref seatRef) seatRef {
	id, rec, ok := cfg.identities.sessionCalled([]string{ref.claim})
	if !ok {
		return ref
	}
	known := seatRef{session: id}.called(rec.Alias, rec.SessionName)
	if ref.session = id; known.durable != "" || known.worker {
		ref.durable, ref.worker = known.durable, known.worker
	}
	return ref
}

// agentSeat is the seat of a directory agent. In a directory room a member's seat is
// the one that the room's own row names, and the company road finds it. Elsewhere it
// is the session its direct messages go to, else the one that all its rooms name. A
// posts-only row wakes nobody. A seat whose direct messages go to another city lives
// there.
func agentSeat(cfg config, g *companyGateway, room *CompanyRoom, agent string) (seatRef, bool) {
	if room != nil && slices.Contains(room.Members, agent) {
		return seatRef{agent: agent, member: true, claim: agent}, true
	}
	session := ""
	if g.dmBindStore != nil {
		if bd, ok := g.dmBindStore.Snapshot().BindingFor(agent); ok {
			if g.farCity(bd.City) != "" {
				return seatRef{}, false
			}
			session = bd.Session
		}
	}
	if rows := g.bindStore; session == "" && rows != nil && rows.Snapshot() != nil {
		for _, bd := range rows.Snapshot().byPair {
			if bd.Agent != agent || g.farCity(bd.City) != "" {
				continue
			}
			if session != "" && canonicalSessionKey(session) != canonicalSessionKey(bd.Session) {
				return seatRef{}, false
			}
			session = bd.Session
		}
	}
	return knownSeat(cfg, seatRef{claim: session, agent: agent, session: session}.called(session)), session != ""
}

// agentsOf lists the directory agents that the session with these names works for in
// this city, by the rows of their rooms and of their direct messages.
func (g *companyGateway) agentsOf(ref seatRef) (agents []string) {
	names := ref.names()
	add := func(agent, city, session string) {
		if session != "" && g.farCity(city) == "" && !slices.Contains(agents, agent) &&
			slices.ContainsFunc(names, func(n string) bool { return canonicalSessionKey(n) == canonicalSessionKey(session) }) {
			agents = append(agents, agent)
		}
	}
	if ref.agent != "" {
		agents = append(agents, ref.agent)
	}
	if g.dmBindStore != nil && g.dmBindStore.Snapshot() != nil {
		for _, bd := range g.dmBindStore.Snapshot().byAgent {
			add(bd.Agent, bd.City, bd.Session)
		}
	}
	if g.bindStore != nil && g.bindStore.Snapshot() != nil {
		for _, bd := range g.bindStore.Snapshot().byPair {
			add(bd.Agent, bd.City, bd.Session)
		}
	}
	slices.Sort(agents)
	return agents
}

// seatsNamed lists the seats that ev names in room. It asks nobody. With mentions
// false those by the mention of their app are left out.
func seatsNamed(cfg config, g *companyGateway, room *CompanyRoom, ev slackMessageEvent, mentions bool) (refs []seatRef) {
	if ev.BotID != "" || ev.User == "" {
		return nil
	}
	word := 0
	if mentions && g != nil {
		dir := g.dirStore.Snapshot()
		for _, id := range ExtractMentionIDs(ev.Blocks, ev.Text) {
			agent, ok := dir.AgentByBotUserID(id)
			if !ok {
				continue
			}
			ref, ok := agentSeat(cfg, g, room, agent.Name)
			if !ok {
				log.Printf("named seat: chan=%s ts=%s mentions agent %s, which has no one session in this city", ev.Channel, ev.TS, agent.Name)
				continue
			}
			word--
			ref.word, ref.name = word, agent.Name
			refs = append(refs, ref)
		}
	}
	text := slackUnescape.Replace(slackTokenRE.ReplaceAllString(ev.Text, slackToken))
	words := lineWords(text, cfg.handlePrefix)
	if len(words) == 0 {
		return refs
	}
	names := namesOfSeats(cfg, g, room)
	for i := 0; i < len(words); {
		// The longest name decides, and of two as long the one that is written as it
		// was registered.
		longest, best := 0, false
		var here []seatRef
		for _, n := range names {
			end, exact := n.at(text, words, i)
			if end == 0 || end < longest || (end == longest && best && !exact) {
				continue
			}
			if end > longest || exact != best {
				longest, best, here = end, exact, nil
			}
			ref := n.ref
			ref.word, ref.bare, ref.given = i, !words[i].at, n.atOnly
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
		refs = append(refs, here...)
		for i++; i < len(words) && words[i].start < longest; i++ {
		}
	}
	return refs
}

// liveSeats asks gc whose the names are, and gives each seat once. A display name is
// on record under the session that registered it, and stays there when that session
// ends: such a record names the seat only when it has a name that outlives the
// session. A seat that gc did not answer about is given too, not live.
func liveSeats(cfg config, g *companyGateway, refs []seatRef) (seats []seatRef) {
	answers, words := make([]seatRef, len(refs)), make([]seatWord, len(refs))
	var wg sync.WaitGroup
	for i, ref := range refs {
		if answers[i] = ref; ref.member {
			continue // the room's own row says whose it is
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i], words[i] = whoseName(cfg, ref, seatSessionLookupTimeout)
		}()
	}
	wg.Wait()
	refs = nil
	for i, r := range answers {
		if words[i] != seatGone {
			refs = append(refs, r)
		}
	}
	for _, r := range refs {
		var beside []seatRef
		for _, o := range refs {
			if o.word == r.word && o.claim != r.claim {
				beside = append(beside, o)
			}
		}
		if slices.ContainsFunc(beside, func(o seatRef) bool { return g.goesFirst(o, r) }) {
			continue
		}
		if !r.live {
			r.beside = beside
		}
		i := slices.IndexFunc(seats, r.sameSeat)
		if i < 0 {
			seats = append(seats, r)
			continue
		}
		// One seat under two names. The first one's claim stays, and what either knows
		// about the seat.
		first := seats[i]
		if r.live && !first.live {
			seats[i] = r
			seats[i].claim, seats[i].word = first.claim, first.word
		}
		seats[i].agent = cmp.Or(first.agent, r.agent)
		seats[i].bare = first.bare && r.bare
	}
	return seats
}

// goesFirst says to whom a line is that has a name of two seats ("Robin" of two
// titles). A worker that posts under a seat's name leaves the line to the seat, and a
// seat that only posts by another one's app leaves it to the others. A handle is no
// such loan: every seat that has it gets the line.
func (g *companyGateway) goesFirst(o, r seatRef) bool {
	postsOnly := func(r seatRef) bool { return !r.member && g.onlyPosts(append(r.names(), r.durable)) }
	return !r.given && ((r.worker && !o.worker) || (r.worker == o.worker && postsOnly(r) && !postsOnly(o)))
}

// sameSeat reports that two refs name one session, as far as gc or the records say so.
func (r seatRef) sameSeat(o seatRef) bool {
	if r.member || o.member {
		return r.member && o.member && r.agent == o.agent
	}
	if r.claim == o.claim || (r.session != "" && r.session == o.session) {
		return true
	}
	return r.live && o.live && bindingMatchesAnyIdentifier(o.binding(), r.binding().identifiers())
}

// seatWord is what gc said about a name.
type seatWord int

const (
	seatLives  seatWord = iota // the ref has the session's present names
	seatSilent                 // gc did not say
	seatGone                   // the session has ended, and nobody has its name
)

// whoseName asks gc whose the ref's name is now.
func whoseName(cfg config, ref seatRef, wait time.Duration) (seatRef, seatWord) {
	if cfg.gcAPIBase == "" || cfg.cityName == "" {
		ref.live = true
		return ref, seatLives
	}
	lives := func(rec gcSessionIdentityRecord) (seatRef, seatWord) {
		cfg.identities.remember(rec)
		was := []string{ref.claim, ref.session}
		ref = ref.by(rec)
		for _, name := range append(was, rec.ID) {
			cfg.mentionOnlyOrder.link(name, ref.binding().SessionID)
		}
		return ref, seatLives
	}
	answer := askGCSessionIdentity(cfg, ref.session, wait)
	switch {
	case answer.failed:
		return ref, seatSilent
	case !answer.found || !answer.rec.live():
		cfg.identities.end(ref.session)
	case ref.claim == ref.session || slices.ContainsFunc([]string{answer.rec.ID, answer.rec.Alias, answer.rec.Name}, func(n string) bool {
		return n != "" && canonicalSessionKey(n) == canonicalSessionKey(ref.claim)
	}):
		return lives(answer.rec)
	default:
		cfg.identities.remember(answer.rec) // the name went to another session
	}
	name := ref.durable
	if ref.claim != ref.session {
		name = ref.claim
	}
	if name == "" {
		return ref, seatGone
	}
	if name != ref.session {
		answer = askGCSessionIdentity(cfg, name, wait)
		if answer.failed {
			return ref, seatSilent
		}
		if answer.found && answer.rec.live() {
			return lives(answer.rec)
		}
	}
	// Nobody has the name at the moment. gc starts the seat's session for the line, or
	// says that it knows none, and then the line is told about.
	ref.session, ref.durable, ref.others, ref.live = name, name, nil, true
	return ref, seatLives
}

// onlyPosts reports whether a posts-only row names the session.
func (g *companyGateway) onlyPosts(names []string) bool {
	if g == nil || g.bindStore == nil || g.bindStore.Snapshot() == nil {
		return false
	}
	rows := g.bindStore.Snapshot().postsOnly
	return slices.ContainsFunc(names, func(n string) bool { return rows[canonicalSessionKey(n)] != "" })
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
