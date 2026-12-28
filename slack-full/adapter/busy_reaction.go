package main

import (
	"slices"
	"strings"
	"sync"
	"time"
)

// Busy-reaction lifecycle (hq-xizo).
//
// Multi-party channel threads are the primary surface for talking to
// agents through this adapter, and Slack Assistant mode — whose
// assistant.threads.setStatus would normally render a "working on it"
// status — is deliberately not used. The channel-native
// replacement: when a targeted inbound is dispatched,
// processSlackEvent adds a busy reaction (BUSY_REACTION, default
// "hourglass") to the inbound Slack message and records the pending
// mark here; when the agent's reply is published back into the same
// conversation/thread, handlePublish looks the mark up and removes
// the reaction via reactions.remove — add on dispatch, remove on
// reply.
//
// Entries are keyed by (conversation id, thread key), where the
// thread key is the inbound's thread_ts when it was a thread reply
// and its own ts when it was a channel-root message. A reply publish
// carries reply_to_message_id equal to exactly that thread key in
// both shapes (replies to a root message thread under the root's own
// ts), so a single lookup form covers both.
//
// A reply in the thread of a message at the top of the channel also clears
// the older messages there by the same person for the same assistant
// (takeOlder, gp-i9lia).
//
// The registry is memory-only and best-effort by design: a mark whose
// reply never arrives is overdue after busyReactionTTL, and the next
// message or answer that passes through takes its reaction off
// (nextOverdue; there is no timer). An adapter restart forgets pending
// marks; an answer in a thread the registry does not know then takes the
// reaction off the message it names (firstAnswer). Nothing here may block
// or fail the dispatch or publish paths.

// busyReactionDefault is the emoji added when BUSY_REACTION is unset.
const busyReactionDefault = "hourglass"

// busyReactionTTL bounds how long a message wears its busy reaction
// without an answer. After that it is either a very slow agent or a
// session that died mid-task, and "still working" is no longer a thing
// to promise: the reaction comes off and the map entry goes with it.
const busyReactionTTL = 30 * time.Minute

// busyReactionMaxEntries hard-caps the registry so a pathological
// event stream (many distinct targeted inbounds, no replies) cannot
// grow it without bound. Mirrors dmGateMaxEntries: on overflow,
// expired entries are already swept and the oldest surviving mark is
// evicted — that mark's reaction just stops being removable.
const busyReactionMaxEntries = 4096

// busyStaleMaxPerEntry caps how many orphaned ancestor reactions one
// registry entry retains (codex r7): a stream of overlapping failed
// re-targets on a hot thread would otherwise grow the ancestry — and
// copy it on every displacement — without bound. On overflow the
// OLDEST ancestors drop; their reactions simply stop being removable,
// which is the pre-ancestry behavior.
const busyStaleMaxPerEntry = 16

// mergeStale merges add into existing, deduplicating by message ts
// (first occurrence wins) and capping at busyStaleMaxPerEntry by
// dropping from the front (oldest).
func mergeStale(existing, add []busyTaken) []busyTaken {
	if len(add) == 0 && len(existing) <= busyStaleMaxPerEntry {
		return existing
	}
	seen := map[string]bool{}
	merged := make([]busyTaken, 0, len(existing)+len(add))
	for _, t := range existing {
		if !seen[t.messageTS] {
			seen[t.messageTS] = true
			merged = append(merged, t)
		}
	}
	for _, t := range add {
		if !seen[t.messageTS] {
			seen[t.messageTS] = true
			merged = append(merged, t)
		}
	}
	if len(merged) > busyStaleMaxPerEntry {
		merged = merged[len(merged)-busyStaleMaxPerEntry:]
	}
	return merged
}

// busyReactionAddWait bounds how long the remove side waits for the
// corresponding reactions.add call to finish before issuing
// reactions.remove anyway. It MUST exceed slackAPIClient's timeout
// (30s): the add is bounded by that client, so waiting past it means
// addDone has provably closed and remove-after-add ordering holds; a
// shorter bound would reopen the very race this wait exists to
// prevent (codex r6). The timeout branch is therefore effectively
// unreachable and exists only as a leak backstop.
const busyReactionAddWait = 45 * time.Second

// busyReactionKey identifies one conversation/thread with a pending
// busy mark.
type busyReactionKey struct {
	channel   string
	threadKey string
}

// busyReactionMark is one pending busy reaction: the ts of the Slack
// message the reaction was added to, when it was added (for TTL), and
// the channel the add goroutine closes once its reactions.add call has
// returned. The remove side waits on addDone (bounded by
// busyReactionAddWait) before firing reactions.remove, so a reply that
// lands while the add is still in flight cannot have its remove
// overtaken by the delayed add — which would leave a permanent busy
// emoji on the message.
//
// stale carries orphaned predecessor reactions that still ride under
// this key (codex r6): when a re-target's forward fails while an even
// newer mark owns the key, the failed attempt's restore list merges
// here instead of being lost, so every reaction added under the key
// is eventually removed when the key's current mark concludes.
type busyReactionMark struct {
	busyTaken
	addedAt time.Time
	stale   []busyTaken
}

