import Foundation

@testable import IMsgCore

/// How the patched source is asked.
enum Line {
  struct Handed { let script, input: String }
  static let account = LineAccount(
    id: MadeUpStore.pinned, login: MadeUpStore.login, line: MadeUpStore.line)

  static func open(_ path: String) throws -> MessageStore {
    try MessageStore(
      path: path,
      floor: StoreFloor(
        row: 3, chat: 2, date: MadeUpStore.floorDate, refused: [], rises: false))
  }

  static let chats: [String: Int64] = [
    "old-direct": 1, "old-group": 2, "fresh": 3, "other-account": 4,
  ]

  static func target(_ store: MessageStore, _ guid: String) throws -> String? {
    do {
      return try store.target(chat: chats[guid] ?? 0, account: account).guid
    } catch is LineRefusal {
      return nil
    }
  }

  static func request(_ op: String, path: String?, floor: Bool = true) throws -> [String: Any] {
    var request: [String: Any] = [
      "op": op, "after": 3,
      "account": ["id": account.id, "login": account.login, "line": account.line],
    ]
    request["store"] = path
    if let path { request["generation"] = try ask(["op": "inspect", "store": path]).generation }
    if floor {
      request["floor"] = [
        "row": 3, "chat": 2, "date": String(MadeUpStore.floorDate), "refused": [Int](),
      ]
    }
    return request
  }

  struct Answer: Decodable {
    struct Row: Decodable {
      struct File: Decodable { let name: String }
      let id: Int64
      let withheld, mutation: Bool
      let text, event, target: String?
      let members: [String]?
      let files: [File]?
    }
    let refused, runner, generation: String?
    let submitted, store: Bool?
    let early, first, newest, newestChat: Int64?
    let rows: [Row]?
  }

  static func ask(
    _ request: [String: Any], runner: @escaping (String, [String]) throws -> String = live
  ) throws -> Answer {
    let output = LineProgram(sender: LineSender(runner: runner))
      .answer(try JSONSerialization.data(withJSONObject: request))
    return try JSONDecoder().decode(Answer.self, from: output)
  }

  static func live(script: String, arguments: [String]) -> String {
    #"{"running":true,"scripting":true,"epoch":"epoch-1","accountID":"pinned-native"}"#
  }

  static func read(path: String?, floor: Bool) throws -> String {
    let answer = try ask(request("watch", path: path, floor: floor))
    return answer.refused.map { "refused " + $0 } ?? "read \(answer.rows?.count ?? 0) rows"
  }

  static func send(
    _ made: MadeUpStore, to guid: String?, recipient: String = MadeUpStore.person,
    lookupFails: Bool = false
  ) throws -> [Handed] {
    var handed: [Handed] = []
    var asked = try request("send", path: made.path)
    asked["chat"] = guid.flatMap { chats[$0] }
    var message: [String: Any] = [
      "epoch": "epoch-1", "style": guid == "old-group" ? 43 : 45, "members": [MadeUpStore.person],
      "newest": 6, "text": "made up",
    ]
    message["guid"] = guid
    asked["message"] = message
    let answer = try ask(asked) { script, arguments in
      handed.append(Handed(script: script, input: arguments[0]))
      if lookupFails { throw LineRefusal(reason: "script") }
      return #"{"submitted":true}"#
    }
    if answer.submitted == true, handed.count != 1 { throw LineRefusal(reason: "test") }
    return handed
  }
}
