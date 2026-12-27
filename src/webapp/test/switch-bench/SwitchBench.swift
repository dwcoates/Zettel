// SwitchBench -- the standalone WKWebView program that switches between
// workspace pages exactly as Emacs does, so a switch is measured without the
// owner's editor.
//
// EVERY PAGE IS A WEB VIEW OF ITS OWN, as in Emacs (zettel-emacs
// src/nsxwidget.m, src/emacs/lisp/webhost.el): made hidden by standing at (10000, 10000)
// in the window's view hierarchy, told over `window.zettelPage` whether it is
// shown, and shown by moving to the origin. A FIRST switch makes the view and
// loads its page as shown; a REPEATED one tells the page it leaves and the
// page it shows, then moves both. The pages record their own edges
// (`page.shown-frame`, `feed.page-painted`, `page.boot-timing`), which the
// caller reads off the scripted daemon; this program prints the instant of
// each switch it makes.
//
// A FIRST SWITCH MAY TAKE A SPARE (docs/optimization/SPARE-PAGE.md): a view
// already loaded for no page, its bundle run and its boot held (src/host/spare.ts),
// which the switch hands the page's address. The plan says which case runs.
// "ready": every first switch finds the spare standing, and what the spare
// costs while it stands idle is printed once. "starting": every first switch
// comes just as the next spare is made, once the page before it has settled, so
// it loads its own page beside the spare that is starting. A second switch made
// before the first page has drawn finds no spare being made at all, and is not
// measured here.
//
// A PAGE IS LOADED AND THROWN AWAY FIRST, in every case, so that no measured
// switch pays for the program's first web view.
//
// ITS WINDOW IS NEVER COVERED, AND COVERS NOTHING. WebKit gives a covered
// window no frame, so every switch made under one is lost: a window merely
// ordered front lost whole runs to a user who went on working (2026-12-26). So
// it floats over every space with one corner on the screen, which is enough to
// be painted whole, and it is never activated, so the keyboard stays where it
// was. On a locked or sleeping screen no page is
// ever given a frame, so it refuses to start on one.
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
  let spare: SpareCase
  /// Where spare N loads, `{n}` standing for N, or empty in the "none" case.
  let spareUrl: String
  /// How long the idle spare is watched for the processor time it takes.
  let spareIdleSeconds: Double
}

