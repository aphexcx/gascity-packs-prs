import Foundation

@testable import IMsgCore

/// How the unpatched source is asked. Where it has no such check, it is asked in its nearest way.
enum Line {
  struct Handed { let script, input: String }

  static func open(_ path: String) throws -> MessageStore { try MessageStore(path: path) }

  static func target(_ store: MessageStore, _ guid: String) throws -> String? {
    try store.chatInfo(matchingExactGUID: guid)?.guid
  }

  /// The default path is named here and never opened.
  static func read(path: String?, floor: Bool) throws -> String {
    guard let path else { return "would open \(MessageStore.defaultPath)" }
    let rows = try open(path).messagesAfter(afterRowID: 0, chatID: nil, limit: 100)
    return "read \(rows.count) rows"
  }

  static func send(
    _ made: MadeUpStore, to guid: String?, recipient: String = MadeUpStore.person,
    lookupFails: Bool = false
  ) throws -> [Handed] {
    var handed: [Handed] = []
    let sender = MessageSender(runner: { script, arguments in
      handed.append(Handed(script: script, input: arguments.joined(separator: "\n")))
      if lookupFails, handed.count == 1 {
        throw DeliveryFailure(
          disposition: .notStarted, transport: .appleScript, operation: "send", detail: "lookup")
      }
    })
    try? sender.send(
      MessageSendOptions(recipient: recipient, text: "made up", chatGUID: guid ?? ""))
    return handed
  }
}
