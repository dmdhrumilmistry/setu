package io.github.dmdhrumilmistry.setu.ui

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.Intent
import android.os.Bundle
import android.view.HapticFeedbackConstants
import android.webkit.WebView
import android.widget.Toast
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.input.KeyboardCapitalization
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawing
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.fragment.app.FragmentActivity
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import io.github.dmdhrumilmistry.setu.R
import io.github.dmdhrumilmistry.setu.SetuApp
import io.github.dmdhrumilmistry.setu.session.Phase
import io.github.dmdhrumilmistry.setu.session.SecretPrompt
import io.github.dmdhrumilmistry.setu.session.TerminalSession
import io.github.dmdhrumilmistry.setu.session.TerminalVisibility
import kotlinx.coroutines.delay
import org.json.JSONObject

/** One terminal or remote desktop, full screen. */
class TerminalActivity : FragmentActivity() {
    private lateinit var app: SetuApp
    private lateinit var session: TerminalSession
    private lateinit var web: WebView
    private var sink: WebSink? = null
    private var desktopSink: WebDesktopSink? = null
    /** The WebView shows the remote desktop page, not the terminal. */
    private var desktopPage = false
    /** The page's channel back, from its "ready": it outlives a stop, the page does not reload. */
    private var reply: androidx.webkit.JavaScriptReplyProxy? = null
    private var started = false
    /** Ctrl from the key row: applies to the next key typed. */
    val ctrl = androidx.compose.runtime.mutableStateOf(false)

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        app = application as SetuApp
        val host = intent.getStringExtra(EXTRA_HOST)?.let { app.hosts.host(it) }
        if (host == null) {
            finish()
            return
        }
        if (!TerminalWeb.supported()) {
            Toast.makeText(this, "Update Android System WebView to use the terminal.", Toast.LENGTH_LONG).show()
            finish()
            return
        }
        session = try {
            app.sessions.open(host)
        } catch (e: Exception) {
            Toast.makeText(this, e.message ?: e.toString(), Toast.LENGTH_LONG).show()
            finish()
            return
        }
        desktopPage = host.desktop == true || session.ready.value?.desktop == true
        web = TerminalWeb.create(this, desktopPage, ::onPageMessage)
        setContent {
            SetuTheme {
                SecureWindow(this)
                Locked(this) { TerminalScreen(this, session, web) }
            }
        }
    }

    override fun onStart() {
        super.onStart()
        if (!::session.isInitialized) return
        started = true
        TerminalVisibility.showing = session.hostId
        app.prefs.setShowing(session.hostId)
        attach()
    }

    override fun onStop() {
        started = false
        if (::session.isInitialized) {
            TerminalVisibility.showing = null
            app.prefs.setShowing(null)
            detach()
        }
        super.onStop()
    }

    override fun onDestroy() {
        if (::web.isInitialized) web.destroy()
        super.onDestroy()
    }

    /**
     * Draws output on the page while it is visible. Every return (from another
     * app, or the screen turning on) gets a fresh feed that first redraws the
     * screen from the kept output, then continues live.
     */
    private fun attach() {
        val r = reply ?: return
        if (!started) return
        detach()
        if (desktopPage) return attachDesktop(r)
        val s = WebSink(r)
        sink = s
        s.send(JSONObject().put("t", "font").put("size", app.prefs.value.fontSize))
        s.send(JSONObject().put("t", "viewOnly").put("v", session.ready.value?.viewOnly == true))
        session.attach(s)
    }

    private fun detach() {
        sink?.let {
            session.detach(it)
            it.close()
        }
        sink = null
        desktopSink?.let {
            session.detachDesktop(it)
            it.closed = true
        }
        desktopSink = null
    }

    /** Starts the web viewer, then the host repaints the whole screen for it. */
    private fun attachDesktop(r: androidx.webkit.JavaScriptReplyProxy) {
        val s = WebDesktopSink(r)
        desktopSink = s
        val ready = session.ready.value
        s.send(
            JSONObject().put("t", "start").put("control", ready?.viewOnly == false)
                .put("os", ready?.hostOS ?: "").put("audio", ready?.audio == true),
        )
        session.attachDesktop(s)
    }

    /** The share turned out to be a remote desktop: show the desktop page. */
    fun showDesktop() {
        if (desktopPage) return
        desktopPage = true
        detach()
        reply = null
        web.loadUrl(TerminalWeb.DESKTOP_PAGE)
    }

    /** The session reconnected: the viewer re-sends what the host forgot (its sound). */
    fun desktopReconnected() {
        desktopSink?.send(JSONObject().put("t", "reconnected"))
        session.attachDesktop(desktopSink ?: return)
    }

    private fun onPageMessage(m: JSONObject, reply: androidx.webkit.JavaScriptReplyProxy) {
        when (m.optString("t")) {
            "ready" -> {
                this.reply = reply
                attach()
            }
            "ack" -> sink?.ack()
            // A control frame from the desktop viewer (input, frame acks);
            // the core sends only desktop messages.
            "ctl" -> session.sendControl(m.optString("m"))
            "in" -> type(m.optString("d"))
            // Mouse reports in some modes are bytes, sent as a binary string.
            "bin" -> session.write(m.optString("d").map { it.code.toByte() }.toByteArray())
            "size" -> {
                val cols = m.optInt("cols")
                val rows = m.optInt("rows")
                if (cols in 1..1000 && rows in 1..1000) session.resize(cols, rows)
            }
            "bell" -> web.performHapticFeedback(HapticFeedbackConstants.CONFIRM)
            "copy" -> {
                getSystemService(ClipboardManager::class.java)?.setPrimaryClip(ClipData.newPlainText("terminal", m.optString("s")))
            }
        }
    }

    fun send(m: JSONObject) {
        sink?.send(m)
    }

    /** Sends keys to the computer, applying an armed Ctrl to a single key. */
    fun type(keys: String) {
        var d = keys
        if (ctrl.value && d.length == 1) {
            val c = d.uppercase()[0].code
            if (c in 64..95) d = (c and 0x1f).toChar().toString()
            ctrl.value = false
        }
        if (d.isEmpty()) return
        if (!session.write(d.toByteArray(Charsets.UTF_8))) web.performHapticFeedback(HapticFeedbackConstants.REJECT)
    }

    /** A line from the input bar: sent with Enter; several lines as one bracketed paste. */
    fun submit(text: String) {
        ctrl.value = false
        val body = if (text.contains('\n')) "\u001b[200~$text\u001b[201~" else text
        type(body + "\r")
    }

    fun paste() {
        val text = getSystemService(ClipboardManager::class.java)?.primaryClip
            ?.takeIf { it.itemCount > 0 }?.getItemAt(0)?.coerceToText(this)?.toString()
        // xterm.js pastes it, bracketed when the program asked for that.
        if (!text.isNullOrEmpty()) send(JSONObject().put("t", "paste").put("s", text))
    }

    companion object {
        private const val EXTRA_HOST = "host"

        fun intent(context: Context, hostId: String): Intent =
            Intent(context, TerminalActivity::class.java).putExtra(EXTRA_HOST, hostId)
    }
}

