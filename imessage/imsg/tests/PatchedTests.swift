import Foundation
import SQLite
import Testing

@testable import IMsgCore

/// What only the patched source has: the operations of the line, and what imsg's decoder gives it.
@Suite struct PatchedTests {
  let made: MadeUpStore

  init() throws { made = try MadeUpStore() }

  func watch(_ change: (inout [String: Any]) -> Void = { _ in }) throws -> Line.Answer {
    var request = try Line.request("watch", path: made.path)
    change(&request)
    return try Line.ask(request)
  }

  @Test func aWithheldRowIsANumberAndNothingElse() throws {
    try made.message("elsewhere", "HIDDEN on another account", chat: 4, date: MadeUpStore.floorDate)
    let output = LineProgram(sender: LineSender(runner: Line.live)).answer(
      try JSONSerialization.data(withJSONObject: Line.request("watch", path: made.path)))
    #expect(!String(decoding: output, as: UTF8.self).contains("HIDDEN"))
    let rows = try #require(try watch().rows)
    #expect(rows.map(\.id) == [4, 5, 6, 7])
    #expect(rows.map(\.withheld) == [false, false, true, true])
  }

  @Test func oneEarlyDateHoldsTheWholeBatch() throws {
    try made.message("early", "HIDDEN early", chat: 3, date: MadeUpStore.floorDate - 1)
    let answer = try watch()
    #expect(answer.early == 1)
    #expect(answer.first == 7)
    #expect(answer.rows?.isEmpty == true)
  }

  @Test func aRowWithoutADateIsEarly() throws {
    try made.db.run("UPDATE message SET date = NULL WHERE ROWID = 6")
    let answer = try watch()
    #expect(answer.early == 1)
    #expect(answer.first == 6)
  }

  @Test func aRowAlsoJoinedToAnUnnamedChatIsWithheld() throws {
    try made.db.run("INSERT INTO chat_message_join VALUES (NULL, 4)")
    #expect(try watch().rows?.map(\.withheld) == [true, false, true])
  }

  @Test func aReviewedRowIsPassedAndNeverShownAgain() throws {
    let answer = try watch {
      var floor = $0["floor"] as? [String: Any]
      floor?["refused"] = [6]
      $0["floor"] = floor
    }
    #expect(answer.rows?.map(\.id) == [4, 5])
  }

  @Test func theFirstMessageRaisesTheDateFloor() throws {
    try made.db.run("UPDATE message SET date = date + 10 WHERE ROWID IN (4, 6)")
    let answer = try watch {
      var floor = $0["floor"] as? [String: Any]
      floor?["rises"] = true
      $0["floor"] = floor
    }
    #expect(answer.early == 1)
    #expect(answer.first == 5)
  }

  @Test(arguments: [5.0, 120.0])
  func aRowWithoutAChatIsWaitedForAMoment(age: Double) throws {
    let born = Date().timeIntervalSince1970 - MessageStore.appleEpochOffset - age
    let nanos = Int64(born * 1_000_000_000)
    try made.db.run("UPDATE message SET date = ?", nanos)
    try made.message("late", "HIDDEN no chat yet", chat: nil, date: nanos)
    try made.message("after", "after", chat: 3, date: nanos)
    let answer = try watch {
      var floor = $0["floor"] as? [String: Any]
      floor?["date"] = "1"
      $0["floor"] = floor
    }
    let rows = try #require(answer.rows)
    #expect(rows.map(\.id) == (age < 60 ? [4, 5, 6] : [4, 5, 6, 7, 8]))
  }

  @Test func anEditAboveTheFloorComesBackOnce() throws {
    try made.db.run("UPDATE message SET date_edited = 9, text = 'changed' WHERE ROWID = 4")
    let rows = try #require(try watch { $0["after"] = 6 }.rows)
    #expect(rows.map(\.text) == ["changed"])
    #expect(rows.map(\.event) == ["edit"])
    #expect(rows.map(\.mutation) == [true])
  }

  @Test func aBodyKeptOnlyInTheArchiveIsDecoded() throws {
    let text = "only in the archive"
    let head: [UInt8] = [4, 11] + Array("streamtyped".utf8) + [0x81, 0xE8, 0x03, 0x01, 0x2B]
    let body = Blob(bytes: head + [UInt8(text.utf8.count)] + Array(text.utf8) + [0x86, 0x84])
    try made.message("archived", nil, chat: 3, date: MadeUpStore.floorDate, body: body)
    #expect(try watch().rows?.last?.text == text)
  }

