import Foundation
import Testing

@testable import IMsgCore

/// The limits, asked of imsg's own queries and of its own send step. The same file runs against
/// the unpatched source, where every one of these tests fails, and against the patched source.
/// `Line` hides the few places where the two sources are called differently.
/// No script runs: the send step hands its script to a closure.
@Suite struct LimitTests {
  let made: MadeUpStore

  init() throws { made = try MadeUpStore() }

  /// Opened at each use: the patched program reads one snapshot and would miss a later change.
  func store() throws -> MessageStore { try Line.open(made.path) }

  func seen() throws -> [Message] {
    try store().messagesAfter(afterRowID: 3, chatID: nil, limit: 100, includeReactions: true)
  }

  // MARK: old rows and old chats

  @Test func newRowInAnOldChatStaysHidden() throws {
    #expect(try seen().map(\.text) == ["first", "reply"])
  }

  @Test func rowAboveTheRowFloorButDatedBelowTheDateFloorStaysHidden() throws {
    try made.db.run("DELETE FROM chat_message_join WHERE message_id = 6")
    try made.db.run("UPDATE message SET text = 'moved' WHERE ROWID = 6")
    try made.db.run("INSERT INTO chat_message_join VALUES (3, 6)")
    try made.db.run("UPDATE message SET date = date - 1 WHERE ROWID = 6")
    #expect(try seen().map(\.guid) == ["first", "reply"])
  }

  @Test func rowBelowTheRowFloorStaysHiddenEvenWhenAskedForFromZero() throws {
    try made.db.run("UPDATE chat_message_join SET chat_id = 3 WHERE message_id = 1")
    let all = try store().messagesAfter(afterRowID: 0, chatID: nil, limit: 100)
    #expect(all.map(\.guid) == ["first", "reply"])
  }

  @Test func editBelowTheFloorIsNeitherStampedNorRead() throws {
    #expect(try store().mutationStamps(chatID: nil).isEmpty)
    #expect(try store().mutationMessage(rowID: 1, chatID: nil) == nil)
    #expect(try store().mutationMessage(rowID: 6, chatID: nil) == nil)
  }

  @Test func replyParentBelowTheFloorIsNotRead() throws {
    let reply = try #require(try seen().first { $0.guid == "reply" })
    #expect(reply.replyToGUID == "parent")
    #expect(reply.replyToText == nil)
  }

  @Test func reactionBelowTheFloorIsNotRead() throws {
    let all = try store().messagesAfter(
      afterRowID: 0, chatID: nil, limit: 100, includeReactions: true)
    #expect(all.allSatisfy { !$0.isReaction })
  }

  @Test func filesOfAHiddenRowAreNotListed() throws {
    #expect(try store().attachments(for: 1).isEmpty)
    #expect(try store().attachments(for: 6).isEmpty)
  }

  @Test func receiptBelowTheFloorIsNotRead() throws {
    #expect(try store().messageSendStatus(guid: "below-row") == nil)
    #expect(try store().messageSendStatus(guid: "in-old-chat") == nil)
  }

  /// Whatever a query of the program asks of these names, the floor has answered first.
  @Test(arguments: [
    "message WHERE guid IN ('below-row', 'parent', 'below-reaction', 'in-old-chat')",
    "chat WHERE ROWID <= 2", "chat_message_join WHERE chat_id <= 2",
    "chat_handle_join WHERE chat_id <= 2", "message_attachment_join", "attachment",
  ])
  func noTableNameReachesBelowTheFloor(table: String) throws {
    let count = try store().withConnection { try $0.scalar("SELECT COUNT(*) FROM \(table)") }
    #expect(count as? Int64 == 0)
  }

  // MARK: the chat lookup

  @Test(arguments: ["old-direct", "old-group", "other-account"])
  func chatOfAnotherAccountOrBelowTheFloorIsNoTarget(guid: String) throws {
    #expect(try Line.target(store(), guid) == nil)
  }

  @Test func twoChatsWithOneIdentifierAreNoTarget() throws {
    try made.chat("fresh", account: MadeUpStore.pinned)
    #expect(try Line.target(store(), "fresh") == nil)
  }

  // MARK: what a request must name

  @Test func aRequestWithoutAStorePathIsRefused() throws {
    #expect(try Line.read(path: nil, floor: true) == "refused store path")
  }

  @Test func aRequestWithoutAFloorIsRefused() throws {
    #expect(try Line.read(path: made.path, floor: false) == "refused floor")
  }

  // MARK: the send

  @Test(arguments: ["old-direct", "old-group", "other-account"])
  func nothingIsHandedOverForAnOldChatOrAnotherAccount(guid: String) throws {
    #expect(try Line.send(made, to: guid).isEmpty)
  }

  @Test func nothingIsHandedOverWithoutAChat() throws {
    #expect(try Line.send(made, to: nil).isEmpty)
  }

  @Test func nothingIsHandedOverWhenTheMembersChanged() throws {
    try made.db.run("INSERT INTO handle (id) VALUES ('second@example.invalid')")
    try made.db.run("INSERT INTO chat_handle_join VALUES (3, 2)")
    #expect(try Line.send(made, to: "fresh").isEmpty)
  }

  @Test func nothingIsHandedOverWhenANewerRowArrived() throws {
    try made.message("newer", "newer", chat: 3, date: MadeUpStore.floorDate)
    #expect(try Line.send(made, to: "fresh").isEmpty)
  }

  @Test func aFailedChatLookupTakesNoSecondRoad() throws {
    #expect(try Line.send(made, to: "fresh", recipient: "+15555550100", lookupFails: true).count == 1)
  }

  @Test func theScriptHoldsNoOtherRoad() throws {
    let script = try #require(try Line.send(made, to: "fresh").first).script
    for road in ["buddy", "first service", "service type is SMS", "tell application"] {
      #expect(!script.contains(road), "\(road)")
    }
  }

  @Test func theScriptIsGivenEverythingItHasToCompare() throws {
    let input = try #require(try Line.send(made, to: "fresh").first).input
    for word in [MadeUpStore.pinned, "epoch-1", MadeUpStore.person, "fresh"] {
      #expect(input.contains(word), "\(word)")
    }
  }
}