@Composable
private fun TerminalScreen(activity: TerminalActivity, session: TerminalSession, web: WebView) {
    val app = activity.application as SetuApp
    val name by session.name.collectAsStateWithLifecycle()
    val phase by session.phase.collectAsStateWithLifecycle()
    val message by session.message.collectAsStateWithLifecycle()
    val ready by session.ready.collectAsStateWithLifecycle()
    val prompt by session.prompt.collectAsStateWithLifecycle()
    val notice by session.notice.collectAsStateWithLifecycle()
    val exitCode by session.exitCode.collectAsStateWithLifecycle()
    val settings by app.prefs.settings.collectAsStateWithLifecycle()
    var menu by remember { mutableStateOf(false) }
    var details by remember { mutableStateOf(false) }

    LaunchedEffect(settings.fontSize) { activity.send(JSONObject().put("t", "font").put("size", settings.fontSize)) }
    LaunchedEffect(ready?.viewOnly) { activity.send(JSONObject().put("t", "viewOnly").put("v", ready?.viewOnly == true)) }
    LaunchedEffect(settings.keepScreenOn) { web.keepScreenOn = settings.keepScreenOn }
    val desktop = ready?.desktop == true
    val connections by session.connections.collectAsStateWithLifecycle()
    LaunchedEffect(desktop) { if (desktop) activity.showDesktop() }
    LaunchedEffect(connections) { if (desktop && connections > 1) activity.desktopReconnected() }
    LaunchedEffect(notice) {
        if (notice != null) {
            delay(3000)
            session.clearNotice()
        }
    }

    Surface(color = TerminalBackground, contentColor = Foreground, modifier = Modifier.fillMaxSize()) {
    Column(Modifier.fillMaxSize().windowInsetsPadding(WindowInsets.safeDrawing)) {
        Row(Modifier.fillMaxWidth().padding(horizontal = 4.dp), verticalAlignment = Alignment.CenterVertically) {
            IconButton(onClick = { activity.finish() }) { Icon(painterResource(R.drawable.ic_back), "Back") }
            Column(Modifier.weight(1f)) {
                Text(name, fontWeight = FontWeight.SemiBold, maxLines = 1, overflow = TextOverflow.Ellipsis)
                StatusChip(phase)
            }
            Box {
                IconButton(onClick = { menu = true }) { Icon(painterResource(R.drawable.ic_more), "More") }
                DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                    if (!desktop) {
                        DropdownMenuItem(
                            text = { Text("Paste") },
                            enabled = phase == Phase.CONNECTED && ready?.viewOnly == false,
                            onClick = { menu = false; activity.paste() },
                        )
                        DropdownMenuItem(text = { Text("Copy screen") }, onClick = {
                            menu = false
                            activity.send(JSONObject().put("t", "copyScreen"))
                        })
                    }
                    DropdownMenuItem(text = { Text("Connection details") }, onClick = { menu = false; details = true })
                    if (!desktop) {
                        DropdownMenuItem(text = { Text("Larger text") }, onClick = { app.prefs.update { it.copy(fontSize = it.fontSize + 1) } })
                        DropdownMenuItem(text = { Text("Smaller text") }, onClick = { app.prefs.update { it.copy(fontSize = it.fontSize - 1) } })
                    }
                    DropdownMenuItem(text = { Text("Disconnect", color = Err) }, onClick = {
                        menu = false
                        app.sessions.close(session.hostId)
                        activity.finish()
                    })
                }
            }
        }
        Box(Modifier.weight(1f).fillMaxWidth()) {
            AndroidView(factory = { web }, modifier = Modifier.fillMaxSize())
            Banner(phase, message, notice, prompt != null, onRetry = session::kick, modifier = Modifier.align(Alignment.TopCenter))
            if (phase.isOver) {
                Ended(phase, message, exitCode,
                    onClose = { app.sessions.close(session.hostId); activity.finish() },
                    onRetry = { app.sessions.retry(session) },
                    modifier = Modifier.align(Alignment.Center))
            }
        }
        if (ready?.viewOnly == false && !desktop && !phase.isOver) {
            KeyRow(activity)
            InputBar(activity)
        }
    }
    }

    prompt?.let { p -> PromptDialog(p, name, onSubmit = session::answer, onCancel = session::cancelPrompt) }
    if (details) DetailsDialog(session, app.sessions.deviceKey?.fingerprint) { details = false }
}