  @Test func aPollPayloadIsNotParsed() throws {
    try made.db.execute("ALTER TABLE message ADD COLUMN balloon_bundle_id TEXT")
    try made.db.execute("ALTER TABLE message ADD COLUMN payload_data BLOB")
    try made.db.run(
      "UPDATE message SET balloon_bundle_id = ?, payload_data = ?, text = 'a poll' WHERE ROWID = 4",
      MessagePollDecoder.pollsBundleIdentifier, Blob(bytes: [0x62, 0x70, 0xFF]))
    #expect(try Line.open(made.path).messagesAfter(afterRowID: 3, chatID: nil, limit: 1).first?.poll == nil)
    #expect(try watch().rows?.first?.text == "a poll")
  }

  @Test func anUnsendRecordedOnlyInItsPartsIsAnUnsend() throws {
    let info: [String: Any] = ["otr": ["0": ["lo": 0, "le": 4]], "rp": [0]]
    let data = try PropertyListSerialization.data(
      fromPropertyList: info, format: .binary, options: 0)
    try made.message(
      "taken-back", "HIDDEN", chat: 3, date: MadeUpStore.floorDate, edited: 5,
      summary: Blob(bytes: [UInt8](data)))
    let row = try #require(try watch().rows?.last)
    #expect(row.event == "unsend")
    #expect(row.text == "")
  }

  @Test func inspectionNamesTheRunnerAndReadsNoRow() throws {
    let answer = try Line.ask(["op": "inspect", "store": made.path])
    #expect(answer.runner == "closure")
    #expect(answer.store == true)
    #expect(answer.newest == 6)
    #expect(answer.rows == nil)
    try made.db.execute("ALTER TABLE message DROP COLUMN destination_caller_id")
    #expect(try Line.ask(["op": "inspect", "store": made.path]).store == false)
  }

  // MARK: an account that has never held a row

  func inspect(_ path: String) throws -> Line.Answer {
    try Line.ask(["op": "inspect", "store": path])
  }

  @Test(arguments: [[0, 0], [0, 1], [1, 0]] as [[Int64]])
  func aTableThatNeverHeldARowCountsAsZero(numbers: [Int64]) throws {
    let (message, chat) = (numbers[0], numbers[1])
    let new = try MadeUpStore(seeded: false)
    if chat == 1 { try new.chat("old-direct", account: MadeUpStore.pinned) }
    if message == 1 {
      try new.message("old", "HIDDEN old", chat: nil, date: MadeUpStore.floorDate)
    }
    let answer = try inspect(new.path)
    #expect(answer.store == true)
    #expect(answer.newest == message)
    #expect(answer.newestChat == chat)
    // The first message in the first new chat is above floors that stand at these two numbers.
    try new.chat("fresh", account: MadeUpStore.pinned)
    try new.message("first", "first", chat: chat + 1, date: MadeUpStore.floorDate)
    var request = try Line.request("watch", path: new.path)
    request["after"] = message
    request["floor"] =
      ["row": message, "chat": chat, "date": "1", "refused": [Int](), "rises": true]
      as [String: Any]
    let first = try Line.ask(request)
    #expect(first.early == 0)
    #expect(first.rows?.map(\.text) == ["first"])
    #expect(first.rows?.map(\.withheld) == [false])
  }

  @Test(arguments: ["message", "chat"])
  func rowsWithoutTheirNumberAreABrokenStore(table: String) throws {
    #expect(try inspect(made.path).store == true)
    try made.db.run("DELETE FROM sqlite_sequence WHERE name = ?", table)
    #expect(try inspect(made.path).store == false)
  }

  @Test(arguments: ["message", "chat"])
  func rowsUnderTheNumberZeroAreABrokenStore(table: String) throws {
    try made.db.run("UPDATE sqlite_sequence SET seq = 0 WHERE name = ?", table)
    #expect(try inspect(made.path).store == false)
    // An empty table may have that number.
    let new = try MadeUpStore(seeded: false)
    try new.db.run("INSERT INTO sqlite_sequence VALUES (?, 0)", table)
    #expect(try inspect(new.path).store == true)
  }

