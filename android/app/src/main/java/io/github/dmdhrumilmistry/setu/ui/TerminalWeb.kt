package io.github.dmdhrumilmistry.setu.ui

import android.annotation.SuppressLint
import android.content.Context
import android.net.Uri
import android.os.Handler
import android.os.Looper
import android.util.Base64
import android.view.ViewGroup
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.webkit.JavaScriptReplyProxy
import androidx.webkit.WebMessageCompat
import androidx.webkit.WebViewAssetLoader
import androidx.webkit.WebViewCompat
import androidx.webkit.WebViewFeature
import io.github.dmdhrumilmistry.setu.BuildConfig
import io.github.dmdhrumilmistry.setu.session.OutputSink
import io.github.dmdhrumilmistry.setu.session.TerminalSession
import java.io.ByteArrayInputStream
import java.util.concurrent.TimeUnit
import java.util.concurrent.locks.ReentrantLock
import kotlin.concurrent.withLock
import org.json.JSONObject

/**
 * The terminal is drawn by xterm.js, the same pinned, checksummed copy the
 * web client uses (web/vendor), in a WebView locked down to it:
 *
 * - pages come only from the app's own assets, through WebViewAssetLoader
 *   on its https origin; every other request gets a 404, and the page's
 *   CSP allows nothing else anyway;
 * - no navigation, no file or content access, no storage;
 * - the page talks to the app only through a message channel restricted to
 *   that origin (addWebMessageListener), not addJavascriptInterface.
 *
 * The connection itself is native (the Go core in the app process), so the
 * WebView only draws: closing or pausing it never touches the session.
 */
object TerminalWeb {
    private const val HOST = "appassets.androidplatform.net"
    const val ORIGIN = "https://$HOST"
    private const val PAGE = "$ORIGIN/assets/terminal/index.html"

    fun supported(): Boolean = WebViewFeature.isFeatureSupported(WebViewFeature.WEB_MESSAGE_LISTENER)

    @SuppressLint("SetJavaScriptEnabled")
    fun create(context: Context, onMessage: (JSONObject, JavaScriptReplyProxy) -> Unit): WebView {
        WebView.setWebContentsDebuggingEnabled(BuildConfig.DEBUG)
        val assets = WebViewAssetLoader.Builder()
            .setDomain(HOST)
            .addPathHandler("/assets/", WebViewAssetLoader.AssetsPathHandler(context))
            .build()
        val web = WebView(context)
        // Full size, never wrap_content: a WebView sized to its content
        // collapses the terminal page to a single row.
        web.layoutParams = ViewGroup.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT)
        web.settings.apply {
            javaScriptEnabled = true
            allowFileAccess = false
            allowContentAccess = false
            domStorageEnabled = false
            databaseEnabled = false
            cacheMode = WebSettings.LOAD_NO_CACHE
            setSupportZoom(false)
            builtInZoomControls = false
            setSupportMultipleWindows(false)
            javaScriptCanOpenWindowsAutomatically = false
            mediaPlaybackRequiresUserGesture = true
        }
        web.isVerticalScrollBarEnabled = false
        web.isHorizontalScrollBarEnabled = false
        web.setBackgroundColor(0xFF0B0E14.toInt())
        web.webViewClient = object : WebViewClient() {
            override fun shouldInterceptRequest(view: WebView, request: WebResourceRequest): WebResourceResponse =
                assets.shouldInterceptRequest(request.url)
                    ?: WebResourceResponse("text/plain", "utf-8", 404, "Not Found", emptyMap(), ByteArrayInputStream(ByteArray(0)))

            // The page never navigates anywhere.
            override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean = true
        }
        WebViewCompat.addWebMessageListener(web, "setuBridge", setOf(ORIGIN)) {
                _: WebView, message: WebMessageCompat, origin: Uri, isMainFrame: Boolean, reply: JavaScriptReplyProxy ->
            if (!isMainFrame || origin.toString() != ORIGIN) return@addWebMessageListener
            val text = message.data ?: return@addWebMessageListener
            val m = try {
                JSONObject(text)
            } catch (_: Exception) {
                return@addWebMessageListener
            }
            onMessage(m, reply)
        }
        web.loadUrl(PAGE)
        return web
    }
}

/**
 * Sends output to the page and keeps track of what it has not drawn yet:
 * the page acknowledges each batch once xterm.js has processed it. The Go
 * core's thread waits in [throttle] while too much is outstanding, which
 * pushes back on the host instead of queueing output in the WebView.
 */
class WebSink(private val reply: JavaScriptReplyProxy) : OutputSink {
    private val main = Handler(Looper.getMainLooper())
    private val lock = ReentrantLock()
    private val drained = lock.newCondition()
    private var inFlight = 0
    @Volatile private var closed = false

    fun send(message: JSONObject) = send(message.toString())

    private fun send(text: String) {
        main.post {
            if (!closed) {
                try {
                    reply.postMessage(text)
                } catch (_: Exception) {
                    close()
                }
            }
        }
    }

    override fun reset() = send(JSONObject().put("t", "reset"))

    override fun post(data: ByteArray) {
        lock.withLock { inFlight++ }
        send(JSONObject().put("t", "out").put("d", Base64.encodeToString(data, Base64.NO_WRAP)))
    }

    fun ack() = lock.withLock {
        if (inFlight > 0) inFlight--
        drained.signalAll()
    }

    override fun throttle(): Boolean = lock.withLock {
        var left = TimeUnit.MILLISECONDS.toNanos(TerminalSession.THROTTLE_MS)
        while (inFlight > MAX_IN_FLIGHT && !closed) {
            if (left <= 0) return false
            left = drained.awaitNanos(left)
        }
        !closed
    }

    fun close() {
        closed = true
        lock.withLock { drained.signalAll() }
    }

    private companion object {
        const val MAX_IN_FLIGHT = 8
    }
}