// busyAsked is who wrote a marked message and whom it was meant for: the
// handle it addressed, or else the bot apps it mentioned (gp-i9lia). Two bot
// apps in one room are two assistants.
type busyAsked struct {
	author string
	target string
	bots   string // bot user ids, sorted, with a space between
}

// busyAskedOf reads busyAsked from an inbound, live or held on disk, and the
// bot apps it mentioned (botsIn). A handle names the assistant by itself.
func busyAskedOf(msg externalInboundMessage, bots string) busyAsked {
	if msg.ExplicitTarget != "" {
		bots = ""
	}
	return busyAsked{author: msg.Actor.ID, target: msg.ExplicitTarget, bots: bots}
}

// botsIn lists the bot apps that text mentions, as busyAsked.bots has them.
// from is the bot whose copy of the message this is: every app in a room sends
// one, so the adapter soon knows them all, and the first copy says for whom
// the message is without waiting for the others.
func (r *busyReactionRegistry) botsIn(text, from string) string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if from != "" {
		r.bots[from] = true
	}
	var ids []string
	for _, m := range slackUserMentionRE.FindAllStringSubmatch(text, -1) {
		if r.bots[m[1]] {
			ids = append(ids, m[1])
		}
	}
	slices.Sort(ids)
	return strings.Join(slices.Compact(ids), " ")
}

// busyThreadKey derives the registry thread key for an inbound
// message: its thread_ts when it is a thread reply, its own ts when
// it is a channel-root message (a reply to it will thread under that
// same ts).
func busyThreadKey(threadTS, messageTS string) string {
	if threadTS != "" {
		return threadTS
	}
	return messageTS
}

// busyReactionRegistry tracks pending busy marks. Safe for concurrent
// callers; the mutex guards the map only — Slack API calls never run
// under it.
//
// A nil *busyReactionRegistry is inert: mark is a no-op and take
// reports no pending mark, so tests (and a misordered main) degrade
// to "no lifecycle" rather than panicking.
type busyReactionRegistry struct {
	mu      sync.Mutex
	entries map[busyReactionKey]busyReactionMark
	// tombstones records keys a reply recently CONSUMED (take /
	// takeConversation). Restoration paths consult them (codex r8): a
	// displaced mark must not be re-parked under a key whose thread
	// already got its reply while the displacing dispatch was in
	// flight — the reply was that thread's one clearing event, so a
	// restored mark would never be consumed and its reaction would
	// stick forever. Blocked marks are returned to the caller for
	// immediate removal instead. Entries expire after
	// busyTombstoneTTL and are swept opportunistically.
	tombstones map[busyReactionKey]busyTombstone
	// overdue holds the reactions of swept marks until nextOverdue
	// hands them out for removal.
	overdue []busyOverdue
	// bots holds the bot user id of every app that sent an event (botsIn).
	bots map[string]bool
	// now is the clock; nil means time.Now. Injectable so tests can
	// drive TTL expiry without sleeping.
	now func() time.Time
}

// busyTombstoneTTL bounds how long a consumed key blocks restoration.
// The races it guards close within one bounded dispatch round trip
// (≤ the 20s gc-forward timeout plus scheduling slack); 5 minutes is
// comfortably past that while keeping the map small.
const busyTombstoneTTL = 5 * time.Minute

// busyTombstoneMaxEntries hard-caps the tombstone map (codex r9):
// every consumed thread writes one, so sustained traffic would grow
// it unboundedly between mark-site sweeps, and traffic stopping would
// strand expired entries. tombstoneLocked sweeps expired entries on
// every insert and evicts the oldest at the cap — an evicted
// tombstone just stops blocking one restoration, the pre-tombstone
// behavior.
const busyTombstoneMaxEntries = 4096

// tombstoneLocked records a consumed key, sweeping expired tombstones
// and enforcing the cap. Called with r.mu held.
func (r *busyReactionRegistry) tombstoneLocked(key busyReactionKey, now time.Time) {
	r.tombstoneBeforeLocked(key, now, "")
}

