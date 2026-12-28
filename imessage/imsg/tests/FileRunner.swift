import Foundation

/// The test build has this file in place of the system's script runner, so it holds no way to
/// start a script. Whatever would have been run is written to a file for the test to read.
enum AppleScriptSendTransport {
  static let name = "file"

  static func run(source: String, arguments: [String]) throws -> String {
    guard let folder = ProcessInfo.processInfo.environment["LINE_TEST_FOLDER"] else {
      throw LineRefusal(reason: "no test folder")
    }
    let at = URL(fileURLWithPath: folder)
    let handed = try JSONEncoder().encode(["source": source, "input": arguments[0]])
    try handed.write(to: at.appendingPathComponent("handed.json"))
    return try String(contentsOf: at.appendingPathComponent("answer.json"), encoding: .utf8)
  }
}