@Composable
private fun Banner(phase: Phase, message: String, notice: String?, prompting: Boolean, onRetry: () -> Unit, modifier: Modifier) {
    val text = when {
        notice != null -> notice
        prompting -> null
        phase == Phase.CONNECTING || phase == Phase.RECONNECTING -> message.ifEmpty { phase.label }.replaceFirstChar { it.uppercase() }
        phase == Phase.SUSPENDED -> "Paused"
        phase == Phase.OFFLINE -> "Cannot reach the computer. Tap to try again."
        else -> null
    } ?: return
    Surface(
        modifier = modifier.padding(top = 8.dp).then(if (phase == Phase.OFFLINE) Modifier.clickable(onClick = onRetry) else Modifier),
        shape = RoundedCornerShape(50),
        color = Panel,
    ) {
        Row(Modifier.padding(horizontal = 14.dp, vertical = 8.dp), verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(8.dp)) {
            if (notice == null && (phase == Phase.CONNECTING || phase == Phase.RECONNECTING)) {
                CircularProgressIndicator(Modifier.size(14.dp), strokeWidth = 2.dp)
            }
            Text(text, style = MaterialTheme.typography.bodySmall)
        }
    }
}

@Composable
private fun Ended(phase: Phase, message: String, exitCode: Long?, onClose: () -> Unit, onRetry: () -> Unit, modifier: Modifier) {
    val title = when {
        phase == Phase.FAILED -> "Could not connect"
        exitCode == 0L -> "The command finished"
        exitCode != null -> "The command exited with code $exitCode"
        else -> "The session ended"
    }
    Surface(modifier.padding(24.dp).widthIn(max = 360.dp), shape = RoundedCornerShape(18.dp), color = Panel) {
        Column(Modifier.padding(24.dp), horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.spacedBy(12.dp)) {
            Text(title, style = MaterialTheme.typography.titleMedium, color = if (phase == Phase.FAILED) Err else Ok)
            if (phase == Phase.FAILED && message.isNotEmpty()) Text(message, color = Muted, textAlign = TextAlign.Center, style = MaterialTheme.typography.bodySmall)
            Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                OutlinedButton(onClick = onClose) { Text("Close") }
                Button(onClick = onRetry) { Text("Connect again") }
            }
        }
    }
}

