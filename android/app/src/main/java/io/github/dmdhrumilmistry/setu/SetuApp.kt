package io.github.dmdhrumilmistry.setu

import android.app.Application
import androidx.lifecycle.DefaultLifecycleObserver
import androidx.lifecycle.LifecycleOwner
import androidx.lifecycle.ProcessLifecycleOwner
import io.github.dmdhrumilmistry.setu.core.HostRepository
import io.github.dmdhrumilmistry.setu.core.Prefs
import io.github.dmdhrumilmistry.setu.core.SecureStore
import io.github.dmdhrumilmistry.setu.session.Notifications
import io.github.dmdhrumilmistry.setu.session.SessionRegistry
import java.io.File
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/** The app process: storage, open sessions, lifecycle and the lock. */
class SetuApp : Application() {
    lateinit var prefs: Prefs
        private set
    lateinit var hosts: HostRepository
        private set
    lateinit var sessions: SessionRegistry
        private set

    /** The terminal that was on screen when Android stopped the app, until it is shown again. */
    private var interrupted: String? = null

    private val _locked = MutableStateFlow(false)
    /** Covered by the lock screen until biometrics or the screen lock succeed. */
    val locked: StateFlow<Boolean> = _locked.asStateFlow()

    override fun onCreate() {
        super.onCreate()
        prefs = Prefs(this)
        hosts = HostRepository(SecureStore(File(noBackupFilesDir, "vault.bin"), "setu-vault"))
        sessions = SessionRegistry(this, hosts, prefs)
        _locked.value = prefs.value.requireUnlock
        Notifications.createChannels(this)
        ProcessLifecycleOwner.get().lifecycle.addObserver(object : DefaultLifecycleObserver {
            override fun onStart(owner: LifecycleOwner) = sessions.setForeground(true)

            override fun onStop(owner: LifecycleOwner) {
                sessions.setForeground(false)
                if (prefs.value.requireUnlock) _locked.value = true
            }
        })
        sessions.watchNetwork()
        // Sessions Android stopped the app in the middle of.
        sessions.restore()
        // Read once per process: a later screen of this one is not a restart.
        interrupted = prefs.takeInterrupted()
    }

    /** The computer whose terminal to go back to, if its session was resumed. */
    fun takeInterrupted(): String? = interrupted.also { interrupted = null }?.takeIf { sessions.session(it) != null }

    fun unlocked() {
        _locked.value = false
    }
}
