package main

import (
	"cmp"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// seat_names.go: which seats a person's line names (gp-tbsgf, gp-e4bit).
//
// A person names a seat in one of three ways:
//
//   - by the mention of the seat's own Slack app. Slack writes the bot user's id
//     into the text, whichever app brings the line;
//   - by the display name the seat posts under (gc slack identity), with or
//     without "@". Of "Name, Title" the name alone counts too. Slack makes no
//     mention of such a name when the seat posts by the shared app;
//   - by its handle, only with "@": a handle alias, the handle of a mention-only
//     binding, or the agent's name in the company directory. Handles are ordinary
//     words such as "ops".
//
// The adapter's own records say which names there are, and nothing here asks gc. Whose
// a name is now, only gc says (seat_ask.go), and what is owed to that session stands in
// the line's record (seat_rows.go).
//
// A name is read anew at every try, from the text and the records as they are then, and
// the reading is dropped after it. The line's record keeps the place of a word that gc has
// not placed yet, and no name (gp-h9smd).

// SeatWord is where a written name stands in a line: the place of its first word, and how
// many words it has. The mentions of apps are counted below 0. It says something about one
// text alone, the one that it was read from.
type SeatWord struct {
	At    int `json:"at"`
	Words int `json:"words,omitempty"`
}

// touches reports two names that have a word in common.
func (w SeatWord) touches(o SeatWord) bool {
	if w.At < 0 || o.At < 0 {
		return w.At == o.At
	}
	return w.At < o.At+max(1, o.Words) && o.At < w.At+max(1, w.Words)
}

// selector is what a person calls the word in a command: w3 for the word at place 3, m1 for
// the first mention. It begins with a letter, so that no command takes it for an option.
func (w SeatWord) selector() string {
	if w.At < 0 {
		return "m" + strconv.Itoa(-w.At)
	}
	return "w" + strconv.Itoa(w.At)
}

// SeatAsk is a name in a line, with the adapter's record that it comes from. On a line's
// record it stands beside a copy that is owed to an id, for people to read, and nothing goes
// by it there.
type SeatAsk struct {
	Record string `json:"record"`           // the session as that record spells it, by an id or by a name: what gc is asked about
	Name   string `json:"name"`             // the name as it is registered
	Agent  string `json:"agent,omitempty"`  // the directory agent, for a mention or the agent's own name
	Handle bool   `json:"handle,omitempty"` // it counts only with "@"
	Bare   bool   `json:"bare,omitempty"`   // typed without "@"
	Word   int    `json:"word"`             // where it stands, below 0 for a mention. The refs of one written name share it
	member bool   // the agent is a member of the line's directory room, whose own row says its session
	unread string // the list that would say its session, when that list is not loaded
}

// seatMatch is one written name of a line, with every registration that it fits.
type seatMatch struct {
	SeatWord
	refs []SeatAsk
	// unread names a list of registrations that is not loaded and could have one more for
	// these words. Nothing is decided about them then: such a list is not an empty one.
	unread string
}

const (
	unreadDirectory  = "the company directory"
	unreadBindings   = "the bindings of the company rooms"
	unreadDMBindings = "the bindings for direct messages"
)

// seatName is one name a seat answers to.
type seatName struct {
	words      []lineWord
	head, tail string // what stands before its first word and after its last one, as in "C++" and "Desk!"
	title      int    // the word before which its first comma stands, 0 without one
	at         bool   // it is registered with an "@" of its own
	ref        SeatAsk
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
	gap        string // the signs between the word before and this one, without the spaces
	start, end int
}

func inWord(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) }

