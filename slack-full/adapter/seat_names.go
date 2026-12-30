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

// SeatAsk is a name in a line, with the adapter's record that it comes from.
type SeatAsk struct {
	Record string `json:"record"`           // the session as that record spells it, by an id or by a name: what gc is asked about
	Name   string `json:"name"`             // the name as it is registered
	Agent  string `json:"agent,omitempty"`  // the directory agent, for a mention or the agent's own name
	Handle bool   `json:"handle,omitempty"` // it counts only with "@"
	Bare   bool   `json:"bare,omitempty"`   // typed without "@"
	Word   int    `json:"word"`             // where it stands, below 0 for a mention. The refs of one written name share it
	member bool   // the agent is a member of the line's directory room, whose own row says its session
}

// sameWords reports two names of one line that stand on the same words, or that come from
// the mention of one agent's app.
func (n SeatAsk) sameWords(o SeatAsk) bool {
	if n.Word < 0 || o.Word < 0 {
		return n.Word < 0 && o.Word < 0 && n.Agent == o.Agent
	}
	return n.Word < o.Word+max(1, len(lineWords(o.Name, ""))) && o.Word < n.Word+max(1, len(lineWords(n.Name, "")))
}

// question names one open question of a line, for the command that ends one copy. gc slack
// seat-copies prints the same.
func (n SeatAsk) question() string {
	q := strconv.Itoa(n.Word) + ":" + n.Record
	if n.Agent != "" {
		q += ":" + n.Agent
	}
	return q
}

// seatName is one name a seat answers to.
type seatName struct {
	words      []lineWord
	head, tail string // what stands before its first word and after its last one, as in "C++" and "Desk!"
	title      int    // the word before which its first comma stands, 0 without one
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
	exact      bool // written just as it is registered
}

func (w writtenName) length() int { return w.end - w.start }

// in finds the name in text at words[i:]. After an "@" the case of the letters does not
// matter; without one it does: "robin" is a bird. The comma of "Name, Title" may be left
// out. Every other sign that is registered has to stand there, at either end too, and an
// address that begins inside the name is another seat's.
func (n seatName) in(text string, words []lineWord, i int, prefix string) (w writtenName, ok bool) {
	if len(n.words) == 0 || len(words)-i < len(n.words) {
		return w, false
	}
	w.start, w.at, w.exact = words[i].start, words[i].at, true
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
			w.exact = false
		}
		if j == 0 {
			continue
		}
		fits, exact := gapFits(got.gap, want.gap, j == n.title)
		if got.at || !fits {
			return w, false
		}
		w.exact = w.exact && exact
	}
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
			if ref, ok := agentSeat(g, room, a.Name); ok {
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
// there.
func agentSeat(g *companyGateway, room *CompanyRoom, agent string) (SeatAsk, bool) {
	if room != nil && slices.Contains(room.Members, agent) {
		return SeatAsk{Agent: agent, member: true}, true
	}
	session := ""
	if g.dmBindStore != nil {
		if bd, ok := g.dmBindStore.Snapshot().BindingFor(agent); ok {
			if g.farCity(bd.City) != "" {
				return SeatAsk{}, false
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
			ref, ok := agentSeat(g, room, agent.Name)
			if !ok {
				log.Printf("named seat: chan=%s ts=%s mentions agent %s, which has no one session in this city", ev.Channel, ev.TS, agent.Name)
				continue
			}
			word--
			ref.Word, ref.Name = word, agent.Name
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
		var best writtenName
		var here []SeatAsk
		for _, n := range names {
			w, ok := n.in(text, words, i, cfg.handlePrefix)
			if !ok || w.length() < best.length() || (w.length() == best.length() && best.exact && !w.exact) {
				continue
			}
			if w.length() > best.length() || w.exact != best.exact {
				best, here = w, nil
			}
			ref := n.ref
			ref.Word, ref.Bare = i, !w.at
			here = append(here, ref)
		}
		refs = append(refs, sortedRefs(here)...)
		for i++; i < len(words) && words[i].start < best.end; i++ {
		}
	}
	return refs
}

// sortedRefs puts the refs of one written name in a lasting order, each once: the names
// come out of maps, and a handle can be on record in several rooms.
func sortedRefs(refs []SeatAsk) []SeatAsk {
	slices.SortFunc(refs, func(a, b SeatAsk) int {
		return cmp.Or(cmp.Compare(a.Record, b.Record), cmp.Compare(a.Agent, b.Agent), cmp.Compare(a.Name, b.Name))
	})
	return slices.CompactFunc(refs, func(a, b SeatAsk) bool { return a.Record == b.Record && a.Agent == b.Agent })
}
