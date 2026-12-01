package io.github.dmdhrumilmistry.setu.ui

import android.view.WindowManager
import androidx.biometric.BiometricManager
import androidx.biometric.BiometricManager.Authenticators.BIOMETRIC_STRONG
import androidx.biometric.BiometricManager.Authenticators.DEVICE_CREDENTIAL
import androidx.biometric.BiometricPrompt
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.darkColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.fragment.app.FragmentActivity
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import io.github.dmdhrumilmistry.setu.SetuApp
import io.github.dmdhrumilmistry.setu.session.Phase

// The web client's palette.
val TerminalBackground = Color(0xFF0B0E14)
val Panel = Color(0xFF121722)
val Foreground = Color(0xFFD8DEE9)
val Muted = Color(0xFF8B95A7)
val Accent = Color(0xFF7DD3FC)
val Ok = Color(0xFF4ADE80)
val Warn = Color(0xFFFBBF24)
val Err = Color(0xFFF87171)

@Composable
fun SetuTheme(content: @Composable () -> Unit) {
    MaterialTheme(
        colorScheme = darkColorScheme(
            primary = Accent,
            onPrimary = TerminalBackground,
            background = TerminalBackground,
            onBackground = Foreground,
            surface = TerminalBackground,
            onSurface = Foreground,
            surfaceVariant = Panel,
            onSurfaceVariant = Muted,
            surfaceContainer = Panel,
            surfaceContainerHigh = Panel,
            error = Err,
        ),
        content = content,
    )
}

val Phase.color: Color
    get() = when (this) {
        Phase.CONNECTED -> Ok
        Phase.CONNECTING, Phase.RECONNECTING -> Warn
        Phase.FAILED -> Err
        else -> Muted
    }

@Composable
fun StatusChip(phase: Phase) {
    Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(6.dp)) {
        Box(Modifier.size(8.dp).background(phase.color, CircleShape))
        Text(phase.label, style = MaterialTheme.typography.labelSmall, color = Muted)
    }
}

/**
 * Keeps the terminal screen out of screenshots, screen recordings and the
 * recents screen while Hide terminals is on (it is off by default, so
 * screenshots work). Screens without terminal output can always be captured.
 */
@Composable
fun SecureWindow(activity: FragmentActivity) {
    val app = activity.application as SetuApp
    val settings by app.prefs.settings.collectAsStateWithLifecycle()
    LaunchedEffect(settings.secureScreen) {
        if (settings.secureScreen) {
            activity.window.setFlags(WindowManager.LayoutParams.FLAG_SECURE, WindowManager.LayoutParams.FLAG_SECURE)
        } else {
            activity.window.clearFlags(WindowManager.LayoutParams.FLAG_SECURE)
        }
    }
}

/** Shows [content], or the lock screen while the app is locked. */
@Composable
fun Locked(activity: FragmentActivity, content: @Composable () -> Unit) {
    val app = activity.application as SetuApp
    val locked by app.locked.collectAsStateWithLifecycle()
    if (!locked) {
        content()
        return
    }
    LaunchedEffect(Unit) { authenticate(activity, "Unlock setu") { app.unlocked() } }
    Column(
        Modifier.fillMaxSize().background(TerminalBackground).padding(32.dp),
        verticalArrangement = Arrangement.Center,
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Text("setu is locked", style = MaterialTheme.typography.titleLarge)
        Text(
            "Your terminals stay connected while the app is locked.",
            color = Muted,
            textAlign = TextAlign.Center,
            modifier = Modifier.padding(vertical = 12.dp),
        )
        Button(onClick = { authenticate(activity, "Unlock setu") { app.unlocked() } }) { Text("Unlock") }
    }
}

const val AUTHENTICATORS = BIOMETRIC_STRONG or DEVICE_CREDENTIAL

/** Whether this phone can lock the app: it needs a screen lock. */
fun canLock(activity: FragmentActivity): Boolean =
    BiometricManager.from(activity).canAuthenticate(AUTHENTICATORS) == BiometricManager.BIOMETRIC_SUCCESS

/** Asks for biometrics or the screen lock, and calls [onSuccess] when given. */
fun authenticate(activity: FragmentActivity, title: String, onSuccess: () -> Unit) {
    if (!canLock(activity)) {
        onSuccess() // no screen lock set: there is nothing to check against
        return
    }
    val prompt = BiometricPrompt(
        activity,
        ContextCompat.getMainExecutor(activity),
        object : BiometricPrompt.AuthenticationCallback() {
            override fun onAuthenticationSucceeded(result: BiometricPrompt.AuthenticationResult) = onSuccess()
        },
    )
    prompt.authenticate(
        BiometricPrompt.PromptInfo.Builder()
            .setTitle(title)
            .setAllowedAuthenticators(AUTHENTICATORS)
            .build(),
    )
}
