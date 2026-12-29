import Foundation
import SQLite

/// A made-up store on disk. Row floor 3, chat floor 2, date floor `floorDate`.
/// Every body that must stay unseen starts with "HIDDEN".
struct MadeUpStore {
  static let floorDate: Int64 = 1_300_000_000_000_000_000
  static let person = "person@example.invalid"
  static let old = "old-native", pinned = "pinned-native", login = "login@example.invalid"
  static let line = "line@example.invalid"
  let path: String
  let db: Connection

  /// Without a seed it is the store of an account that has never held a chat or a message.
  init(seeded: Bool = true) throws {
    let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
    try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
    path = folder.appendingPathComponent("made-up.sqlite").path
    db = try Connection(path)
    // Messages keeps its store in this mode, where a reader never holds up the writer.
    _ = try db.scalar("PRAGMA journal_mode=WAL")
    try db.execute(
      """
      CREATE TABLE message (ROWID INTEGER PRIMARY KEY AUTOINCREMENT, guid TEXT UNIQUE, text TEXT,
        attributedBody BLOB, handle_id INTEGER DEFAULT 1, service TEXT DEFAULT 'iMessage',
        account TEXT, destination_caller_id TEXT, date INTEGER, is_from_me INTEGER DEFAULT 0,
        error INTEGER DEFAULT 0, is_sent INTEGER DEFAULT 1, is_delivered INTEGER DEFAULT 1,
        date_edited INTEGER DEFAULT 0, date_retracted INTEGER DEFAULT 0, message_summary_info BLOB,
        associated_message_guid TEXT, associated_message_type INTEGER DEFAULT 0,
        associated_message_emoji TEXT, thread_originator_guid TEXT,
        is_audio_message INTEGER DEFAULT 0);
      CREATE TABLE chat (ROWID INTEGER PRIMARY KEY AUTOINCREMENT, guid TEXT, style INTEGER,
        chat_identifier TEXT, service_name TEXT DEFAULT 'iMessage', display_name TEXT,
        account_id TEXT, account_login TEXT, last_addressed_handle TEXT);
      CREATE TABLE handle (ROWID INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT);
      CREATE TABLE chat_handle_join (chat_id INTEGER, handle_id INTEGER);
      CREATE TABLE chat_message_join (chat_id INTEGER, message_id INTEGER);
      CREATE TABLE attachment (ROWID INTEGER PRIMARY KEY AUTOINCREMENT, filename TEXT,
        transfer_name TEXT, uti TEXT, mime_type TEXT, total_bytes INTEGER, is_sticker INTEGER,
        user_info BLOB);
      CREATE TABLE message_attachment_join (message_id INTEGER, attachment_id INTEGER);
      """)
    try db.run("INSERT INTO handle (id) VALUES (?)", Self.person)
    guard seeded else { return }
    try chat("old-direct", account: Self.old, login: "old-login")  // 1
    try chat("old-group", account: Self.pinned, style: 43)  // 2
    try chat("fresh", account: Self.pinned)  // 3
    try chat("other-account", account: Self.old, login: "old-login")  // 4
    let past = Self.floorDate - 1
    try message("below-row", "HIDDEN below the row floor", chat: 1, date: Self.floorDate, edited: 7)
    try message("parent", "HIDDEN parent", chat: 2, date: past)
    try message("below-reaction", "HIDDEN liked", chat: 2, date: past, reaction: 2001)
    try message("first", "first", chat: 3, date: Self.floorDate)
    try message("reply", "reply", chat: 3, date: Self.floorDate, thread: "parent")
    try message("in-old-chat", "HIDDEN new row in an old chat", chat: 1, date: Self.floorDate, edited: 7)
    for row in [1, 6] {
      try db.run(
        "INSERT INTO attachment (filename, transfer_name, uti, mime_type, total_bytes, is_sticker)"
          + " VALUES ('HIDDEN.txt', 'HIDDEN.txt', 'public.text', 'text/plain', 1, 0)")
      try db.run("INSERT INTO message_attachment_join VALUES (?, ?)", row, db.lastInsertRowid)
    }
  }

  func chat(
    _ guid: String, account: String, login: String = MadeUpStore.login, style: Int64 = 45
  ) throws {
    try db.run(
      "INSERT INTO chat (guid, style, chat_identifier, account_id, account_login,"
        + " last_addressed_handle) VALUES (?, ?, ?, ?, ?, ?)",
      guid, style, Self.person, account, login, Self.line)
    try db.run("INSERT INTO chat_handle_join VALUES (?, 1)", db.lastInsertRowid)
  }

  func message(
    _ guid: String, _ text: String?, chat: Int64?, date: Int64, edited: Int64 = 0,
    reaction: Int64 = 0, thread: String? = nil, body: Blob? = nil, summary: Blob? = nil
  ) throws {
    try db.run(
      "INSERT INTO message (guid, text, account, destination_caller_id, date, date_edited,"
        + " associated_message_type, thread_originator_guid, attributedBody, message_summary_info)"
        + " VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)",
      guid, text, Self.login, Self.line, date, edited, reaction, thread, body, summary)
    guard let chat else { return }
    try db.run("INSERT INTO chat_message_join VALUES (?, ?)", chat, db.lastInsertRowid)
  }
}