// signsOf is what stands between two words without the spaces. The end of a line counts
// as a sign.
func signsOf(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// unmarked takes Slack's marks for bold and the like off the signs of a line.
var unmarked = strings.NewReplacer("*", "", "_", "", "~", "", "`", "")

// gapFits compares the signs between two words of a line with those of a name. The name's
// are taken as they are registered. A line can have Slack's marks around a word there, and
// can leave out the comma before a title. exact reports that it has done neither.
func gapFits(line, name string, title bool) (fits, exact bool) {
	if line == name {
		return true, true
	}
	line = unmarked.Replace(line)
	return line == name || (title && line == strings.Replace(name, ",", "", 1)), false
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
		if cut, sign := cutAddressSign(before, prefix); sign {
			if r, _ := utf8.DecodeLastRuneInString(text[:last+len(cut)]); inWord(r) {
				w.text = ""
			}
			w.at, before = true, cut
		}
		w.gap = signsOf(before)
		words = append(words, w)
		last, i = end, end
	}
	return words
}

// cutAddressSign takes the sign of an address from the end of s.
func cutAddressSign(s, prefix string) (cut string, found bool) {
	for _, sign := range []string{"@", prefix} {
		if cut, found = strings.CutSuffix(s, sign); found && sign != "" {
			return cut, true
		}
	}
	return s, false
}

func newSeatName(name string, ref SeatAsk) seatName {
	n := seatName{words: lineWords(name, ""), ref: ref}
	if len(n.words) > 0 {
		n.at = n.words[0].at
		n.head = strings.TrimLeftFunc(strings.TrimSuffix(name[:n.words[0].start], "@"), unicode.IsSpace)
		n.tail = strings.TrimRightFunc(name[n.words[len(n.words)-1].end:], unicode.IsSpace)
		n.title = max(0, slices.IndexFunc(n.words[1:], func(w lineWord) bool { return strings.Contains(w.gap, ",") })+1)
	}
	return n
}

// nameSigns are the signs that make another name of the word they touch: "+Ops" and "C++"
// are not "Ops" and "C". Every other sign may stand around a name, like a bracket, a quote
// or the end of a sentence. When it is registered as part of a name, the longest name
// decides (seatsNamed): "Desk!" is the seat of that name, and else "Desk" with a sign.
const nameSigns = "+#&$%="

// writtenName is where a name stands in a line.
type writtenName struct {
	start, end int // with the name's own signs, without the "@"
	at         bool
	signs      bool // its signs stand there just as they are registered
	ownAt      bool // the "@" that stands there is registered too
	letters    bool // so are the small and the capital letters
}

func (w writtenName) length() int { return w.end - w.start }

// compare ranks two registrations that fit at one place, each rank on its own: first the
// longer one, then the signs, then the letters. Those that are equal after the last rank
// are both meant.
func (w writtenName) compare(o writtenName) int {
	rank := func(is bool) int {
		if is {
			return 1
		}
		return 0
	}
	return cmp.Or(cmp.Compare(w.length(), o.length()), cmp.Compare(rank(w.signs), rank(o.signs)),
		cmp.Compare(rank(w.ownAt), rank(o.ownAt)), cmp.Compare(rank(w.letters), rank(o.letters)))
}

// in finds the name in text at words[i:]. After an "@" the case of the letters does not
// matter; without one it does: "robin" is a bird. The comma of "Name, Title" may be left
// out. Every other sign that is registered has to stand there, at either end too, and an
// address that begins inside the name is another seat's.
func (n seatName) in(text string, words []lineWord, i int, prefix string) (w writtenName, ok bool) {
	if len(n.words) == 0 || len(words)-i < len(n.words) {
		return w, false
	}
	w.start, w.at, w.signs, w.letters = words[i].start, words[i].at, true, true
	if n.head != "" {
		before, found := strings.CutSuffix(text[:w.start], n.head)
		if !found {
			return w, false
		}
		w.start = len(before)
		_, w.at = cutAddressSign(before, prefix)
	}
	if n.ref.Handle && !w.at {
		return w, false
	}
	for j, want := range n.words {
		got := words[i+j]
		if got.text != want.text {
			if !w.at || !strings.EqualFold(got.text, want.text) {
				return w, false
			}
			w.letters = false
		}
		if j == 0 {
			continue
		}
		fits, exact := gapFits(got.gap, want.gap, j == n.title)
		if got.at || !fits {
			return w, false
		}
		w.signs = w.signs && exact
	}
	w.ownAt = w.at && n.at
	rest, found := strings.CutPrefix(text[words[i+len(n.words)-1].end:], n.tail)
	if w.end = len(text) - len(rest); !found {
		return w, false
	}
	before, _ := cutAddressSign(text[:w.start], prefix)
	last, _ := utf8.DecodeLastRuneInString(before)
	next, _ := utf8.DecodeRuneInString(rest)
	return w, !strings.ContainsRune(nameSigns, last) && !strings.ContainsRune(nameSigns, next)
}

