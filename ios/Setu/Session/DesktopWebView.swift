import Foundation
import UIKit
import WebKit

/// A remote desktop, drawn by the web client's own viewer (web/js/desktop.mjs)
/// in the page shared with the Android app (mobile/desktop), so browsers and
/// apps speak one desktop protocol. The connection stays native, in the Go
/// core; the page only draws and takes input, through `setuBridge`.
///
/// The page is sealed: it loads only the app bundle's files, over a private
/// URL scheme; it cannot navigate anywhere; and its only way out is the
/// message handler, whose input the core accepts only as desktop messages.
@MainActor
final class DesktopWebView: NSObject, WKScriptMessageHandler, WKNavigationDelegate {
    static let scheme = "setu-app"
    private static let page = URL(string: "\(scheme)://app/desktop/index.html")!

    let webView: WKWebView
    private weak var controller: SessionController?
    private var pageReady = false
    private var attached = false

    init(controller: SessionController) {
        self.controller = controller
        let config = WKWebViewConfiguration()
        config.setURLSchemeHandler(BundleSchemeHandler(), forURLScheme: Self.scheme)
        config.websiteDataStore = .nonPersistent()
        config.allowsInlineMediaPlayback = true
        config.mediaTypesRequiringUserActionForPlayback = []
        let bridge = """
        window.setuBridge = { postMessage: (s) => window.webkit.messageHandlers.setu.postMessage(String(s)), onmessage: null };
        """
        config.userContentController.addUserScript(WKUserScript(source: bridge, injectionTime: .atDocumentStart, forMainFrameOnly: true))
        webView = WKWebView(frame: .zero, configuration: config)
        webView.isOpaque = false
        webView.backgroundColor = UIColor(red: 0x0b / 255, green: 0x0e / 255, blue: 0x14 / 255, alpha: 1)
        webView.scrollView.contentInsetAdjustmentBehavior = .never
        super.init()
        // A weak proxy: the content controller retains its handlers.
        config.userContentController.add(WeakHandler(self), name: "setu")
        webView.navigationDelegate = self
        webView.load(URLRequest(url: Self.page))
    }

    /// The view is on screen: start (or restart) the viewer; the host then
    /// repaints the whole screen.
    func show() {
        attached = true
        start()
    }

    /// The view is gone: frames stop being drawn and acknowledged, so the
    /// host pauses until the next `show`.
    func hide() { attached = false }

    var isShowing: Bool { attached && pageReady }

    private func start() {
        guard attached, pageReady, let c = controller, let r = c.ready else { return }
        send(["t": "start", "control": !r.viewOnly, "os": r.hostOS, "audio": r.audio])
        c.desktopAttached()
    }

    func control(_ json: String) { send(["t": "ctl", "m": json]) }
    func screen(_ data: Data) { send(["t": "scr", "d": data.base64EncodedString()]) }
    func sound(_ data: Data) { send(["t": "snd", "d": data.base64EncodedString()]) }
    func notice(_ msg: String) { send(["t": "notice", "msg": msg]) }
    func reconnected() { send(["t": "reconnected"]) }

    private func send(_ message: [String: Any]) {
        guard pageReady,
              let json = try? JSONSerialization.data(withJSONObject: message),
              let text = String(data: json, encoding: .utf8) else { return }
        // The message is passed as an argument, never spliced into script text.
        webView.callAsyncJavaScript("window.setuBridge.onmessage({ data: m })", arguments: ["m": text],
                                    in: nil, in: .page, completionHandler: nil)
    }

    // MARK: WKScriptMessageHandler

    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        guard message.frameInfo.isMainFrame,
              let text = message.body as? String,
              let data = text.data(using: .utf8),
              let m = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return }
        switch m["t"] as? String {
        case "ready":
            pageReady = true
            start()
        case "ctl":
            if let json = m["m"] as? String { controller?.sendControl(json) }
        default:
            break
        }
    }

    // MARK: WKNavigationDelegate

    func webView(_ webView: WKWebView, decidePolicyFor navigationAction: WKNavigationAction) async -> WKNavigationActionPolicy {
        // Only the bundled page; never anywhere else.
        navigationAction.request.url?.scheme == Self.scheme ? .allow : .cancel
    }
}

/// Forwards script messages without the content controller retaining the view.
private final class WeakHandler: NSObject, WKScriptMessageHandler {
    weak var target: WKScriptMessageHandler?
    init(_ target: WKScriptMessageHandler) { self.target = target }

    func userContentController(_ userContentController: WKUserContentController, didReceive message: WKScriptMessage) {
        target?.userContentController(userContentController, didReceive: message)
    }
}

/// Serves the desktop page and the web viewer from the app bundle
/// (setu-app://app/<path> is <bundle>/<path>), and nothing else.
final class BundleSchemeHandler: NSObject, WKURLSchemeHandler {
    private static let allowed: Set<String> = ["html", "mjs", "js", "css"]

    func webView(_ webView: WKWebView, start urlSchemeTask: WKURLSchemeTask) {
        guard let url = urlSchemeTask.request.url, url.host == "app",
              let base = Bundle.main.resourceURL?.standardizedFileURL else {
            return urlSchemeTask.didFailWithError(URLError(.badURL))
        }
        let file = base.appendingPathComponent(url.path).standardizedFileURL
        // Stay inside the bundle, and serve only the page's kinds of file.
        guard file.path.hasPrefix(base.path + "/"), Self.allowed.contains(file.pathExtension),
              let body = try? Data(contentsOf: file) else {
            return urlSchemeTask.didFailWithError(URLError(.fileDoesNotExist))
        }
        let type: String
        switch file.pathExtension {
        case "html": type = "text/html; charset=utf-8"
        case "css": type = "text/css; charset=utf-8"
        default: type = "text/javascript; charset=utf-8"
        }
        let response = HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1",
                                       headerFields: ["Content-Type": type, "Cache-Control": "no-store"])!
        urlSchemeTask.didReceive(response)
        urlSchemeTask.didReceive(body)
        urlSchemeTask.didFinish()
    }

    func webView(_ webView: WKWebView, stop urlSchemeTask: WKURLSchemeTask) {}
}