  /// Each column in turn is renamed in an empty store of its own, so that the store lacks it.
  /// The line does without two: it never reads the one, and has another place for the other.
  @Test func anEmptyStoreThatLacksAColumnOfTheLineIsBroken() throws {
    let columns = try MadeUpStore(seeded: false).db.prepare(
      "SELECT t.name, c.name FROM sqlite_master t JOIN pragma_table_info(t.name) c"
        + " WHERE t.name NOT LIKE 'sqlite_%' AND c.pk = 0 ORDER BY t.name, c.cid"
    ).map { row in row.compactMap { $0 as? String } }
    #expect(columns.count == 42)
    var spare: [String] = []
    for column in columns {
      let new = try MadeUpStore(seeded: false)
      try new.db.execute("ALTER TABLE \(column[0]) RENAME COLUMN \(column[1]) TO absent")
      if try inspect(new.path).store == true { spare.append(column.joined(separator: ".")) }
    }
    #expect(spare == ["chat.chat_identifier", "message.associated_message_emoji"])
  }

  /// The same empty tables made once more, with one part left out of one table or of them all.
  @Test(arguments: [
    ["", ""], ["", " AUTOINCREMENT"], ["message (", " AUTOINCREMENT"], ["chat (", " AUTOINCREMENT"],
    ["", " destination_caller_id TEXT,"],
  ])
  func anEmptyStoreThatLacksAPartIsBroken(place: [String]) throws {
    let part = place[1]
    let new = try MadeUpStore(seeded: false)
    let tables = try new.db.prepare("SELECT sql FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'")
      .compactMap { $0[0] as? String }
    #expect(tables.count == 7)
    let again = try Connection(new.path + ".again")
    for table in tables {
      let spoiled = table.hasPrefix("CREATE TABLE " + place[0])
      try again.execute(spoiled ? table.replacingOccurrences(of: part, with: "") : table)
    }
    #expect(try inspect(new.path + ".again").store == part.isEmpty)
  }

  @Test func aFileThatIsNoDatabaseIsBroken() throws {
    let path = made.path + ".text"
    try String(repeating: "not a database, ", count: 64)
      .write(toFile: path, atomically: true, encoding: .utf8)
    #expect(try inspect(path).store == false)
    #expect(try inspect(made.path + ".missing").store == false)
  }

  @Test func theStoreCannotBeWritten() throws {
    let store = try Line.open(made.path)
    for change in ["DELETE FROM main.message", "CREATE TEMP TABLE added (a)"] {
      #expect(throws: (any Error).self) { try store.withConnection { try $0.run(change) } }
    }
  }

  @Test func aRelativePathIsNoStore() throws {
    #expect(try Line.ask(["op": "inspect", "store": "made-up.sqlite"]).refused == "store path")
  }

  @Test func aReplacedStoreIsRefused() throws {
    let request = try Line.request("watch", path: made.path)
    try replaceTheStore()
    #expect(try Line.ask(request).refused == "generation")
  }

