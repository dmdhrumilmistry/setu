package io.github.dmdhrumilmistry.setu.ui

import android.Manifest
import android.content.ClipboardManager
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.Settings as AndroidSettings
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.text.input.KeyboardType
import androidx.fragment.app.FragmentActivity
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import io.github.dmdhrumilmistry.setu.BuildConfig
import io.github.dmdhrumilmistry.setu.R
import io.github.dmdhrumilmistry.setu.SetuApp
import io.github.dmdhrumilmistry.setu.core.Host
import io.github.dmdhrumilmistry.setu.session.TerminalSession
import kotlinx.coroutines.flow.MutableStateFlow
import setukit.Setukit

/** The saved computers, adding one, and settings. */
class MainActivity : FragmentActivity() {
    /** An invite shared to the app ("Share" from the camera or a browser). */
    private val shared = MutableStateFlow<String?>(null)

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        take(intent)
        setContent {
            // No terminal output here, so screenshots are allowed (Hide
            // terminals applies to the terminal screen).
            SetuTheme {
                Locked(this) { Main(this, shared) }
            }
        }
        val back = (application as SetuApp).takeInterrupted()
        if (back != null && intent?.action != Intent.ACTION_SEND) startActivity(TerminalActivity.intent(this, back))
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        take(intent)
    }

    private fun take(i: Intent?) {
        if (i?.action == Intent.ACTION_SEND) shared.value = i.getStringExtra(Intent.EXTRA_TEXT)
    }
}

private sealed interface Screen {
    data object Hosts : Screen
    data class Add(val link: String = "") : Screen
    data object Settings : Screen
}

@Composable
private fun Main(activity: FragmentActivity, shared: MutableStateFlow<String?>) {
    var screen by remember { mutableStateOf<Screen>(Screen.Hosts) }
    val incoming by shared.collectAsStateWithLifecycle()
    LaunchedEffect(incoming) {
        incoming?.let {
            screen = Screen.Add(it) // shown, and saved only if the user taps Add
            shared.value = null
        }
    }
    BackHandler(enabled = screen != Screen.Hosts) { screen = Screen.Hosts }
    when (val s = screen) {
        Screen.Hosts -> HostsScreen(activity, onAdd = { screen = Screen.Add() }, onSettings = { screen = Screen.Settings })
        is Screen.Add -> AddScreen(activity, s.link, onDone = { screen = Screen.Hosts })
        Screen.Settings -> SettingsScreen(activity, onBack = { screen = Screen.Hosts })
    }
}

/** Opens a host's terminal, asking once for permission to show its notification. */
@Composable
private fun rememberOpenTerminal(activity: FragmentActivity): (String) -> Unit {
    var pending by remember { mutableStateOf<String?>(null) }
    val ask = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) {
        pending?.let { activity.startActivity(TerminalActivity.intent(activity, it)) }
        pending = null
    }
    return { id ->
        val sp = activity.getSharedPreferences("ui", 0)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU && !sp.getBoolean("askedNotifications", false)) {
            sp.edit().putBoolean("askedNotifications", true).apply()
            pending = id
            ask.launch(Manifest.permission.POST_NOTIFICATIONS)
        } else {
            activity.startActivity(TerminalActivity.intent(activity, id))
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun HostsScreen(activity: FragmentActivity, onAdd: () -> Unit, onSettings: () -> Unit) {
    val app = activity.application as SetuApp
    val hosts by app.hosts.hosts.collectAsStateWithLifecycle()
    val sessions by app.sessions.sessions.collectAsStateWithLifecycle()
    val open = rememberOpenTerminal(activity)
    var renaming by remember { mutableStateOf<Host?>(null) }
    var removing by remember { mutableStateOf<Host?>(null) }
    var menu by remember { mutableStateOf(false) }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("setu") },
                actions = {
                    IconButton(onClick = onAdd) { Icon(painterResource(R.drawable.ic_add), "Add computer") }
                    Box {
                        IconButton(onClick = { menu = true }) { Icon(painterResource(R.drawable.ic_more), "More") }
                        DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                            DropdownMenuItem(text = { Text("Settings") }, onClick = { menu = false; onSettings() })
                        }
                    }
                },
            )
        },
    ) { padding ->
        if (hosts.isEmpty()) {
            Column(
                Modifier.fillMaxSize().padding(padding).padding(32.dp),
                verticalArrangement = Arrangement.Center,
                horizontalAlignment = Alignment.CenterHorizontally,
            ) {
                Text("No computers yet", style = MaterialTheme.typography.titleLarge)
                Text(
                    "On your computer, run setu share (or setu service link for the always-on service), then scan the QR code it shows.",
                    color = Muted,
                    modifier = Modifier.padding(vertical = 12.dp),
                )
                Button(onClick = onAdd) { Text("Add a computer") }
            }
            return@Scaffold
        }
        LazyColumn(Modifier.fillMaxSize().padding(padding)) {
            app.sessions.deviceKeyError?.let { err ->
                item { Text("No device key: hosts cannot remember this phone. $err", color = Warn, modifier = Modifier.padding(16.dp)) }
            }
            items(hosts, key = { it.id }) { host ->
                HostRow(host, sessions[host.id], onOpen = { open(host.id) }, onRename = { renaming = host },
                    onDisconnect = { app.sessions.close(host.id) }, onRemove = { removing = host })
                HorizontalDivider(color = Panel)
            }
        }
    }

    renaming?.let { h ->
        var name by remember(h.id) { mutableStateOf(h.name) }
        AlertDialog(
            onDismissRequest = { renaming = null },
            title = { Text("Rename") },
            text = { OutlinedTextField(name, { name = it }, singleLine = true, label = { Text("Name") }) },
            confirmButton = { TextButton(onClick = { app.sessions.rename(h.id, name); renaming = null }) { Text("Save") } },
            dismissButton = { TextButton(onClick = { renaming = null }) { Text("Cancel") } },
        )
    }
    removing?.let { h ->
        AlertDialog(
            onDismissRequest = { removing = null },
            title = { Text("Remove ${h.name}?") },
            text = { Text("This disconnects it and deletes its invite link from this phone. The command keeps running on the computer.") },
            confirmButton = { TextButton(onClick = { app.sessions.forget(h.id); removing = null }) { Text("Remove", color = Err) } },
            dismissButton = { TextButton(onClick = { removing = null }) { Text("Cancel") } },
        )
    }
}

