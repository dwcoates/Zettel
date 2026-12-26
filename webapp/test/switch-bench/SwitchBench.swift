// SwitchBench -- the standalone WKWebView program that switches between
// workspace pages exactly as Emacs does, so a switch is measured without the
// owner's editor.
//
// EVERY PAGE IS A WEB VIEW OF ITS OWN, as in Emacs (zettel-emacs
// src/nsxwidget.m, lisp/webhost.el): made hidden by standing at (10000, 10000)
// in the window's view hierarchy, told over `window.zettelPage` whether it is
// shown, and shown by moving to the origin. A FIRST switch makes the view and
// loads its page as shown; a REPEATED one tells the page it leaves and the
// page it shows, then moves both. The pages record their own edges
// (`page.shown-frame`, `feed.page-painted`, `page.boot-timing`), which the
// caller reads off the scripted daemon; this program prints the instant of
// each switch it makes.
//
// Its window is ordered front without activating, so its pages paint and the
// keyboard focus stays where it was.
//
// Usage: SwitchBench <plan.json> (run.mjs writes it).

import AppKit
import Foundation
import WebKit

struct Page: Decodable { let id: String; let url: String }

struct Plan: Decodable {
  let pages: [Page]
  /// Repeated switches over every page, after each page's first switch.
  let rounds: Int
  /// Seconds a page stays shown before the next switch.
  let dwellSeconds: Double
  /// The bound on one page's load to its drawn message.
  let drawnBoundSeconds: Double
  /// Where `sample` writes the first page's process while the repeated
  /// switches run, or empty for no sample.
  let sampleRepeats: String
  /// Where `sample` writes the first page's process from its hello on, or empty.
  let sampleFirst: String
}

func fail(_ message: String) -> Never {
  FileHandle.standardError.write("SwitchBench: \(message)\n".data(using: .utf8)!)
  exit(1)
}

func json(_ object: [String: Any]) -> String {
  String(data: try! JSONSerialization.data(withJSONObject: object, options: [.sortedKeys]), encoding: .utf8)!
}

func nowMs() -> Double { Date().timeIntervalSince1970 * 1000 }

/// A flipped view, as Emacs's are, so an origin is a top left corner.
final class Flipped: NSView { override var isFlipped: Bool { true } }

@MainActor
final class PageView: NSObject, WKScriptMessageHandler {
  let page: Page
  let web: WKWebView
  let holder: Flipped
  var shown = false
  var switchStarted: Double?
  var drawn = false
  var hello = false

  init(page: Page, size: NSSize, parent: NSView) {
    self.page = page
    let config = WKWebViewConfiguration()
    web = WKWebView(frame: NSRect(origin: .zero, size: size), configuration: config)
    holder = Flipped(frame: NSRect(origin: NSPoint(x: 10000, y: 10000), size: size))
    super.init()
    web.configuration.userContentController.add(self, name: "zettel")
    holder.addSubview(web)
    parent.addSubview(holder)
    web.load(URLRequest(url: URL(string: page.url)!))
  }

  func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage) {
    guard let raw = message.body as? String,
          let told = try? JSONSerialization.jsonObject(with: raw.data(using: .utf8)!) as? [String: Any],
          let kind = told["kind"] as? String else { return }
    if kind == "hello" {
      hello = true
      tellPresence()
    } else if kind == "drawn" {
      drawn = true
    }
  }

  func tellPresence() {
    var message: [String: Any] = ["channel": "zettel-workspace-host", "kind": "presence", "shown": shown]
    if shown, let started = switchStarted { message["switchStartedAtMs"] = started }
    switchStarted = nil
    web.evaluateJavaScript("window.zettelPage.post(\(json(message)))") { _, error in
      if let error { fail("telling \(self.page.id) its presence threw: \(error)") }
    }
  }

  func set(shown now: Bool, since: Double?) {
    shown = now
    switchStarted = since
    if hello { tellPresence() }
    holder.setFrameOrigin(now ? .zero : NSPoint(x: 10000, y: 10000))
  }

  func processId() -> Int32 {
    guard let pid = web.value(forKey: "_webProcessIdentifier") as? Int32, pid > 0 else {
      fail("the view of \(page.id) names no web content process")
    }
    return pid
  }
}

@MainActor
final class Driver {
  let plan: Plan
  let window: NSWindow
  let root = Flipped(frame: NSRect(x: 0, y: 0, width: 1100, height: 900))
  var views: [PageView] = []
  var current: PageView?

  init(plan: Plan) {
    self.plan = plan
    window = NSWindow(contentRect: NSRect(x: 40, y: 40, width: 1100, height: 900),
                      styleMask: [.titled], backing: .buffered, defer: false)
    window.title = "Zettel switch bench"
    window.contentView = root
    window.orderFrontRegardless()
  }

  /// Sample PID for SECONDS into FILE, at a millisecond apart.
  func sample(_ pid: Int32, seconds: Int, file: String) {
    let task = Process()
    task.executableURL = URL(fileURLWithPath: "/usr/bin/sample")
    task.arguments = [String(pid), String(seconds), "1", "-file", file]
    task.standardOutput = FileHandle.nullDevice
    task.standardError = FileHandle.nullDevice
    do { try task.run() } catch { fail("sample did not start: \(error)") }
  }

  func pause(_ seconds: Double) async { try? await Task.sleep(nanoseconds: UInt64(seconds * 1e9)) }

  func show(_ view: PageView, kind: String, started: Double) {
    print(json(["switch": kind, "id": view.page.id, "at_ms": started]))
    current?.set(shown: false, since: nil)
    view.set(shown: true, since: started)
    current = view
  }

  func run() async {
    for page in plan.pages {
      let started = nowMs()
      let view = PageView(page: page, size: root.frame.size, parent: root)
      views.append(view)
      show(view, kind: "first", started: started)
      let deadline = Date().addingTimeInterval(plan.drawnBoundSeconds)
      var sampled = plan.sampleFirst.isEmpty || views.count > 1
      while !view.drawn {
        if !sampled && view.hello {
          sampled = true
          sample(view.processId(), seconds: 4, file: plan.sampleFirst)
        }
        if Date() > deadline { fail("page \(page.id) did not draw within \(plan.drawnBoundSeconds)s") }
        await pause(0.02)
      }
      await pause(plan.dwellSeconds)
    }
    if !plan.sampleRepeats.isEmpty {
      let seconds = Int((Double(plan.rounds * views.count) * plan.dwellSeconds).rounded(.up))
      sample(views[0].processId(), seconds: max(1, seconds), file: plan.sampleRepeats)
      await pause(1)
    }
    for _ in 0..<plan.rounds {
      for view in views where view !== current {
        show(view, kind: "repeat", started: nowMs())
        await pause(plan.dwellSeconds)
      }
    }
    // The pages' last records reach the daemon in their next batch.
    await pause(1.5)
    exit(0)
  }
}

setvbuf(stdout, nil, _IOLBF, 0)
guard CommandLine.arguments.count == 2 else { fail("usage: SwitchBench <plan.json>") }
guard let planData = FileManager.default.contents(atPath: CommandLine.arguments[1]) else {
  fail("no plan at \(CommandLine.arguments[1])")
}
let plan: Plan
do { plan = try JSONDecoder().decode(Plan.self, from: planData) } catch { fail("the plan does not parse: \(error)") }

let app = NSApplication.shared
app.setActivationPolicy(.accessory)
let driver = MainActor.assumeIsolated { Driver(plan: plan) }
Task { @MainActor in await driver.run() }
app.run()