@Composable
private fun PromptDialog(prompt: SecretPrompt, hostName: String, onSubmit: (String) -> Unit, onCancel: () -> Unit) {
    var secret by remember(prompt.id) { mutableStateOf("") }
    val focus = remember { FocusRequester() }
    LaunchedEffect(prompt.id) { focus.requestFocus() }
    AlertDialog(
        onDismissRequest = {}, // an answer or Cancel, never a stray tap
        title = { Text(if (prompt.pairing) "Pair this phone" else "Password") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text(hostName, fontWeight = FontWeight.SemiBold)
                OutlinedTextField(
                    value = secret,
                    onValueChange = { secret = it },
                    label = { Text(if (prompt.pairing) "Pairing code" else "Password") },
                    singleLine = true,
                    visualTransformation = PasswordVisualTransformation(),
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Password, imeAction = ImeAction.Done),
                    keyboardActions = KeyboardActions(onDone = { if (secret.isNotEmpty()) onSubmit(secret) }),
                    modifier = Modifier.focusRequester(focus),
                )
                Text(
                    if (prompt.pairing) {
                        "This computer admits only devices it knows. Run setu service pair on it for a one-time code. Afterwards this phone joins without one."
                    } else {
                        "The password of this share. A computer that remembers devices will not ask this phone again."
                    },
                    style = MaterialTheme.typography.bodySmall,
                    color = Muted,
                )
            }
        },
        confirmButton = { TextButton(onClick = { onSubmit(secret) }, enabled = secret.isNotEmpty()) { Text("Join") } },
        dismissButton = { TextButton(onClick = onCancel) { Text("Cancel") } },
    )
}

@Composable
private fun DetailsDialog(session: TerminalSession, fingerprint: String?, onDismiss: () -> Unit) {
    val ready by session.ready.collectAsStateWithLifecycle()
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("Connection") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                val r = ready
                if (r == null) {
                    Text("Not connected yet.", color = Muted)
                } else {
                    Text("Verification code", style = MaterialTheme.typography.labelMedium, color = Muted)
                    Text(r.verification, fontFamily = FontFamily.Monospace, fontSize = 26.sp, fontWeight = FontWeight.SemiBold)
                    Text(
                        "setu share shows the same code on the computer for this connection. If the codes differ, someone is in the middle: disconnect.",
                        style = MaterialTheme.typography.bodySmall,
                        color = Muted,
                    )
                    Detail("Computer", r.hostName)
                    Detail("Command", r.command)
                    Detail("Access", if (r.viewOnly) "View only" else "Control")
                    Detail("Signed in", r.authDescription)
                    if (r.approval == "trusted") Detail("Approval", "Automatic (trusted device)")
                    Detail("Survives disconnects", if (r.resumable) "Yes" else "No (older host)")
                }
                fingerprint?.let { Detail("This device", it) }
            }
        },
        confirmButton = { TextButton(onClick = onDismiss) { Text("Done") } },
    )
}