  @Test func aStoreReplacedDuringTheReadIsRefused() throws {
    let request = try JSONDecoder().decode(
      LineProgram.Request.self,
      from: JSONSerialization.data(withJSONObject: Line.request("watch", path: made.path)))
    let program = LineProgram(sender: LineSender(runner: Line.live))
    #expect(throws: LineRefusal.self) {
      try program.reading(made.path, request) { _ in try replaceTheStore() }
    }
  }

  func replaceTheStore() throws {
    let url = URL(fileURLWithPath: made.path)
    let copy = url.deletingLastPathComponent().appendingPathComponent("copy")
    try FileManager.default.copyItem(at: url, to: copy)
    _ = try FileManager.default.replaceItemAt(url, withItemAt: copy)
  }

  @Test func aLinkIsNoStore() throws {
    let link = made.path + ".link"
    try FileManager.default.createSymbolicLink(atPath: link, withDestinationPath: made.path)
    #expect(try Line.ask(["op": "inspect", "store": made.path]).store == true)
    #expect(try Line.ask(["op": "inspect", "store": link]).store == false)
  }

  @Test func openingNeedsAWholePath() {
    #expect(throws: LineRefusal.self) { try Line.open("made-up.sqlite") }
  }

  @Test func oneReadSeesOneStateOfTheStore() throws {
    let store = try Line.open(made.path)
    try made.message("newer", "newer", chat: 3, date: MadeUpStore.floorDate)
    #expect(try store.sequence("message") == 6)
    #expect(try Line.open(made.path).sequence("message") == 7)
  }

  @Test func theStoreMayNotNameFunctionsOfItsOwn() throws {
    let trusted = try Line.open(made.path).withConnection { try $0.scalar("PRAGMA trusted_schema") }
    #expect(trusted as? Int64 == 0)
  }

  @Test(arguments: ["row", "chat"])
  func aFloorBelowZeroIsNoFloor(name: String) throws {
    let answer = try watch {
      var floor = $0["floor"] as? [String: Any]
      floor?[name] = -1
      $0["floor"] = floor
    }
    #expect(answer.refused == "floor")
  }

  @Test func openingCreatesNoStore() throws {
    let missing = made.path + ".missing"
    #expect(throws: (any Error).self) { try Line.open(missing) }
    #expect(!FileManager.default.fileExists(atPath: missing))
  }

  // MARK: one difference is enough

  @Test(arguments: [
    "chat SET account_id = 'other'", "chat SET account_id = NULL",
    "chat SET account_login = 'other'", "chat SET last_addressed_handle = 'other'",
    "message SET account = 'other'", "message SET destination_caller_id = 'other'",
  ])
  func aRowThatDiffersInOneColumnIsWithheld(change: String) throws {
    try made.db.run("UPDATE \(change)")
    #expect(try watch().rows?.map(\.withheld) == [true, true, true])
  }

  @Test(arguments: [
    "account_id = 'other'", "account_id = NULL", "account_login = 'other'",
    "last_addressed_handle = 'other'", "service_name = 'SMS'", "style = 44", "guid = ''",
  ])
  func aChatThatDiffersInOneColumnIsNoTarget(change: String) throws {
    #expect(try Line.target(Line.open(made.path), "fresh") == "fresh")
    try made.db.run("UPDATE chat SET \(change) WHERE ROWID = 3")
    #expect(try Line.target(Line.open(made.path), "fresh") == nil)
  }

  @Test(arguments: ["message SET service = 'SMS'", "chat SET service_name = 'SMS'"])
  func aRowOfAnotherServiceNamesNoMemberAndNoFile(change: String) throws {
    try made.db.run("INSERT INTO message_attachment_join VALUES (4, 1)")
    let row = try #require(try watch().rows?.first)
    #expect(row.members == [MadeUpStore.person])
    #expect(row.files?.map(\.name) == ["HIDDEN.txt"])
    try made.db.run("UPDATE \(change)")
    let other = try #require(try watch().rows?.first)
    #expect(other.members == [])
    #expect(other.files?.isEmpty == true)
  }

  @Test(arguments: ["no text", "text and file", "no members", "another guid", "another style"])
  func aSendThatDoesNotFitIsRefused(fault: String) throws {
    var message: [String: Any] = [
      "epoch": "epoch-1", "style": 45, "members": [MadeUpStore.person], "newest": 6,
      "text": "made up", "guid": "fresh",
    ]
    switch fault {
    case "no text": message["text"] = nil
    case "text and file": message["file"] = "/made-up.txt"
    case "no members":
      message["members"] = [String]()
      try made.db.run("DELETE FROM chat_handle_join WHERE chat_id = 3")
    case "another guid": message["guid"] = "other"
    default: message["style"] = 43
    }
    var request = try Line.request("send", path: made.path)
    request["chat"] = 3
    request["message"] = message
    var scripts = 0
    let answer = try Line.ask(request) { _, _ in
      scripts += 1
      return #"{"submitted":true}"#
    }
    #expect(answer.refused == (fault.hasPrefix("another") ? "binding" : "message"))
    #expect(scripts == 0)
  }

  @Test(arguments: ["error = 22", "service = 'SMS'"])
  func aSendOfOursThatFailedLaterComesBack(change: String) throws {
    try made.db.run("UPDATE message SET is_from_me = 1 WHERE ROWID = 4")
    #expect(try watch { $0["after"] = 6 }.rows?.isEmpty == true)
    try made.db.run("UPDATE message SET \(change) WHERE ROWID = 4")
    #expect(try watch { $0["after"] = 6 }.rows?.map(\.id) == [4])
  }

  @Test(arguments: ["chats", "stats", "rpc", "read", "typing", "launch", ""])
  func thereIsNoOtherOperation(name: String) throws {
    #expect(try Line.ask(Line.request(name, path: made.path)).refused == "request")
  }

  @Test func aSendTheScriptDidNotConfirmIsARefusal() throws {
    var request = try Line.request("send", path: made.path)
    request["chat"] = 3
    request["message"] =
      [
        "epoch": "epoch-1", "style": 45, "members": [MadeUpStore.person], "newest": 6,
        "text": "made up", "guid": "fresh",
      ] as [String: Any]
    #expect(try Line.ask(request, runner: { _, _ in #"{"running":false}"# }).submitted == nil)
    #expect(try Line.ask(request, runner: { _, _ in #"{"submitted":true}"# }).submitted == true)
  }
}
