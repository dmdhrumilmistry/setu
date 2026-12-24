package io.github.dmdhrumilmistry.setu.core

import android.content.Context
import android.util.Base64
import java.util.UUID
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import setukit.Setukit

/** A share saved in the app. */
@Serializable
data class Host(
    val id: String,
    val name: String,
    /** The invite link without any pairing code: it holds the share's secret. */
    val link: String,
    /** Identifies the share without its secret. */
    val shareId: String,
    val addedAt: Long,
    /** What the host reported on the last connection. */
    val hostName: String? = null,
    val command: String? = null,
    val viewOnly: Boolean? = null,
    /** A remote desktop share (`setu desktop`), not a terminal. */
    val desktop: Boolean? = null,
    val lastConnectedAt: Long? = null,
)

/** Everything secret the app keeps, encrypted as one file. */
@Serializable
private data class Vault(
    val hosts: List<Host> = emptyList(),
    /** Resume tokens by host id, base64. */
    val tokens: Map<String, String> = emptyMap(),
    /** A random id per installation, for hosts' audit logs. */
    val installationId: String = "",
)

/**
 * The saved hosts and their resume tokens, in a [SecureStore]. All methods
 * are thread-safe: the Go core reports new tokens from its own threads.
 */
class HostRepository(private val store: SecureStore) {
    private val json = Json { ignoreUnknownKeys = false }
    private var vault: Vault = load()
    private val _hosts = MutableStateFlow(sorted(vault.hosts))
    val hosts: StateFlow<List<Host>> = _hosts.asStateFlow()

    private fun load(): Vault = try {
        store.read()?.let { json.decodeFromString(Vault.serializer(), it.decodeToString()) } ?: Vault()
    } catch (e: Exception) {
        // Unreadable (the Keystore key is gone, e.g. after the lock screen was
        // removed on some phones): start empty rather than crash. The links
        // cannot be recovered, by design.
        Vault()
    }

    @Synchronized
    private fun update(f: (Vault) -> Vault) {
        vault = f(vault)
        store.write(json.encodeToString(Vault.serializer(), vault).toByteArray())
        _hosts.value = sorted(vault.hosts)
    }

    private fun sorted(hosts: List<Host>) = hosts.sortedByDescending { it.lastConnectedAt ?: it.addedAt }

    fun host(id: String): Host? = vault.hosts.firstOrNull { it.id == id }

    @get:Synchronized
    val installationId: String
        get() {
            if (vault.installationId.length == 32) return vault.installationId
            val id = UUID.randomUUID().toString().replace("-", "")
            update { it.copy(installationId = id) }
            return id
        }

    /**
     * Checks and saves an invite. A share that is already saved is updated,
     * not duplicated. Returns the host, and the full link when it carries a
     * one-time pairing code (for the next connection only, never stored).
     */
    fun add(raw: String, name: String): Pair<Host, String?> {
        val invite = Setukit.parseInvite(raw) // throws with a readable message
        val trimmed = name.trim()
        var result: Host? = null
        update { v ->
            val existing = v.hosts.firstOrNull { it.shareId == invite.shareID }
            val host = existing?.copy(link = invite.link, name = trimmed.ifEmpty { existing.name })
                ?: Host(
                    id = UUID.randomUUID().toString(),
                    name = trimmed.ifEmpty { "Computer ${v.hosts.size + 1}" },
                    link = invite.link,
                    shareId = invite.shareID,
                    addedAt = System.currentTimeMillis(),
                )
            result = host
            v.copy(hosts = v.hosts.filterNot { it.id == host.id } + host)
        }
        return result!! to (if (invite.hasPairing) raw.trim() else null)
    }

    fun save(host: Host) = update { v -> v.copy(hosts = v.hosts.map { if (it.id == host.id) host else it }) }

    fun rename(id: String, name: String) {
        val n = name.trim()
        if (n.isEmpty()) return
        host(id)?.let { save(it.copy(name = n)) }
    }

    fun remove(id: String) = update { v -> v.copy(hosts = v.hosts.filterNot { it.id == id }, tokens = v.tokens - id) }

    @Synchronized
    fun token(id: String): ByteArray? = vault.tokens[id]?.let { Base64.decode(it, Base64.NO_WRAP) }

    fun keptTokenIds(): Set<String> = synchronized(this) { vault.tokens.keys.toSet() }

    fun setToken(id: String, token: ByteArray?) = update { v ->
        if (token == null || token.isEmpty()) {
            v.copy(tokens = v.tokens - id)
        } else if (v.hosts.any { it.id == id }) {
            v.copy(tokens = v.tokens + (id to Base64.encodeToString(token, Base64.NO_WRAP)))
        } else {
            v // the host was removed meanwhile
        }
    }
}

/** The user's preferences. Nothing secret: SharedPreferences. */
data class Settings(
    val requireUnlock: Boolean = false,
    val alerts: Boolean = true,
    /** Keep the phone's CPU awake while terminals are connected (screen off). */
    val stayConnected: Boolean = true,
    /** Hide terminals from screenshots, screen recording and the recents screen (off: screenshots allowed). */
    val secureScreen: Boolean = false,
    val keepScreenOn: Boolean = true,
    val fontSize: Int = 13,
)

class Prefs(context: Context) {
    private val sp = context.getSharedPreferences("settings", Context.MODE_PRIVATE)
    private val _settings = MutableStateFlow(read())
    val settings: StateFlow<Settings> = _settings.asStateFlow()
    val value: Settings get() = _settings.value

    private fun read() = Settings(
        requireUnlock = sp.getBoolean("requireUnlock", false),
        alerts = sp.getBoolean("alerts", true),
        stayConnected = sp.getBoolean("stayConnected", true),
        secureScreen = sp.getBoolean("secureScreen", false),
        keepScreenOn = sp.getBoolean("keepScreenOn", true),
        fontSize = sp.getInt("fontSize", 13).coerceIn(FONT_SIZES),
    )

    fun update(f: (Settings) -> Settings) {
        val s = f(_settings.value).let { it.copy(fontSize = it.fontSize.coerceIn(FONT_SIZES)) }
        sp.edit()
            .putBoolean("requireUnlock", s.requireUnlock)
            .putBoolean("alerts", s.alerts)
            .putBoolean("stayConnected", s.stayConnected)
            .putBoolean("secureScreen", s.secureScreen)
            .putBoolean("keepScreenOn", s.keepScreenOn)
            .putInt("fontSize", s.fontSize)
            .apply()
        _settings.value = s
    }

    /**
     * The computer whose terminal is on screen right now, kept so that it
     * can be told apart afterwards that the app was stopped while the
     * terminal was showing (see [takeInterrupted]).
     */
    fun setShowing(hostId: String?) = sp.edit().putString("showing", hostId).apply()

    /**
     * The terminal that was on screen when Android stopped the app, once.
     * Android does this with an app in use when Play services restarts, as it
     * does to update itself: the WebView holds fonts from it, and an app is
     * stopped along with a provider it uses. Android then forgets the screen
     * in front and shows the one below, the list of computers.
     *
     * Not twice within a minute, in case the terminal itself is what fails.
     */
    fun takeInterrupted(now: Long = System.currentTimeMillis()): String? {
        val id = sp.getString("showing", null) ?: return null
        val last = sp.getLong("interruptedAt", 0)
        sp.edit().remove("showing").putLong("interruptedAt", now).apply()
        return id.takeIf { now - last !in 0..<INTERRUPTED_AGAIN_MS }
    }

    companion object {
        private const val INTERRUPTED_AGAIN_MS = 60_000L
        val FONT_SIZES = 9..24
    }
}