// tombstoneBeforeLocked is tombstoneLocked with busyTombstone's cutoff. A
// cutoff never narrows a live whole-key tombstone, and a later cutoff never
// widens an earlier one past what it blocked: the widest live block wins.
func (r *busyReactionRegistry) tombstoneBeforeLocked(key busyReactionKey, now time.Time, cutoffTS string) {
	for k, t := range r.tombstones {
		if now.Sub(t.at) > busyTombstoneTTL {
			delete(r.tombstones, k)
		}
	}
	if prev, ok := r.tombstones[key]; ok && cutoffTS != "" && (prev.cutoffTS == "" || compareSlackTS(prev.cutoffTS, cutoffTS) > 0) {
		cutoffTS = prev.cutoffTS
	}
	r.tombstones[key] = busyTombstone{at: now, cutoffTS: cutoffTS}
	if len(r.tombstones) > busyTombstoneMaxEntries {
		var oldestK busyReactionKey
		var oldestAt time.Time
		first := true
		for k, t := range r.tombstones {
			if first || t.at.Before(oldestAt) {
				oldestK, oldestAt, first = k, t.at, false
			}
		}
		if !first {
			delete(r.tombstones, oldestK)
		}
	}
}

func newBusyReactionRegistry() *busyReactionRegistry {
	return &busyReactionRegistry{
		entries:    make(map[busyReactionKey]busyReactionMark),
		tombstones: make(map[busyReactionKey]busyTombstone),
		bots:       make(map[string]bool),
	}
}

// busyTombstone records that a reply consumed a key at `at`. cutoffTS ""
// blocks restoring ANY mark under the key while the tombstone lives (take
// / takeConversation consumed the whole entry); a Slack ts blocks only the
// marks on messages OLDER than it — takeBefore left a newer mark pending
// because the reply predates it, so a failure of that newer inbound's
// forward still restores the newer mark, while the older marks the reply
// answered (displaced into that inbound's hands, or riding as stale
// ancestry) are blocked and removed instead (the lane's codex round 5 on
// gf-xid finding 3f).
type busyTombstone struct {
	at       time.Time
	cutoffTS string
}

// blocks reports whether a live tombstone blocks restoring a mark on
// messageTS at now.
func (t busyTombstone) blocks(messageTS string, now time.Time) bool {
	if now.Sub(t.at) > busyTombstoneTTL {
		return false
	}
	return t.cutoffTS == "" || compareSlackTS(messageTS, t.cutoffTS) < 0
}

func (r *busyReactionRegistry) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// mark records a pending busy reaction on messageTS under
// (channel, threadKey), sweeping expired entries opportunistically
// and evicting the oldest surviving mark if the map is still over
// cap. A re-mark of the same key (human re-tags the agent in the same
// thread before the first reply lands) overwrites — the reaction sits
// on the newest targeted message and the reply clears that one.
//
// busyTaken is one consumed mark: the ts the reaction sits on and the
// channel its add goroutine closes on completion (remove-after-add
// ordering).
//
// asked and topTS say what an answer to this message also answers: the older
// messages at the top of the channel with the same asked (takeOlder). topTS
// is the top-level message this mark speaks for: the message itself, or, for
// an addition in that message's thread with the same asked, the thread's
// first message. "" means that the mark speaks for its own thread only.
type busyTaken struct {
	messageTS string
	addDone   chan struct{}
	asked     busyAsked
	topTS     string
}

// atTop reports whether the marked message itself is at the top of the channel.
func (t busyTaken) atTop() bool {
	return t.topTS != "" && t.topTS == t.messageTS
}

// busyDisplaced is a mark displaced by a re-target, together with the
// registry key it was displaced from — enough to restore it if the
// displacing inbound's forward then fails (codex r5).
type busyDisplaced struct {
	threadKey string
	mark      busyTaken
}

// busyOverdue is a swept mark whose reaction is still on its message.
type busyOverdue struct {
	channel string
	mark    busyTaken
}

// The returned channel is the mark's addDone: the caller's add
// goroutine MUST close it once its reactions.add call has returned so
// the remove side can order remove-after-add. Always non-nil — a
// nil/invalid-args no-op still returns a fresh channel so the caller
// can close it unconditionally. Any mark this overwrites is silently
// discarded — production code uses markBoth, which surfaces
// superseded marks so their reactions can be cleaned up.
func (r *busyReactionRegistry) mark(channel, threadKey, messageTS string) chan struct{} {
	addDone := make(chan struct{})
	if r != nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.markWithDoneLocked(channel, threadKey, busyTaken{messageTS: messageTS, addDone: addDone})
	}
	return addDone
}