// namesOfSeats lists every name the seats of this city answer to in room, which is
// nil outside the company directory's rooms.
func namesOfSeats(cfg config, g *companyGateway, room *CompanyRoom) (names []seatName) {
	add := func(name string, ref SeatAsk) {
		ref.Name = name
		names = append(names, newSeatName(name, ref))
	}
	for id, rec := range cfg.identities.all() {
		if cfg.identities.hasEnded(id) {
			continue
		}
		add(rec.Username, SeatAsk{Record: id})
		if name, title, _ := strings.Cut(rec.Username, ","); len(lineWords(title, "")) > 0 {
			add(name, SeatAsk{Record: id})
		}
	}
	if cfg.handlePrefix == "" {
		return names // this city takes no handles
	}
	for handle, session := range cfg.handleAliases.all() {
		add(handle, SeatAsk{Record: session, Handle: true})
	}
	for _, bindings := range cfg.mentionOnly.All() {
		for _, b := range bindings {
			add(b.Handle, SeatAsk{Record: b.SessionID, Handle: true})
		}
	}
	if g != nil {
		for _, a := range g.dirStore.Snapshot().Agents() {
			if ref, ok := agentSeat(g, room, a.Name); ok || ref.unread != "" {
				ref.Handle = true
				add(a.Name, ref)
			}
		}
	}
	return names
}

// agentSeat is the seat of a directory agent. In a directory room a member's seat is
// the one that the room's own row names, and the company road finds it. Elsewhere it
// is the session its direct messages go to, else the one that all its rooms name. A
// posts-only row wakes nobody. A seat whose direct messages go to another city lives
// there. With a list that is not loaded nobody can say it, and the ref names that list.
func agentSeat(g *companyGateway, room *CompanyRoom, agent string) (SeatAsk, bool) {
	if room != nil && slices.Contains(room.Members, agent) {
		return SeatAsk{Agent: agent, member: true}, true
	}
	session := ""
	if g.dmBindStore.isUnread() {
		return SeatAsk{Agent: agent, unread: unreadDMBindings}, false
	}
	if g.dmBindStore != nil {
		if bd, ok := g.dmBindStore.Snapshot().BindingFor(agent); ok {
			if g.farCity(bd.City) != "" {
				return SeatAsk{}, false
			}
			session = bd.Session
		}
	}
	if session == "" && g.bindStore.isUnread() {
		return SeatAsk{Agent: agent, unread: unreadBindings}, false
	}
	if rows := g.bindStore; session == "" && rows != nil && rows.Snapshot() != nil {
		for _, bd := range rows.Snapshot().byPair {
			if bd.Agent != agent || g.farCity(bd.City) != "" {
				continue
			}
			if session != "" && canonicalSessionKey(session) != canonicalSessionKey(bd.Session) {
				return SeatAsk{}, false
			}
			session = bd.Session
		}
	}
	return SeatAsk{Agent: agent, Record: session}, session != ""
}

// farCity is the name of a city that is not this one, and "" for this one.
func (g *companyGateway) farCity(city string) string {
	if city == g.cfg.cityName {
		return ""
	}
	return city
}