@Composable
private fun Detail(label: String, value: String) {
    Column {
        Text(label, style = MaterialTheme.typography.labelSmall, color = Muted)
        Text(value, style = MaterialTheme.typography.bodyMedium)
    }
}

/** Keys a phone keyboard lacks, as large buttons; scrolls sideways. */
@Composable
private fun KeyRow(activity: TerminalActivity) {
    val ctrl by activity.ctrl
    Row(
        Modifier.fillMaxWidth().background(Panel).horizontalScroll(rememberScrollState())
            .padding(horizontal = 6.dp, vertical = 6.dp),
        horizontalArrangement = Arrangement.spacedBy(6.dp),
    ) {
        Key("Esc") { activity.type("\u001b") }
        Key("Tab") { activity.type("\t") }
        Key("Ctrl", active = ctrl) { activity.ctrl.value = !ctrl }
        Key("↑") { activity.type("\u001b[A") }
        Key("↓") { activity.type("\u001b[B") }
        Key("←") { activity.type("\u001b[D") }
        Key("→") { activity.type("\u001b[C") }
        Key("^C") { activity.type("\u0003") }
        Key("^D") { activity.type("\u0004") }
        Key("^Z") { activity.type("\u001a") }
        Key("^L") { activity.type("\u000c") }
        Key("^R") { activity.type("\u0012") }
        Key("⇧Tab") { activity.type("\u001b[Z") }
        Key("Home") { activity.type("\u001b[H") }
        Key("End") { activity.type("\u001b[F") }
        Key("PgUp") { activity.type("\u001b[5~") }
        Key("PgDn") { activity.type("\u001b[6~") }
        for (c in listOf("|", "~", "/", "\\", "-", "_", "*", "&", ">", "$")) Key(c) { activity.type(c) }
        Key("⌨") { activity.send(JSONObject().put("t", "focus")) }
    }
}

@Composable
private fun Key(label: String, active: Boolean = false, onClick: () -> Unit) {
    Box(
        Modifier
            .heightIn(min = 44.dp)
            .widthIn(min = 48.dp)
            .background(if (active) Accent else Color(0xFF1C2433), RoundedCornerShape(10.dp))
            .clickable(onClickLabel = label, onClick = onClick)
            .padding(horizontal = 12.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(
            label,
            color = if (active) TerminalBackground else Foreground,
            fontFamily = FontFamily.Monospace,
            fontSize = 16.sp,
            fontWeight = FontWeight.Medium,
        )
    }
}

/**
 * Typing a command with the phone's own keyboard and its comforts, then
 * Send: the text goes to the computer followed by Enter. An empty Send is
 * just Enter. Tapping the terminal still types into it directly.
 */
@Composable
private fun InputBar(activity: TerminalActivity) {
    var text by rememberSaveable { mutableStateOf("") }
    val send = {
        activity.submit(text)
        text = ""
    }
    Row(
        Modifier.fillMaxWidth().background(Panel).padding(start = 8.dp, end = 4.dp, bottom = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        OutlinedTextField(
            value = text,
            onValueChange = { text = it },
            placeholder = { Text("Type a command", color = Muted) },
            textStyle = MaterialTheme.typography.bodyLarge.copy(fontFamily = FontFamily.Monospace, color = Foreground),
            maxLines = 4,
            keyboardOptions = KeyboardOptions(
                keyboardType = KeyboardType.Ascii,
                autoCorrectEnabled = false,
                capitalization = KeyboardCapitalization.None,
                imeAction = ImeAction.Send,
            ),
            keyboardActions = KeyboardActions(onSend = { send() }),
            modifier = Modifier.weight(1f),
        )
        Button(onClick = send, modifier = Modifier.padding(start = 6.dp).heightIn(min = 52.dp)) {
            Text(if (text.isEmpty()) "Enter" else "Send")
        }
    }
}