// markBoth records the pending mark under EVERY thread key a reply may
// carry (codex r2). The canonical key is the thread root (thread_ts
// for a thread-reply inbound, own ts for a channel-root one) — but
// reply-current and the alias-dispatch instructions thread replies
// under the inbound's OWN ts (Slack normalizes either form into the
// same thread), so a thread-reply inbound is additionally marked under
// its own ts. Both entries share one addDone. A reply consumes both; when
// a re-target displaces the root entry, removeBusyReaction drops the
// sibling (dropSibling).
//
// superseded returns the marks these writes displaced (a human
// re-targeting the same thread before the first reply lands, codex
// r3): those messages already carry a busy reaction that no registry
// entry points at anymore. Once the displacing inbound's forward
// SUCCEEDS the caller must remove those reactions; if the forward
// fails, the caller restores them via cancelBoth instead (codex r5).
// Deduplicated by message ts and never includes messageTS itself.
//
// asked is who wrote the message and whom it was meant for. Without it the
// mark goes by its own thread only.
func (r *busyReactionRegistry) markBoth(channel, threadTS, messageTS string, asked ...busyAsked) (addDone chan struct{}, superseded []busyDisplaced) {
	var by busyAsked
	if len(asked) > 0 {
		by = asked[0]
	}
	return r.markThread(channel, threadTS, messageTS, by, false)
}

