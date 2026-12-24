package io.github.dmdhrumilmistry.setu

import android.app.Activity
import android.os.Bundle
import io.github.dmdhrumilmistry.setu.ui.TerminalActivity

/**
 * Debug and minified (test) builds only, for the emulator test: saves the invite in the "link"
 * extra and opens its terminal, as a user who scanned it would. It also
 * turns off Hide terminals, so the test can take screenshots.
 */
class DebugOpenActivity : Activity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val app = application as SetuApp
        app.prefs.update { it.copy(secureScreen = false) }
        val link = intent.getStringExtra("link")
        if (link != null) {
            val (host, pairing) = app.hosts.add(link, intent.getStringExtra("name") ?: "CI computer")
            pairing?.let { app.sessions.setPairingLink(host.id, it) }
            if (intent.getBooleanExtra("open", true)) startActivity(TerminalActivity.intent(this, host.id))
        }
        finish()
    }
}
