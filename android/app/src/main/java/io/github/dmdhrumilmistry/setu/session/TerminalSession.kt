package io.github.dmdhrumilmistry.setu.session

import android.os.Build
import io.github.dmdhrumilmistry.setu.BuildConfig
import java.util.Locale
import java.util.TimeZone
import java.util.concurrent.TimeUnit
import java.util.concurrent.locks.ReentrantLock
import kotlin.concurrent.withLock
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import setukit.Config
import setukit.Listener
import setukit.Ready
import setukit.Session
import setukit.Setukit

/** Where a session stands, from the Go core's state. */
enum class Phase(val label: String) {
    CONNECTING("Connecting"),
    CONNECTED("Connected"),
    RECONNECTING("Reconnecting"),
    SUSPENDED("Paused"),
    OFFLINE("Offline"),
    ENDED("Ended"),
    FAILED("Failed");

    /** Over: nothing more happens on its own. */
    val isOver: Boolean get() = this == ENDED || this == FAILED

    companion object {
        fun of(state: Long): Phase = when (state) {
            Setukit.StateConnected -> CONNECTED
            Setukit.StateReconnecting -> RECONNECTING
            Setukit.StateSuspended -> SUSPENDED
            Setukit.StateOffline -> OFFLINE
            Setukit.StateEnded -> ENDED
            Setukit.StateFailed -> FAILED
            else -> CONNECTING
        }
    }
}

/** A live connection's details, copied off the Go object. */
data class ReadyInfo(
    val role: String,
    val viewOnly: Boolean,
    val command: String,
    val hostName: String,
    val verification: String,
    val auth: String,
    val approval: String,
    val resumable: Boolean,
    /** A remote desktop share, not a terminal. */
    val desktop: Boolean = false,
    val hostOS: String = "",
    val audio: Boolean = false,
) {
    constructor(r: Ready) : this(
        r.role, r.viewOnly, r.command, r.host, r.verification, r.auth, r.approval, r.resumable,
        r.desktop, r.hostOS, r.audio,
    )

    val authDescription: String
        get() = when (auth) {
            "device" -> "This device is remembered by the host"
            "pairing" -> "Paired with a one-time code"
            "password" -> "Signed in with the password"
            "none" -> "No password set"
            else -> auth
        }
}

data class SecretPrompt(val pairing: Boolean, val message: String, val id: Long = System.nanoTime())

/**
 * Where output goes while a terminal screen is showing. [post] queues one
 * batch and must not block; [throttle] blocks the core's thread while too
 * much is waiting to be drawn (false: the screen stopped drawing).
 */
interface OutputSink {
    fun reset()
    fun post(data: ByteArray)
    fun throttle(): Boolean
}

/**
 * The last [capacity] bytes of a terminal's output, so a screen that opens
 * later (or again) can be redrawn: like the host's replay buffer, at the
 * phone's end.
 */
class OutputRing(private val capacity: Int) {
    private val buf = ByteArray(capacity)
    private var start = 0
    private var size = 0
    private var dropped = false

    fun append(data: ByteArray) {
        if (data.size >= capacity) {
            data.copyInto(buf, 0, data.size - capacity)
            start = 0
            size = capacity
            dropped = true
            return
        }
        for (b in data) {
            val end = (start + size) % capacity
            buf[end] = b
            if (size < capacity) size++ else {
                start = (start + 1) % capacity
                dropped = true
            }
        }
    }

    fun clear() {
        start = 0
        size = 0
        dropped = false
    }

    /**
     * The kept output. When older output was dropped, it starts after the
     * first newline, so it does not begin in the middle of an escape sequence.
     */
    fun snapshot(): ByteArray {
        val out = ByteArray(size) { buf[(start + it) % capacity] }
        if (!dropped) return out
        val nl = out.indexOf('\n'.code.toByte())
        return if (nl < 0) out else out.copyOfRange(nl + 1, out.size)
    }
}

/**
 * Where a remote desktop goes while its screen is showing: the web client's
 * viewer (web/js/desktop.mjs) in the app's desktop page. Calls come from the
 * core's threads.
 */
interface DesktopSink {
    fun screen(data: ByteArray)
    fun sound(data: ByteArray)
    fun control(json: String)
}

/**
 * Finds terminal bells (BEL) in output, across chunks. BEL also ends OSC
 * strings, which shells send at every prompt to set the window title, so
 * a BEL inside an OSC, DCS, APC or PM string is not a bell.
 */
class BellDetector {
    private var state = 0 // 0 text, 1 after ESC, 2 in a string, 3 ESC in a string

