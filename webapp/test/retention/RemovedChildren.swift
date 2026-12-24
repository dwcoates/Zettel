// RemovedChildren.swift -- which emptied-out children the installed WebKit
// keeps (removed-children.mjs, which compiles and runs this and says why).
//
//   RemovedChildren PAGE.js COUNT WAY...
//
// Each way runs twice, each time in a web view and web content process of its
// own: as the engine does it, and with src/removed-children.ts installed. One
// JSON line per run gives the `<p>` elements still in the process's heap after
// three full collections, of COUNT dropped.
import AppKit
import WebKit

/// Answers when a web view's page has loaded, or its load failed.
@MainActor final class Loaded: NSObject, WKNavigationDelegate {
  private var waiting: CheckedContinuation<Void, Error>?
  func load(_ view: WKWebView, _ html: String) async throws {
    view.navigationDelegate = self
    try await withCheckedThrowingContinuation { continuation in
      waiting = continuation
      view.loadHTMLString(html, baseURL: nil)
    }
  }
  func webView(_ view: WKWebView, didFinish navigation: WKNavigation!) { finish(.success(())) }
  func webView(_ view: WKWebView, didFail navigation: WKNavigation!, withError error: Error) { finish(.failure(error)) }
  func webViewWebContentProcessDidTerminate(_ view: WKWebView) { finish(.failure(CocoaError(.featureUnsupported))) }
  private func finish(_ result: Result<Void, Error>) { waiting?.resume(with: result); waiting = nil }
}

struct Failure: Error, CustomStringConvertible { let description: String }

/// How many `<p>` elements PID's heap holds, read off the process as a
/// weak reference in the page cannot: the engine keeps the node, not its
/// JavaScript wrapper.
func paragraphs(in pid: Int32) throws -> Int {
  let heap = Process()
  heap.executableURL = URL(fileURLWithPath: "/usr/bin/heap")
  heap.arguments = ["-s", String(pid)]
  let out = Pipe()
  heap.standardOutput = out
  heap.standardError = FileHandle.nullDevice
  try heap.run()
  let text = String(decoding: out.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
  heap.waitUntilExit()
  guard heap.terminationStatus == 0 else { throw Failure(description: "heap exited \(heap.terminationStatus) for \(pid)") }
  // Each line is a class's count, bytes, average and name.
  for line in text.split(separator: "\n") where line.contains("WebCore::HTMLParagraphElement ") {
    if let found = line.split(separator: " ").first.flatMap({ Int($0) }) { return found }
    throw Failure(description: "heap's line gives no count: \(line)")
  }
  // The page holds some of its own (removed-children-page.ts), so none is a
  // report this program can no longer read, never an empty heap.
  throw Failure(description: "heap names no WebCore::HTMLParagraphElement in \(pid)")
}

@MainActor func measure(_ window: NSWindow, _ script: String, _ way: String, released: Bool, count: Int) async throws {
  let view = WKWebView(frame: window.contentView!.bounds)
  window.contentView!.addSubview(view)
  // Held here: a web view holds its delegate weakly.
  let loaded = Loaded()
  try await loaded.load(view, "<body><script>\(script)</script></body>")
  _ = try await view.callAsyncJavaScript(
    "await removedChildren.run(way, released, count)",
    arguments: ["way": way, "released": released, "count": count], contentWorld: .page)
  let pool = view.configuration.value(forKey: "processPool") as! NSObject
  // WebKit answers nothing when a collection ends. MEASURED 2026-12-24: each
  // took under 0.1s on this page, and the counts were the same from 0.3s on.
  for _ in 0..<3 {
    pool.perform(NSSelectorFromString("_garbageCollectJavaScriptObjectsForTesting"))
    try await Task.sleep(nanoseconds: 300_000_000)
  }
  let pid = view.value(forKey: "_webProcessIdentifier") as! Int32
  let held = try await view.callAsyncJavaScript("return removedChildren.HELD", contentWorld: .page) as! Int
  let kept = try await Task.detached { try paragraphs(in: pid) }.value - held
  guard kept >= 0 else { throw Failure(description: "heap counts fewer elements than the \(held) the page holds") }
  print("{\"way\":\"\(way)\",\"released\":\(released),\"kept\":\(kept)}")
}

let args = CommandLine.arguments
let script = try! String(contentsOfFile: args[1], encoding: .utf8)
let count = Int(args[2])!
let app = NSApplication.shared
// An accessory never takes the focus, whatever window it opens.
app.setActivationPolicy(.accessory)
setvbuf(stdout, nil, _IOLBF, 0)
Task { @MainActor in
  let window = NSWindow(contentRect: NSRect(x: 40, y: 40, width: 300, height: 200), styleMask: [.titled], backing: .buffered, defer: false)
  window.orderBack(nil)
  do {
    try await withThrowingTaskGroup(of: Void.self) { group in
      for way in args.dropFirst(3) {
        for released in [false, true] {
          group.addTask { @MainActor in try await measure(window, script, way, released: released, count: count) }
        }
      }
      try await group.waitForAll()
    }
    exit(0)
  } catch {
    FileHandle.standardError.write(Data("RemovedChildren: \(error)\n".utf8))
    exit(1)
  }
}
app.run()