@Composable
private fun HostRow(
    host: Host,
    session: TerminalSession?,
    onOpen: () -> Unit,
    onRename: () -> Unit,
    onDisconnect: () -> Unit,
    onRemove: () -> Unit,
) {
    var menu by remember { mutableStateOf(false) }
    val subtitle = when {
        host.hostName != null && host.command != null -> "${host.hostName} · ${host.command}"
        host.hostName != null -> host.hostName
        else -> "Not connected yet"
    }
    ListItem(
        modifier = Modifier.clickable(onClick = onOpen),
        colors = ListItemDefaults.colors(containerColor = TerminalBackground),
        headlineContent = { Text(host.name) },
        supportingContent = { Text(subtitle, maxLines = 1, overflow = TextOverflow.Ellipsis, color = Muted) },
        trailingContent = {
            Row(verticalAlignment = Alignment.CenterVertically) {
                if (session != null) {
                    val phase by session.phase.collectAsStateWithLifecycle()
                    val unseen by session.unseen.collectAsStateWithLifecycle()
                    Column(horizontalAlignment = Alignment.End) {
                        StatusChip(phase)
                        if (unseen) Text("new output", style = MaterialTheme.typography.labelSmall, color = Accent)
                    }
                }
                Box {
                    IconButton(onClick = { menu = true }) { Icon(painterResource(R.drawable.ic_more), "Options for ${host.name}") }
                    DropdownMenu(expanded = menu, onDismissRequest = { menu = false }) {
                        DropdownMenuItem(text = { Text("Rename") }, onClick = { menu = false; onRename() })
                        if (session != null) DropdownMenuItem(text = { Text("Disconnect") }, onClick = { menu = false; onDisconnect() })
                        DropdownMenuItem(text = { Text("Remove", color = Err) }, onClick = { menu = false; onRemove() })
                    }
                }
            }
        },
    )
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun AddScreen(activity: FragmentActivity, initial: String, onDone: () -> Unit) {
    val app = activity.application as SetuApp
    val context = LocalContext.current
    val open = rememberOpenTerminal(activity)
    var link by rememberSaveable { mutableStateOf(initial) }
    var name by rememberSaveable { mutableStateOf("") }
    var error by remember { mutableStateOf<String?>(null) }
    var scanning by remember { mutableStateOf(false) }

    fun add() {
        try {
            val (host, pairing) = app.hosts.add(link, name)
            pairing?.let { app.sessions.setPairingLink(host.id, it) }
            onDone()
            open(host.id)
        } catch (e: Exception) {
            error = e.message ?: "Not a setu invite link."
        }
    }

    if (scanning) {
        ScanScreen(onCode = { scanning = false; link = it; add() }, onCancel = { scanning = false })
        BackHandler { scanning = false }
        return
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("Add computer") },
                navigationIcon = { IconButton(onClick = onDone) { Icon(painterResource(R.drawable.ic_back), "Back") } },
            )
        },
    ) { padding ->
        Column(
            Modifier.fillMaxSize().padding(padding).padding(16.dp).verticalScroll(rememberScrollState()),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            OutlinedTextField(
                value = link,
                onValueChange = { link = it; error = null },
                label = { Text("Invite link") },
                placeholder = { Text("https://…/#k=…") },
                minLines = 2,
                maxLines = 4,
                textStyle = MaterialTheme.typography.bodySmall.copy(fontFamily = FontFamily.Monospace),
                keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Uri),
                modifier = Modifier.fillMaxWidth(),
            )
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                OutlinedButton(onClick = { scanning = true }) { Text("Scan QR code") }
                OutlinedButton(onClick = {
                    val cm = context.getSystemService(ClipboardManager::class.java)
                    cm?.primaryClip?.takeIf { it.itemCount > 0 }?.getItemAt(0)?.coerceToText(context)?.let {
                        link = it.toString()
                        error = null
                    }
                }) { Text("Paste") }
            }
            Text(
                "Run setu share on your computer (or setu service link for the always-on service) and scan the QR code it shows. The link is the key to that terminal: setu keeps it encrypted on this phone only.",
                style = MaterialTheme.typography.bodySmall,
                color = Muted,
            )
            OutlinedTextField(name, { name = it }, label = { Text("Name (optional)") }, singleLine = true, modifier = Modifier.fillMaxWidth())
            error?.let { Text(it, color = Err) }
            Button(onClick = ::add, enabled = link.isNotBlank(), modifier = Modifier.fillMaxWidth()) { Text("Add") }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun SettingsScreen(activity: FragmentActivity, onBack: () -> Unit) {
    val app = activity.application as SetuApp
    val settings by app.prefs.settings.collectAsStateWithLifecycle()
    var confirmReset by remember { mutableStateOf(false) }
    var confirmRemoveAll by remember { mutableStateOf(false) }
    var keyVersion by remember { mutableStateOf(0) }
    val key = remember(keyVersion) { app.sessions.deviceKey }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text("Settings") },
                navigationIcon = { IconButton(onClick = onBack) { Icon(painterResource(R.drawable.ic_back), "Back") } },
            )
        },
    ) { padding ->
        Column(Modifier.fillMaxSize().padding(padding).verticalScroll(rememberScrollState())) {
            Section("Privacy")
            Toggle(
                "Require unlock",
                if (canLock(activity)) "Ask for your fingerprint, face or screen lock when setu opens or comes back." else "Set a screen lock on this phone to use this.",
                settings.requireUnlock,
                enabled = canLock(activity) || settings.requireUnlock,
            ) { on ->
                // Turned on only after proving the user can unlock it.
                if (on) authenticate(activity, "Require unlock for setu") { app.prefs.update { it.copy(requireUnlock = true) } }
                else app.prefs.update { it.copy(requireUnlock = false) }
            }
            Toggle("Hide terminals", "Keep terminals out of screenshots, screen recordings and the recent apps screen.", settings.secureScreen) { on ->
                app.prefs.update { it.copy(secureScreen = on) }
            }

            Section("In the background")
            Toggle(
                "Stay connected with the screen off",
                "Keeps the phone awake enough for open terminals to stay connected. Uses more battery; without it they reconnect when you return.",
                settings.stayConnected,
            ) { on -> app.prefs.update { it.copy(stayConnected = on) }; app.sessions.updateService() }
            Toggle("Alerts", "Tell me when a command finishes, the terminal rings its bell, or a session needs me.", settings.alerts) { on ->
                app.prefs.update { it.copy(alerts = on) }
            }
            TextButton(
                onClick = {
                    activity.startActivity(Intent(AndroidSettings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS))
                },
                modifier = Modifier.padding(horizontal = 8.dp),
            ) { Text("Battery optimization settings") }
            Text(
                "Some phones stop background apps aggressively. If terminals disconnect with the screen off, set setu to Unrestricted there.",
                style = MaterialTheme.typography.bodySmall,
                color = Muted,
                modifier = Modifier.padding(horizontal = 16.dp),
            )

            Section("Terminal")
            Row(Modifier.padding(horizontal = 16.dp), verticalAlignment = Alignment.CenterVertically) {
                Text("Text size: ${settings.fontSize}", Modifier.weight(1f))
                TextButton(onClick = { app.prefs.update { it.copy(fontSize = it.fontSize - 1) } }) { Text("A−") }
                TextButton(onClick = { app.prefs.update { it.copy(fontSize = it.fontSize + 1) } }) { Text("A+") }
            }
            Toggle("Keep the screen on", "While a terminal is open.", settings.keepScreenOn) { on ->
                app.prefs.update { it.copy(keepScreenOn = on) }
            }

            Section("This device")
            if (key != null) {
                Text(key.fingerprint, fontFamily = FontFamily.Monospace, modifier = Modifier.padding(horizontal = 16.dp))
                Text("Kept in: ${key.protection}", color = Muted, modifier = Modifier.padding(horizontal = 16.dp, vertical = 4.dp))
                TextButton(
                    onClick = {
                        activity.getSystemService(ClipboardManager::class.java)
                            ?.setPrimaryClip(android.content.ClipData.newPlainText("setu device key", key.fingerprint))
                    },
                    modifier = Modifier.padding(horizontal = 8.dp),
                ) { Text("Copy fingerprint") }
            } else {
                Text(app.sessions.deviceKeyError ?: "No device key", color = Err, modifier = Modifier.padding(horizontal = 16.dp))
            }
            Text(
                "Computers recognise this phone by its key, which cannot leave the phone's secure hardware. To approve it without asking: setu share --trust-device <fingerprint>.",
                style = MaterialTheme.typography.bodySmall,
                color = Muted,
                modifier = Modifier.padding(horizontal = 16.dp),
            )
            TextButton(onClick = { confirmReset = true }, modifier = Modifier.padding(horizontal = 8.dp)) { Text("Make a new device key", color = Err) }
            TextButton(onClick = { confirmRemoveAll = true }, modifier = Modifier.padding(horizontal = 8.dp)) { Text("Remove all computers", color = Err) }

            Section("About")
            Text("Version ${BuildConfig.VERSION_NAME} · protocol ${Setukit.protocolVersion()}", color = Muted, modifier = Modifier.padding(horizontal = 16.dp))
            TextButton(
                onClick = { activity.startActivity(Intent(Intent.ACTION_VIEW, Uri.parse("https://dmdhrumilmistry.github.io/setu/docs/android.html"))) },
                modifier = Modifier.padding(horizontal = 8.dp),
            ) { Text("How the app works") }
            Spacer(Modifier.padding(16.dp))
        }
    }

    if (confirmReset) {
        AlertDialog(
            onDismissRequest = { confirmReset = false },
            title = { Text("Make a new device key?") },
            text = { Text("Open terminals disconnect, and every computer will treat this phone as new: you will need the password or a pairing code again.") },
            confirmButton = {
                TextButton(onClick = { app.sessions.resetDeviceKey(); keyVersion++; confirmReset = false }) { Text("New key", color = Err) }
            },
            dismissButton = { TextButton(onClick = { confirmReset = false }) { Text("Cancel") } },
        )
    }
    if (confirmRemoveAll) {
        AlertDialog(
            onDismissRequest = { confirmRemoveAll = false },
            title = { Text("Remove all computers?") },
            text = { Text("This disconnects every terminal and deletes all invite links from this phone.") },
            confirmButton = {
                TextButton(onClick = {
                    for (h in app.hosts.hosts.value) app.sessions.forget(h.id)
                    confirmRemoveAll = false
                }) { Text("Remove all", color = Err) }
            },
            dismissButton = { TextButton(onClick = { confirmRemoveAll = false }) { Text("Cancel") } },
        )
    }
}

@Composable
private fun Section(title: String) {
    Text(
        title,
        style = MaterialTheme.typography.labelLarge,
        color = Accent,
        modifier = Modifier.padding(start = 16.dp, end = 16.dp, top = 24.dp, bottom = 8.dp),
    )
}

@Composable
private fun Toggle(title: String, detail: String, checked: Boolean, enabled: Boolean = true, onChange: (Boolean) -> Unit) {
    ListItem(
        colors = ListItemDefaults.colors(containerColor = TerminalBackground),
        headlineContent = { Text(title) },
        supportingContent = { Text(detail, color = Muted) },
        trailingContent = { Switch(checked = checked, onCheckedChange = onChange, enabled = enabled) },
    )
}