// seatsNamed lists the seats that a person's line names in room, by the adapter's records
// alone. With mentions false those by the mention of their app are left out.
func seatsNamed(cfg config, g *companyGateway, room *CompanyRoom, ev slackMessageEvent, mentions bool) (refs []SeatAsk) {
	for _, m := range readSeats(cfg, g, room, ev, mentions) {
		refs = append(refs, m.refs...)
	}
	return refs
}

// readSeats is the one reading of a line: each written name in it, with the registrations
// that it fits as they stand at this moment. Every try makes it anew.
func readSeats(cfg config, g *companyGateway, room *CompanyRoom, ev slackMessageEvent, mentions bool) (found []seatMatch) {
	if ev.BotID != "" || ev.User == "" {
		return nil
	}
	noDirectory := g != nil && g.dirStore.isUnread()
	if mentions && g != nil {
		for i, id := range ExtractMentionIDs(ev.Blocks, ev.Text) {
			m := seatMatch{SeatWord: SeatWord{At: -1 - i, Words: 1}}
			agent, ok := g.dirStore.Snapshot().AgentByBotUserID(id)
			switch {
			case ok:
				ref, ok := agentSeat(g, room, agent.Name)
				if m.unread = ref.unread; m.unread != "" {
					break
				}
				if !ok {
					log.Printf("named seat: chan=%s ts=%s mentions agent %s, which has no one session in this city", ev.Channel, ev.TS, agent.Name)
					continue
				}
				ref.Word, ref.Name = m.At, agent.Name
				m.refs = []SeatAsk{ref}
			case noDirectory && !isOwnBot(cfg, id):
				m.unread = unreadDirectory // it can be a seat's own app
			default:
				continue
			}
			found = append(found, m)
		}
	}
	text := slackUnescape.Replace(slackTokenRE.ReplaceAllString(ev.Text, slackToken))
	words := lineWords(text, cfg.handlePrefix)
	if len(words) == 0 {
		return found
	}
	names := namesOfSeats(cfg, g, room)
	for i := 0; i < len(words); {
		var best writtenName
		var here []SeatAsk
		for _, n := range names {
			w, ok := n.in(text, words, i, cfg.handlePrefix)
			if !ok {
				continue
			}
			order := 1
			if len(here) > 0 {
				order = w.compare(best)
			}
			if order > 0 {
				best, here = w, nil
			}
			if order >= 0 {
				ref := n.ref
				ref.Word, ref.Bare = i, !w.at
				here = append(here, ref)
			}
		}
		m := seatMatch{SeatWord: SeatWord{At: i, Words: 1}}
		for i++; i < len(words) && words[i].start < best.end; i++ {
			m.Words++
		}
		for _, ref := range here {
			m.unread = cmp.Or(m.unread, ref.unread)
		}
		if noDirectory && cfg.handlePrefix != "" && words[m.At].at && words[m.At].text != "" {
			m.unread = unreadDirectory // an agent's name counts with its sign alone
		}
		m.refs = sortedRefs(slices.DeleteFunc(here, func(n SeatAsk) bool { return n.unread != "" }))
		if len(m.refs) > 0 || m.unread != "" {
			found = append(found, m)
		}
	}
	return found
}

// isOwnBot reports the main app's own bot user, which no list has to say.
func isOwnBot(cfg config, id string) bool {
	if id == cfg.companySelfBotUserID {
		return true
	}
	l := cfg.inboundLiveness
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return id == l.botUserID
}

// sortedRefs puts the refs of one written name in a lasting order, each once: the names
// come out of maps, and a handle can be on record in several rooms.
func sortedRefs(refs []SeatAsk) []SeatAsk {
	slices.SortFunc(refs, func(a, b SeatAsk) int {
		return cmp.Or(cmp.Compare(a.Record, b.Record), cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Name, b.Name))
	})
	return slices.CompactFunc(refs, func(a, b SeatAsk) bool { return a.Record == b.Record && a.Agent == b.Agent })
}