    /** Whether data rings the bell. */
    fun scan(data: ByteArray): Boolean {
        var bell = false
        for (x in data) {
            val b = x.toInt() and 0xff
            state = when (state) {
                0 -> if (b == ESC) 1 else { if (b == BEL) bell = true; 0 }
                1 -> when (b) {
                    ']'.code, 'P'.code, '_'.code, '^'.code -> 2
                    ESC -> 1
                    else -> 0
                }
                2 -> when (b) {
                    BEL -> 0
                    ESC -> 3
                    else -> 2
                }
                else -> if (b == '\\'.code) 0 else 2
            }
        }
        return bell
    }

    private companion object {
        const val ESC = 0x1b
        const val BEL = 0x07
    }
}

/**
 * One open terminal: the Go session behind it, its state for the UI, and its
 * recent output. Output keeps arriving (and is kept) while no screen shows
 * it; the terminal screen attaches an [OutputSink] when visible.
 */
class TerminalSession internal constructor(
    val hostId: String,
    name: String,
    private val registry: SessionRegistry,
) {
    private val _name = MutableStateFlow(name)
    val name: StateFlow<String> = _name.asStateFlow()
    private val _phase = MutableStateFlow(Phase.CONNECTING)
    val phase: StateFlow<Phase> = _phase.asStateFlow()
    private val _message = MutableStateFlow("")
    val message: StateFlow<String> = _message.asStateFlow()
    private val _ready = MutableStateFlow<ReadyInfo?>(null)
    val ready: StateFlow<ReadyInfo?> = _ready.asStateFlow()
    private val _prompt = MutableStateFlow<SecretPrompt?>(null)
    val prompt: StateFlow<SecretPrompt?> = _prompt.asStateFlow()
    private val _notice = MutableStateFlow<String?>(null)
    val notice: StateFlow<String?> = _notice.asStateFlow()
    private val _exitCode = MutableStateFlow<Long?>(null)
    val exitCode: StateFlow<Long?> = _exitCode.asStateFlow()
    private val _unseen = MutableStateFlow(false)
    val unseen: StateFlow<Boolean> = _unseen.asStateFlow()

    private val lock = ReentrantLock()
    private val ring = OutputRing(RING_BYTES)
    private val bells = BellDetector()
    private var sink: OutputSink? = null
    @Volatile private var core: Session? = null
    @Volatile private var bridge: Bridge? = null
    @Volatile private var size: Pair<Int, Int>? = null
    @Volatile private var desktopSink: DesktopSink? = null
    /** The host's last "screen" (displays and sizes): a desktop view that opens later needs it first. */
    @Volatile private var lastScreen: String? = null
    private val _connections = MutableStateFlow(0)
    /** Counts connections (resumes included), so a desktop view can tell it reconnected. */
    val connections: StateFlow<Int> = _connections.asStateFlow()

    internal fun start(link: String, token: ByteArray?) {
        bridge?.detached = true
        core?.close()
        val b = Bridge(this)
        bridge = b
        val cfg = Config()
        cfg.setApp("setu-android")
        cfg.setAppVersion(BuildConfig.VERSION_NAME)
        cfg.setDeviceID(registry.installationId)
        cfg.setOS("Android")
        cfg.setOSVersion(Build.VERSION.RELEASE)
        cfg.setModel(Build.MODEL) // the model, never the owner's device name
        cfg.setLanguage(Locale.getDefault().language)
        cfg.setTimezone(TimeZone.getDefault().id)
        cfg.setResumeToken(token)
        cfg.setVerbose(BuildConfig.DEBUG)
        _phase.value = if (token == null) Phase.CONNECTING else Phase.RECONNECTING
        _message.value = ""
        _exitCode.value = null
        val s = Setukit.newSession(link, cfg, registry.deviceKey, b)
        core = s
        s.setBackground(registry.background)
        size?.let { (c, r) -> s.resize(c.toLong(), r.toLong()) }
        s.start()
    }

    internal fun rename(n: String) {
        _name.value = n
    }

    // ---- from the app ----

    fun write(data: ByteArray): Boolean {
        val s = core ?: return false
        if (_ready.value?.viewOnly != false) return false
        return try {
            s.write(data)
            true
        } catch (_: Exception) {
            false // not connected: input is not queued
        }
    }

    fun resize(cols: Int, rows: Int) {
        size = cols to rows
        core?.resize(cols.toLong(), rows.toLong())
    }

    fun answer(secret: String) {
        _prompt.value = null
        core?.submitSecret(secret)
    }

    fun cancelPrompt() {
        _prompt.value = null
        core?.cancelPrompt()
    }

    fun clearNotice() {
        _notice.value = null
    }

    fun kick() {
        core?.kick()
    }

    internal fun setBackground(b: Boolean) {
        core?.setBackground(b)
    }

    internal fun close() {
        bridge?.detached = true
        bridge = null
        core?.close()
        core = null
        _prompt.value = null
        detach(sink)
    }

    // ---- remote desktop ----

    /** A desktop viewer's control frame (JSON) for the host; the core accepts only desktop messages. */
    fun sendControl(json: String) {
        try {
            core?.sendControl(json)
        } catch (_: Exception) {
            // not connected, or not a desktop message: dropped
        }
    }

    /** Shows the desktop on a viewer: it gets the screen layout, then the host repaints everything. */
    fun attachDesktop(s: DesktopSink) {
        desktopSink = s
        lastScreen?.let { s.control(it) }
        core?.refreshScreen()
        _unseen.value = false
    }

    fun detachDesktop(s: DesktopSink?) {
        if (desktopSink === s) desktopSink = null
    }

    /** Shows output on a screen: it is reset and redrawn from the kept output. */
    fun attach(s: OutputSink) {
        lock.withLock {
            sink = s
            s.reset()
            val kept = ring.snapshot()
            var off = 0
            while (off < kept.size) {
                val end = minOf(off + CHUNK, kept.size)
                s.post(kept.copyOfRange(off, end))
                off = end
            }
        }
        _unseen.value = false
    }

    fun detach(s: OutputSink?) {
        lock.withLock { if (sink === s) sink = null }
    }

    // ---- from the Go core (its threads) ----

    private class Bridge(private val session: TerminalSession) : Listener {
        @Volatile var detached = false

        override fun onOutput(data: ByteArray?) {
            if (detached || data == null || data.isEmpty()) return
            session.output(data)
        }

        override fun onClear() {
            if (!detached) session.lock.withLock {
                session.ring.clear()
                session.sink?.reset()
            }
        }

        override fun onState(state: Long, message: String?) {
            if (detached) return
            val p = Phase.of(state)
            session._phase.value = p
            session._message.value = message.orEmpty()
            // The core asks for secrets only while connecting.
            if (p != Phase.CONNECTING && p != Phase.RECONNECTING) session._prompt.value = null
            session.registry.phaseChanged(session, p)
        }

        override fun onReady(info: Ready?) {
            if (detached || info == null) return
            val r = ReadyInfo(info)
            session._ready.value = r
            session._prompt.value = null
            session._connections.value++
            session.registry.connected(session, r)
        }

        override fun onPrompt(kind: Long, message: String?) {
            if (detached) return
            val p = SecretPrompt(kind == Setukit.PromptPairing, message.orEmpty())
            session._prompt.value = p
            session.registry.needsAttention(session, if (p.pairing) "is asking for a pairing code." else "is asking for its password.")
        }

        override fun onResumeToken(token: ByteArray?) {
            if (!detached) session.registry.storeToken(session.hostId, token)
        }

        override fun onExit(code: Long) {
            if (detached) return
            session._exitCode.value = code
            session.registry.commandExited(session, code)
        }

        override fun onNotice(message: String?) {
            if (!detached) session._notice.value = message
        }

        // A desktop's screen updates are not kept: the host acknowledges
        // frames, so it simply waits while no viewer shows them, and
        // repaints everything when one attaches.
        override fun onScreen(data: ByteArray?) {
            if (detached || data == null) return
            val s = session.desktopSink
            if (s == null) session._unseen.value = true else s.screen(data)
        }

        override fun onSound(data: ByteArray?) {
            if (!detached && data != null) session.desktopSink?.sound(data)
        }

        override fun onControl(message: String?) {
            if (detached || message == null) return
            if (message.contains("\"t\":\"screen\"")) session.lastScreen = message
            session.desktopSink?.control(message)
        }

        override fun onLog(message: String?) {
            if (BuildConfig.DEBUG) android.util.Log.d("setu", message.orEmpty())
        }
    }

    private fun output(data: ByteArray) {
        val s: OutputSink?
        val bell: Boolean
        lock.withLock {
            ring.append(data)
            bell = bells.scan(data)
            s = sink
            s?.post(data)
        }
        if (s == null) {
            _unseen.value = true
            if (bell) registry.bell(this)
            return
        }
        // Wait while the screen is behind, which pushes back on the host. A
        // screen that stopped drawing is let go: output is still kept.
        if (!s.throttle()) detach(s)
    }

    internal companion object {
        /** Output kept for redrawing a screen; the host keeps 256 KiB. */
        const val RING_BYTES = 512 * 1024
        const val CHUNK = 64 * 1024
        /** How long the core waits for a screen that is behind. */
        val THROTTLE_MS = TimeUnit.SECONDS.toMillis(3)
    }
}
