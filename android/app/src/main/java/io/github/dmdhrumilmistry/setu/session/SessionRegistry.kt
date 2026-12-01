package io.github.dmdhrumilmistry.setu.session

import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.os.Handler
import android.os.Looper
import io.github.dmdhrumilmistry.setu.core.DeviceKey
import io.github.dmdhrumilmistry.setu.core.Host
import io.github.dmdhrumilmistry.setu.core.HostRepository
import io.github.dmdhrumilmistry.setu.core.Prefs
import java.util.concurrent.ConcurrentHashMap
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * Owns the open terminals and carries them through the app's life.
 *
 * Android lets an app keep working in the background while it shows a
 * notification (a foreground service), so here, unlike on iOS, terminals
 * stay connected for as long as they are open: [SessionService] runs while
 * any is live, and keeps the CPU awake with the screen off when the user
 * allows it. On top of that every session tells its host when the app is in
 * the background (the host then holds the session for an hour should the
 * connection drop), checks its connection at once when the network changes,
 * and reconnects by itself. If Android stops the app anyway, the sessions
 * resume from their kept tokens when it starts again.
 */
class SessionRegistry(
    private val context: Context,
    private val hosts: HostRepository,
    private val prefs: Prefs,
) {
    private val _sessions = MutableStateFlow<Map<String, TerminalSession>>(emptyMap())
    val sessions: StateFlow<Map<String, TerminalSession>> = _sessions.asStateFlow()

    @Volatile var background = true
        private set

    private val main = Handler(Looper.getMainLooper())
    private val pairingLinks = ConcurrentHashMap<String, String>()
    private val lastBell = ConcurrentHashMap<String, Long>()

    var deviceKey: DeviceKey? = null
        private set
    var deviceKeyError: String? = null
        private set

    val installationId: String get() = hosts.installationId

    init {
        loadDeviceKey()
    }

    private fun loadDeviceKey() {
        try {
            deviceKey = DeviceKey.loadOrCreate()
            deviceKeyError = null
        } catch (e: Exception) {
            // Joining still works, but hosts cannot remember this phone.
            deviceKey = null
            deviceKeyError = e.message ?: e.toString()
        }
    }

    /** Replaces the device key: every host will treat this phone as new. */
    @Synchronized
    fun resetDeviceKey() {
        closeAll()
        DeviceKey.reset()
        loadDeviceKey()
    }

    fun session(id: String): TerminalSession? = _sessions.value[id]

    fun setPairingLink(id: String, link: String) {
        pairingLinks[id] = link
    }

    class TooMany : Exception("Close one of the $MAX_SESSIONS open terminals first.")

    /** The terminal for a host, connecting it if it is not open yet. */
    @Synchronized
    fun open(host: Host): TerminalSession {
        _sessions.value[host.id]?.let { return it }
        if (_sessions.value.size >= MAX_SESSIONS) throw TooMany()
        val pairing = pairingLinks.remove(host.id)
        val token = if (pairing == null) hosts.token(host.id) else null
        val s = TerminalSession(host.id, host.name, this)
        // Registered before it starts: its first resume token must find it.
        _sessions.value = _sessions.value + (host.id to s)
        try {
            s.start(pairing ?: host.link, token)
        } catch (e: Exception) {
            _sessions.value = _sessions.value - host.id
            throw e
        }
        updateService()
        return s
    }

    /** Joins again after a session ended or failed. */
    fun retry(s: TerminalSession) {
        val host = hosts.host(s.hostId) ?: return
        s.start(pairingLinks.remove(host.id) ?: host.link, null)
        updateService()
    }

    /** Disconnects a terminal for good. */
    @Synchronized
    fun close(id: String) {
        _sessions.value[id]?.close()
        _sessions.value = _sessions.value - id
        hosts.setToken(id, null)
        updateService()
    }

    fun closeAll() {
        for (id in _sessions.value.keys) close(id)
    }

    /** Removes a saved computer and everything kept for it. */
    fun forget(id: String) {
        close(id)
        pairingLinks.remove(id)
        hosts.remove(id)
    }

    fun rename(id: String, name: String) {
        hosts.rename(id, name)
        hosts.host(id)?.let { session(id)?.rename(it.name) }
    }

    /** Resumes the sessions Android stopped the app in the middle of. */
    fun restore() {
        val kept = hosts.keptTokenIds()
        for (host in hosts.hosts.value) {
            if (host.id in kept && session(host.id) == null) {
                try {
                    open(host)
                } catch (_: Exception) {
                }
            }
        }
    }

    private val live: List<TerminalSession> get() = _sessions.value.values.filter { !it.phase.value.isOver }

    // ---- app lifecycle ----

    fun setForeground(foreground: Boolean) {
        background = !foreground
        for (s in live) {
            s.setBackground(!foreground)
            if (foreground) s.kick()
        }
    }

    /** Checks every connection when the network changes (Wi-Fi to mobile data, back online). */
    fun watchNetwork() {
        val cm = context.getSystemService(ConnectivityManager::class.java) ?: return
        cm.registerDefaultNetworkCallback(object : ConnectivityManager.NetworkCallback() {
            private var current: Network? = null

            override fun onCapabilitiesChanged(network: Network, caps: NetworkCapabilities) {
                if (!caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)) return
                if (network != current) {
                    val first = current == null
                    current = network
                    if (!first) main.post { for (s in live) s.kick() }
                }
            }

            override fun onLost(network: Network) {
                if (network == current) current = null
            }
        })
    }

    /** Runs the foreground service while any terminal is live. */
    fun updateService() {
        main.post { SessionService.update(context, live.size) }
    }

    // ---- events from sessions (any thread) ----

    internal fun storeToken(id: String, token: ByteArray?) {
        // A session the user closed meanwhile must not be revived.
        if (token != null && session(id) == null) return
        hosts.setToken(id, token)
    }

    internal fun connected(s: TerminalSession, r: ReadyInfo) {
        val h = hosts.host(s.hostId) ?: return
        hosts.save(h.copy(hostName = r.hostName, command = r.command, viewOnly = r.viewOnly, desktop = r.desktop, lastConnectedAt = System.currentTimeMillis()))
    }

    internal fun phaseChanged(s: TerminalSession, p: Phase) {
        if (p.isOver) {
            if (p == Phase.FAILED && background) alert(s, "The session ended: ${s.message.value}")
            updateService()
        }
    }

    internal fun commandExited(s: TerminalSession, code: Long) {
        if (!background && TerminalVisibility.showing == s.hostId) return
        alert(s, if (code == 0L) "The command finished." else "The command exited with code $code.")
    }

    internal fun bell(s: TerminalSession) {
        val now = System.currentTimeMillis()
        // At most one alert a minute per terminal.
        if (now - (lastBell[s.hostId] ?: 0L) < 60_000) return
        lastBell[s.hostId] = now
        alert(s, "The terminal rang its bell.")
    }

    internal fun needsAttention(s: TerminalSession, what: String) {
        if (background) alert(s, "${s.name.value} $what")
    }

    private fun alert(s: TerminalSession, text: String) {
        if (prefs.value.alerts) Notifications.alert(context, s.hostId, s.name.value, text)
    }

    companion object {
        /** Open terminals at once: each holds a WebRTC connection and output. */
        const val MAX_SESSIONS = 8
    }
}

/** Which terminal is on screen, if any (set by TerminalActivity). */
object TerminalVisibility {
    @Volatile var showing: String? = null
}