// Recovery may finish after a newer targeted reply. Check the current
// thread and write both keys under the same lock as live marks.
func (r *busyReactionRegistry) markThread(channel, threadTS, messageTS string, asked busyAsked, restoring bool) (addDone chan struct{}, superseded []busyDisplaced) {
	if r == nil {
		return make(chan struct{}), nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rootKey := busyThreadKey(threadTS, messageTS)
	if restoring {
		r.sweepLocked(r.clock())
		if current, ok := r.entries[busyReactionKey{channel: channel, threadKey: rootKey}]; ok && compareSlackTS(current.messageTS, messageTS) > 0 {
			return nil, nil
		}
	}
	addDone = make(chan struct{})
	mark := busyTaken{messageTS: messageTS, addDone: addDone, asked: asked}
	if root := r.entries[busyReactionKey{channel: channel, threadKey: rootKey}]; asked.author != "" &&
		(rootKey == messageTS || (root.asked == asked && root.topTS == rootKey)) {
		mark.topTS = rootKey
	}
	seen := map[string]bool{messageTS: true}
	collect := func(key string, old busyTaken, ok bool) {
		if ok && !seen[old.messageTS] {
			seen[old.messageTS] = true
			superseded = append(superseded, busyDisplaced{threadKey: key, mark: old})
		}
	}
	for _, old := range r.markWithDoneLocked(channel, rootKey, mark) {
		collect(rootKey, old, true)
	}
	if threadTS != "" && threadTS != messageTS {
		for _, old := range r.markWithDoneLocked(channel, messageTS, mark) {
			collect(messageTS, old, true)
		}
		// A re-mark (Slack sends a mention of the bot twice) merged each
		// entry's adds by itself. One channel for both, or dropSibling
		// cannot tell that they are one mark.
		root, own := busyReactionKey{channel: channel, threadKey: rootKey}, busyReactionKey{channel: channel, threadKey: messageTS}
		if m, ok := r.entries[root]; ok && r.entries[own].addDone != nil {
			m.addDone = r.entries[own].addDone
			r.entries[root] = m
		}
	}
	return addDone, superseded
}

// markWithDoneLocked is the mark implementation with a caller-supplied
// mark, letting markBoth share one addDone across its two entries.
// Returns every displaced pending reaction — the previous mark (when
// its reaction sits on a DIFFERENT message) plus any stale ancestors
// riding on it (codex r6). A re-mark of the SAME message (a retaken
// Slack redelivery re-marking after a failed dispatch, codex r4)
// merges completion channels instead of overwriting — the earlier
// reactions.add may still be in flight and could land after a remove
// that only waited for the newer add — and keeps the previous entry's
// stale ancestors.
func (r *busyReactionRegistry) markWithDoneLocked(channel, threadKey string, mark busyTaken) (displaced []busyTaken) {
	if r == nil || channel == "" || threadKey == "" || mark.messageTS == "" {
		return nil
	}
	now := r.clock()
	r.sweepLocked(now)
	key := busyReactionKey{channel: channel, threadKey: threadKey}
	var keepStale []busyTaken
	if prev, present := r.entries[key]; present {
		switch {
		case prev.messageTS != mark.messageTS:
			displaced = append([]busyTaken{prev.busyTaken}, prev.stale...)
		default:
			keepStale = prev.stale
			if prev.addDone != nil && prev.addDone != mark.addDone {
				prevDone, addDone := prev.addDone, mark.addDone
				merged := make(chan struct{})
				go func() {
					<-prevDone
					<-addDone
					close(merged)
				}()
				mark.addDone = merged
			}
		}
	}
	r.entries[key] = busyReactionMark{busyTaken: mark, addedAt: now, stale: keepStale}
	// A fresh targeted inbound re-arms the thread: the next reply is a
	// legitimate clearing event, so any consumed-key tombstone stops
	// applying (tombstones only block RESTORING old marks, codex r8).
	delete(r.tombstones, key)
	if len(r.entries) > busyReactionMaxEntries {
		r.evictOldestLocked()
	}
	return displaced
}

// cancelBoth removes the entries markBoth created for (channel,
// threadTS, messageTS) — the inbound never reached gc, so no reply
// will ever come to clear them — restores any marks that inbound had
// displaced (their agents may still be working and their reactions
// were deliberately NOT removed yet, codex r5), and closes addDone so
// any waiter that already consumed a mark proceeds to its benign
// no-op remove (the reactions.add for a cancelled mark never fires).
// Entries are deleted only while they still point at messageTS, and a
// restore never clobbers a key a racing retry has already re-marked.
// Callers must run this BEFORE releasing the event's dedup claim, so
// a woken redelivery cannot re-mark the timestamp while the old
// attempt's cancellation is still in flight.
func (r *busyReactionRegistry) cancelBoth(channel, threadTS, messageTS string, addDone chan struct{}, restore []busyDisplaced) (blocked []busyTaken) {
	blocked, _ = r.cancelBothTaken(channel, threadTS, messageTS, addDone, restore)
	return blocked
}

// HOLD cleanup also needs the removed marks' merged completion channels:
// concurrent Slack twins may have registered more than this event's add.
func (r *busyReactionRegistry) cancelBothTaken(channel, threadTS, messageTS string, addDone chan struct{}, restore []busyDisplaced) (blocked, cancelled []busyTaken) {
	if r != nil && channel != "" && messageTS != "" {
		r.mu.Lock()
		now := r.clock()
		keys := []string{busyThreadKey(threadTS, messageTS)}
		if threadTS != "" && threadTS != messageTS {
			keys = append(keys, messageTS)
		}
		// Restore pool: the marks this failed inbound displaced, plus
		// any stale ancestors that were riding on the cancelled
		// entries themselves (merged there by an even earlier failed
		// re-target, codex r6). Grouped per key.
		perKey := map[string][]busyTaken{}
		for _, d := range restore {
			perKey[d.threadKey] = append(perKey[d.threadKey], d.mark)
		}
		for _, k := range keys {
			key := busyReactionKey{channel: channel, threadKey: k}
			if m, ok := r.entries[key]; ok && m.messageTS == messageTS {
				cancelled = append(cancelled, m.busyTaken)
				delete(r.entries, key)
				perKey[k] = append(perKey[k], m.stale...)
			}
		}
		blocked = r.restoreLocked(channel, now, perKey)
		r.mu.Unlock()
	}
	if addDone != nil {
		close(addDone)
	}
	return blocked, cancelled
}

// restoreLocked re-parks per-key mark pools: an unowned key gets the
// pool's first mark as its entry (rest as stale ancestry); a key a
// racing retry or newer re-target owns is never clobbered — the pool
// merges into its stale ancestry so its conclusion still clears them.
// A key whose thread was CONSUMED by a reply after the displacement
// (live tombstone, codex r8) blocks restoration entirely — that reply
// was the thread's one clearing event, so a restored mark would never
// be consumed; the blocked marks are returned for the caller to
// remove their reactions instead. A mark that takeOlder's answer
// covered while it was displaced is blocked the same way. Ancestry is
// deduplicated and
// bounded (busyStaleMaxPerEntry). Called with r.mu held.
func (r *busyReactionRegistry) restoreLocked(channel string, now time.Time, perKey map[string][]busyTaken) (blocked []busyTaken) {
	for k, marks := range perKey {
		if len(marks) == 0 {
			continue
		}
		key := busyReactionKey{channel: channel, threadKey: k}
		var restorable []busyTaken
		for _, m := range marks {
			t, dead := r.tombstones[key]
			older, answered := r.tombstones[busyAskedKey(channel, m.asked)]
			if (dead && t.blocks(m.messageTS, now)) || (answered && m.atTop() && older.blocks(m.messageTS, now)) {
				blocked = append(blocked, m)
			} else {
				restorable = append(restorable, m)
			}
		}
		if len(restorable) == 0 {
			continue
		}
		marks = restorable
		if cur, taken := r.entries[key]; taken {
			cur.stale = mergeStale(cur.stale, marks)
			r.entries[key] = cur
			continue
		}
		r.entries[key] = busyReactionMark{busyTaken: marks[0], addedAt: now, stale: mergeStale(nil, marks[1:])}
	}
	return blocked
}

// restoreDisplaced re-parks marks a failed delivery had displaced
// (codex r7): the displacing message's affordance is being rolled
// back, but the displaced agents may still be working and their
// reactions were deliberately not removed. Marks blocked by a
// consumed-key tombstone are returned — the caller must remove their
// reactions (codex r8).
func (r *busyReactionRegistry) restoreDisplaced(channel string, restore []busyDisplaced) (blocked []busyTaken) {
	if r == nil || channel == "" || len(restore) == 0 {
		return nil
	}
	perKey := map[string][]busyTaken{}
	for _, d := range restore {
		perKey[d.threadKey] = append(perKey[d.threadKey], d.mark)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.restoreLocked(channel, r.clock(), perKey)
}

// takeConversation removes and returns every pending mark in channel,
// deduplicated by message ts (dual-key entries share one message).
// Backs the unthreaded-reply path (codex r3): the documented default
// `gc slack reply-current` posts at channel root with no thread ts,
// so a delivered root publish clears every busy affordance pending in
// that conversation rather than leaving hourglasses stuck forever.
// An entry past its TTL is returned like any other: its reaction is still
// on the message.
func (r *busyReactionRegistry) takeConversation(channel string) []busyTaken {
	return r.takeConversationBefore(channel, "")
}

// takeConversationBefore is takeConversation with takeBefore's cutoff: a
// mark on a message at or after cutoffTS stays pending.
func (r *busyReactionRegistry) takeConversationBefore(channel, cutoffTS string) []busyTaken {
	if r == nil || channel == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()
	seen := map[string]bool{}
	var taken []busyTaken
	for k, m := range r.entries {
		if k.channel != channel {
			continue
		}
		if cutoffTS != "" && compareSlackTS(m.messageTS, cutoffTS) >= 0 {
			// As in takeBefore: the newer mark stays, its answered
			// ancestry is taken, and the key is tombstoned below the
			// cutoff.
			for _, t := range r.takeAnsweredStaleLocked(k, cutoffTS, now) {
				if !seen[t.messageTS] {
					seen[t.messageTS] = true
					taken = append(taken, t)
				}
			}
			continue
		}
		delete(r.entries, k)
		r.tombstoneLocked(k, now)
		for _, t := range append([]busyTaken{m.busyTaken}, m.stale...) {
			if !seen[t.messageTS] {
				seen[t.messageTS] = true
				taken = append(taken, t)
			}
		}
	}
	return taken
}

// takeMessage removes the entries markBoth created for (channel,
// threadTS, messageTS) while they still point at messageTS, returning
// that message's pending reaction for removal. Backs the
// alias-delivery-failure path (codex r6): the reactions.add already
// launched but no reply is coming (the addressed session never got
// the message and the bound session stays silent), so the emoji must
// come off now. Stale ancestors riding on a consumed entry are NOT
// removed — their messages' fate is independent — they are re-parked
// under the key so a later conclusion still clears them.
func (r *busyReactionRegistry) takeMessage(channel, threadTS, messageTS string) []busyTaken {
	if r == nil || channel == "" || messageTS == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()
	keys := []string{busyThreadKey(threadTS, messageTS)}
	if threadTS != "" && threadTS != messageTS {
		keys = append(keys, messageTS)
	}
	var taken []busyTaken
	seen := map[string]bool{}
	for _, k := range keys {
		key := busyReactionKey{channel: channel, threadKey: k}
		m, ok := r.entries[key]
		if !ok || m.messageTS != messageTS {
			continue
		}
		delete(r.entries, key)
		if !seen[m.messageTS] {
			seen[m.messageTS] = true
			taken = append(taken, m.busyTaken)
		}
		if len(m.stale) > 0 {
			// Re-park the ancestors: first becomes the key's mark,
			// the rest stay stale on it.
			r.entries[key] = busyReactionMark{busyTaken: m.stale[0], addedAt: now, stale: mergeStale(nil, m.stale[1:])}
		}
	}
	return taken
}

// take removes and returns every pending reaction for (channel,
// threadKey) — the current mark plus any stale ancestors riding on it
// (codex r6) — and also consumes every OTHER entry in the channel
// pointing at the same message (codex r10): markBoth records a
// thread-reply inbound under both its thread root and its own ts, and
// a reply threading under one alias is the clearing event for both;
// leaving the sibling behind would strand it (and any ancestors an
// overlapping failed re-target parked on it) with no later clearing
// event. All consumed keys are tombstoned. An entry past its TTL is
// returned like any other: a late answer clears its message too.
func (r *busyReactionRegistry) take(channel, threadKey string) []busyTaken {
	return r.takeBefore(channel, threadKey, "")
}

// takeBefore is take with a cutoff: an entry whose mark sits on a message
// at or after cutoffTS (a Slack ts; "" means no cutoff) is left in place,
// untouched — the inbound it marks arrived after the reply that is clearing
// marks was posted, so that reply did not answer it (the lane's codex round
// 3 on gf-xid finding 3f: a retry re-verified long after its post would
// otherwise take the mark a newer inbound registered in the same thread).
// Stale ancestors ride on the entry they were displaced into and are older
// than it, so the cutoff on the entry's own mark covers them.
func (r *busyReactionRegistry) takeBefore(channel, threadKey, cutoffTS string) []busyTaken {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := busyReactionKey{channel: channel, threadKey: threadKey}
	m, present := r.entries[key]
	if !present {
		return nil
	}
	now := r.clock()
	if cutoffTS != "" && compareSlackTS(m.messageTS, cutoffTS) >= 0 {
		// The thread's mark is newer than the reply: it stays. The reply
		// still answers everything older — the stale ancestors riding on
		// this entry are taken, and a cutoff tombstone keeps the marks the
		// newer inbound displaced from being restored should its forward
		// fail (they are returned to that caller for removal instead).
		var taken []busyTaken
		for _, k := range r.keysOfLocked(channel, m.messageTS) {
			taken = append(taken, r.takeAnsweredStaleLocked(k, cutoffTS, now)...)
		}
		return taken
	}
	delete(r.entries, key)
	r.tombstoneLocked(key, now)
	seen := map[string]bool{}
	var taken []busyTaken
	collect := func(cm busyReactionMark) {
		for _, t := range append([]busyTaken{cm.busyTaken}, cm.stale...) {
			if !seen[t.messageTS] {
				seen[t.messageTS] = true
				taken = append(taken, t)
			}
		}
	}
	collect(m)
	for k, sib := range r.entries {
		if k.channel != channel || sib.messageTS != m.messageTS {
			continue
		}
		delete(r.entries, k)
		r.tombstoneLocked(k, now)
		collect(sib)
	}
	return taken
}

// busyAskedKey is the tombstone key of takeOlder. The NUL keeps it apart from
// every thread key.
func busyAskedKey(channel string, asked busyAsked) busyReactionKey {
	return busyReactionKey{channel: channel, threadKey: asked.author + "\x00" + asked.target + "\x00" + asked.bots}
}

// answeredBy reports what an answer in the thread threadKey answers besides
// that thread: the messages of asked at the top of the channel older than
// topTS ("" means none). marked is false when the thread has no mark. It
// consumes nothing.
func (r *busyReactionRegistry) answeredBy(channel, threadKey string) (asked busyAsked, topTS string, marked bool) {
	if r == nil {
		return busyAsked{}, "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m, marked := r.entries[busyReactionKey{channel: channel, threadKey: threadKey}]
	return m.asked, m.topTS, marked
}

// takeOlder removes and returns the marks on asked's messages at the top of
// channel that are older than topTS, the message of asked that was answered
// (gp-i9lia). A person who writes four messages and gets one answer, in the
// thread of the last one, has their answer: nothing else would take the
// hourglass off the other three. A mark on any other message stays, also when
// it shares a key with one that goes.
//
// An older message whose mark is in the hands of an addition's dispatch right
// now is not in the registry. The tombstone under asked's own key keeps
// restoreLocked from parking it again, as codex r8 has it for one thread.
func (r *busyReactionRegistry) takeOlder(channel string, asked busyAsked, topTS string) []busyTaken {
	if r == nil || channel == "" || asked.author == "" || topTS == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock()
	r.tombstoneBeforeLocked(busyAskedKey(channel, asked), now, topTS)
	var taken []busyTaken
	for k, m := range r.entries {
		if k.channel != channel {
			continue
		}
		var kept []busyTaken
		for _, t := range append([]busyTaken{m.busyTaken}, m.stale...) {
			if t.asked == asked && t.atTop() && compareSlackTS(t.messageTS, topTS) < 0 {
				taken = append(taken, t)
			} else {
				kept = append(kept, t)
			}
		}
		switch {
		case len(kept) > len(m.stale):
			// Nothing of this entry was answered.
		case len(kept) == 0:
			delete(r.entries, k)
			r.tombstoneBeforeLocked(k, now, topTS)
		default:
			r.entries[k] = busyReactionMark{busyTaken: kept[0], addedAt: m.addedAt, stale: kept[1:]}
		}
	}
	return taken
}

// firstAnswer reports whether an answer in the thread threadKey is the first
// the registry hears of: no mark there and no recent answer, as after a
// restart. It notes the answer, so that a session that posts many times in one
// thread asks Slack once in busyTombstoneTTL and not once a post.
func (r *busyReactionRegistry) firstAnswer(channel, threadKey string) bool {
	if r == nil || channel == "" || threadKey == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := busyReactionKey{channel: channel, threadKey: threadKey}
	now := r.clock()
	if t, known := r.tombstones[key]; known && now.Sub(t.at) <= busyTombstoneTTL {
		return false
	}
	if _, marked := r.entries[key]; marked {
		return false
	}
	r.tombstoneLocked(key, now)
	return true
}

// keysOfLocked lists the registry keys in channel whose entry marks
// messageTS (the dual keys markBoth creates). Called with r.mu held.
func (r *busyReactionRegistry) keysOfLocked(channel, messageTS string) []busyReactionKey {
	var keys []busyReactionKey
	for k, m := range r.entries {
		if k.channel == channel && m.messageTS == messageTS {
			keys = append(keys, k)
		}
	}
	return keys
}

// takeAnsweredStaleLocked implements takeBefore's skip branch for one key
// whose own mark is newer than cutoffTS: the stale ancestors on messages
// older than the cutoff leave the entry and are returned, and the key gets a
// cutoff tombstone so the marks displaced by the newer
// inbound — held by its goroutine for a possible restore — are blocked below
// the cutoff too. Called with r.mu held.
func (r *busyReactionRegistry) takeAnsweredStaleLocked(key busyReactionKey, cutoffTS string, now time.Time) []busyTaken {
	m, present := r.entries[key]
	if !present {
		return nil
	}
	var taken, kept []busyTaken
	for _, t := range m.stale {
		if compareSlackTS(t.messageTS, cutoffTS) < 0 {
			taken = append(taken, t)
		} else {
			kept = append(kept, t)
		}
	}
	m.stale = kept
	r.entries[key] = m
	r.tombstoneBeforeLocked(key, now, cutoffTS)
	return taken
}

// pending reports the recorded message ts for (channel, threadKey)
// without consuming or TTL-checking the entry. Test/observability
// helper.
func (r *busyReactionRegistry) pending(channel, threadKey string) (messageTS string, ok bool) {
	if r == nil {
		return "", false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	m, present := r.entries[busyReactionKey{channel: channel, threadKey: threadKey}]
	if !present {
		return "", false
	}
	return m.messageTS, true
}

// size reports the number of pending marks. Test helper.
func (r *busyReactionRegistry) size() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}

// nextOverdue hands out one message whose mark is past its TTL, for the
// removal of its reaction (gp-i9lia). It looks anew on every call: a message
// that was marked again in the meantime, by a redelivery or a recovery, keeps
// its reaction for the new mark's sake, because a removal now would race the
// new add.
func (r *busyReactionRegistry) nextOverdue() (channel string, mark busyTaken, ok bool) {
	if r == nil {
		return "", busyTaken{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked(r.clock())
	for len(r.overdue) > 0 {
		next := r.overdue[0]
		// markBoth's two entries for one message run out together.
		r.overdue = slices.DeleteFunc(r.overdue, func(o busyOverdue) bool {
			return o.channel == next.channel && o.mark.messageTS == next.mark.messageTS
		})
		if !r.markedLocked(next.channel, next.mark.messageTS) {
			return next.channel, next.mark, true
		}
	}
	return "", busyTaken{}, false
}

// markedLocked reports whether a mark, or an ancestor riding on one, is on
// messageTS. Called with r.mu held.
func (r *busyReactionRegistry) markedLocked(channel, messageTS string) bool {
	for k, m := range r.entries {
		if k.channel == channel && (m.messageTS == messageTS ||
			slices.ContainsFunc(m.stale, func(t busyTaken) bool { return t.messageTS == messageTS })) {
			return true
		}
	}
	return false
}

// dropSibling forgets the entry under gone's own ts when gone's reaction is
// coming off. markBoth made it beside the thread root's entry, and only that
// one is displaced by an addition in the thread: left behind, it would run out
// and cost a removal for a message that is bare already. The shared addDone
// tells it from a newer mark on the same message.
func (r *busyReactionRegistry) dropSibling(channel string, gone busyTaken) {
	if r == nil || gone.addDone == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := busyReactionKey{channel: channel, threadKey: gone.messageTS}
	if m, ok := r.entries[key]; ok && m.messageTS == gone.messageTS && m.addDone == gone.addDone && len(m.stale) == 0 {
		delete(r.entries, key)
		r.tombstoneLocked(key, r.clock())
	}
}

// sweepLocked drops expired tombstones, and moves expired marks with their
// stale ancestors to overdue. Called with r.mu held.
func (r *busyReactionRegistry) sweepLocked(now time.Time) {
	for k, m := range r.entries {
		if now.Sub(m.addedAt) > busyReactionTTL {
			delete(r.entries, k)
			for _, t := range append([]busyTaken{m.busyTaken}, m.stale...) {
				r.overdue = append(r.overdue, busyOverdue{channel: k.channel, mark: t})
			}
		}
	}
	for k, t := range r.tombstones {
		if now.Sub(t.at) > busyTombstoneTTL {
			delete(r.tombstones, k)
		}
	}
}

// evictOldestLocked drops the single oldest mark. Called with r.mu
// held, only on the insert that pushed the map past the cap (expired
// entries were already swept by mark).
func (r *busyReactionRegistry) evictOldestLocked() {
	var oldestKey busyReactionKey
	var oldestAt time.Time
	first := true
	for k, m := range r.entries {
		if first || m.addedAt.Before(oldestAt) {
			oldestKey, oldestAt, first = k, m.addedAt, false
		}
	}
	if !first {
		delete(r.entries, oldestKey)
	}
}