enum SpareCase: String, Decodable { case none, ready, starting }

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
  private(set) var id: String
  let web: WKWebView
  let holder: Flipped
  var shown = false
  var switchStarted: Double?
  var drawn = false
  var hello = false
  /// A spare's boot is held, waiting for its page.
  var spareReady = false

  init(id: String, url: String, size: NSSize, parent: NSView) {
    self.id = id
    let config = WKWebViewConfiguration()
    web = WKWebView(frame: NSRect(origin: .zero, size: size), configuration: config)
    holder = Flipped(frame: NSRect(origin: NSPoint(x: 10000, y: 10000), size: size))
    super.init()
    web.configuration.userContentController.add(self, name: "zettel")
    holder.addSubview(web)
    parent.addSubview(holder)
    web.load(URLRequest(url: URL(string: url)!))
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
    } else if kind == "spareReady" {
      spareReady = true
    } else if kind == "spareLost" {
      fail("\(id) was lost: \(told["cause"] ?? "it said no cause")")
    }
  }

  /// Hand this spare PAGE: it takes the page's address and boots as it.
  func assign(_ page: Page) {
    guard spareReady else { fail("\(id) was handed \(page.id) before it was ready") }
    spareReady = false
    id = page.id
    let query = URLComponents(string: page.url)!.percentEncodedQuery!
    let message = ["channel": "zettel-workspace-host", "kind": "assign", "query": "?" + query]
    web.evaluateJavaScript("window.zettelPage.post(\(json(message)))") { _, error in
      if let error { fail("assigning \(page.id) threw: \(error)") }
    }
  }

  /// End this view, as Emacs does when it kills a page's buffer.
  func end() {
    web.configuration.userContentController.removeScriptMessageHandler(forName: "zettel")
    holder.removeFromSuperview()
  }

  func tellPresence() {
    var message: [String: Any] = ["channel": "zettel-workspace-host", "kind": "presence", "shown": shown]
    if shown, let started = switchStarted { message["switchStartedAtMs"] = started }
    // As Emacs tells the few pages left last (src/emacs/lisp/webhost.el), which a tour's all are.
    if !shown { message["keepsLayers"] = true }
    switchStarted = nil
    web.evaluateJavaScript("window.zettelPage.post(\(json(message)))") { _, error in
      if let error { fail("telling \(self.id) its presence threw: \(error)") }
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
      fail("the view of \(id) names no web content process")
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
  var sparesMade = 0

  init(plan: Plan) {
    self.plan = plan
    guard let screen = NSScreen.main?.frame else { fail("there is no screen to paint on") }
    // Its top left corner stands in the screen's bottom right one.
    let corner = CGFloat(40)
    // Borderless, since macOS moves a titled window back onto the screen.
    window = NSWindow(contentRect: NSRect(x: screen.maxX - corner, y: screen.minY + corner - 900, width: 1100, height: 900),
                      styleMask: [.borderless], backing: .buffered, defer: false)
    window.level = .floating
    window.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary]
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
    print(json(["switch": kind, "id": view.id, "at_ms": started]))
    current?.set(shown: false, since: nil)
    view.set(shown: true, since: started)
    current = view
  }

  func makeSpare() -> PageView {
    sparesMade += 1
    let url = plan.spareUrl.replacingOccurrences(of: "{n}", with: String(sparesMade))
    return PageView(id: "spare \(sparesMade)", url: url, size: root.frame.size, parent: root)
  }

  /// Wait until SPARE's boot is held, within the bound a whole page draws in.
  func stand(_ spare: PageView) async {
    let deadline = Date().addingTimeInterval(plan.drawnBoundSeconds)
    while !spare.spareReady {
      if Date() > deadline { fail("\(spare.id) was not ready within \(plan.drawnBoundSeconds)s") }
      await pause(0.02)
    }
  }

  /// The processor time PID has taken, in ms, and its memory as the kernel charges it.
  func usage(_ pid: Int32) -> (cpuMs: Double, footprintBytes: UInt64) {
    var info = rusage_info_v4()
    let read = withUnsafeMutablePointer(to: &info) {
      $0.withMemoryRebound(to: rusage_info_t?.self, capacity: 1) { proc_pid_rusage(pid, RUSAGE_INFO_V4, $0) }
    }
    if read != 0 { fail("the usage of process \(pid) did not read: errno \(errno)") }
    var timebase = mach_timebase_info_data_t()
    mach_timebase_info(&timebase)
    let ticks = Double(info.ri_user_time + info.ri_system_time)
    return (ticks * Double(timebase.numer) / Double(timebase.denom) / 1e6, info.ri_phys_footprint)
  }

  /// Print what SPARE costs while it stands idle.
  func watchIdle(_ spare: PageView) async {
    // Its load's own work ends first.
    await pause(plan.dwellSeconds)
    let pid = spare.processId()
    let before = usage(pid)
    let from = nowMs()
    await pause(plan.spareIdleSeconds)
    let after = usage(pid)
    print(json(["spare": "idle", "footprint_bytes": after.footprintBytes,
                "cpu_ms": after.cpuMs - before.cpuMs, "watched_ms": nowMs() - from]))
  }

  /// Wait until VIEW's page says it drew, within the bound; EACH runs between looks.
  func draw(_ view: PageView, each: () -> Void = {}) async {
    let deadline = Date().addingTimeInterval(plan.drawnBoundSeconds)
    while !view.drawn {
      each()
      if Date() > deadline { fail("page \(view.id) did not draw within \(plan.drawnBoundSeconds)s") }
      await pause(0.02)
    }
  }

  /// End VIEW, and let its teardown finish before anything is timed.
  func discard(_ view: PageView) async {
    view.end()
    await pause(plan.dwellSeconds)
  }

  /// Show a page and throw it away, unmeasured.
  func warmUp() async {
    let view = PageView(id: "warm-up", url: plan.pages[0].url, size: root.frame.size, parent: root)
    view.set(shown: true, since: nil)
    await draw(view)
    await pause(plan.dwellSeconds)
    await discard(view)
  }

  func run() async {
    await warmUp()
    var spare: PageView?
    if plan.spare == .ready {
      spare = makeSpare()
      await stand(spare!)
      await watchIdle(spare!)
    }
    for page in plan.pages {
      if plan.spare == .starting { spare = makeSpare() }
      let started = nowMs()
      let view: PageView
      if plan.spare == .ready {
        view = spare!
        view.assign(page)
      } else {
        view = PageView(id: page.id, url: page.url, size: root.frame.size, parent: root)
      }
      views.append(view)
      show(view, kind: "first", started: started)
      var sampled = plan.sampleFirst.isEmpty || views.count > 1
      await draw(view) {
        if !sampled && view.hello {
          sampled = true
          sample(view.processId(), seconds: 4, file: plan.sampleFirst)
        }
      }
      await pause(plan.dwellSeconds)
      switch plan.spare {
      case .none: break
      case .ready:
        // The next spare is made once the switch has settled.
        spare = makeSpare()
        await stand(spare!)
        await pause(plan.dwellSeconds)
      case .starting:
        await discard(spare!)
        spare = nil
      }
    }
    spare?.end()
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

/// Why no page would be painted on this screen now, or nil when one would be.
func unpaintedScreen() -> String? {
  let session = CGSessionCopyCurrentDictionary() as? [String: Any]
  if session?["CGSSessionScreenIsLocked"] as? Bool == true { return "locked" }
  if CGDisplayIsAsleep(CGMainDisplayID()) != 0 { return "asleep" }
  return nil
}

if let why = unpaintedScreen() { fail("the screen is \(why), so no page would paint") }

let app = NSApplication.shared
app.setActivationPolicy(.accessory)
let driver = MainActor.assumeIsolated { Driver(plan: plan) }
Task { @MainActor in await driver.run() }
app.run()
