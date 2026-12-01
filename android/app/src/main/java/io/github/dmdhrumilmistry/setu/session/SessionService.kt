package io.github.dmdhrumilmistry.setu.session

import android.Manifest
import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.content.pm.ServiceInfo
import android.os.IBinder
import android.os.PowerManager
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.core.app.ServiceCompat
import androidx.core.content.ContextCompat
import io.github.dmdhrumilmistry.setu.R
import io.github.dmdhrumilmistry.setu.SetuApp
import io.github.dmdhrumilmistry.setu.ui.MainActivity
import io.github.dmdhrumilmistry.setu.ui.TerminalActivity

/**
 * Keeps the app running while terminals are open, with a notification that
 * says so (Android's rule for working in the background). With "Stay
 * connected with the screen off" on, it also holds a partial wake lock, so
 * the connection keeps answering while the phone sleeps.
 */
class SessionService : Service() {
    private var wakeLock: PowerManager.WakeLock? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val app = application as SetuApp
        if (intent?.action == ACTION_DISCONNECT_ALL) {
            app.sessions.closeAll()
        }
        val count = app.sessions.sessions.value.values.count { !it.phase.value.isOver }
        if (count == 0) {
            stop()
            return START_NOT_STICKY
        }
        ServiceCompat.startForeground(
            this, NOTIFICATION_ID, Notifications.ongoing(this, count),
            ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE,
        )
        holdWakeLock(app.prefs.value.stayConnected)
        // If Android stops the process, it restarts the service, and the app
        // resumes the kept sessions.
        return START_STICKY
    }

    private fun holdWakeLock(on: Boolean) {
        if (!on) {
            wakeLock?.let { if (it.isHeld) it.release() }
            wakeLock = null
            return
        }
        val lock = wakeLock ?: getSystemService(PowerManager::class.java)
            .newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "setu:terminals")
            .also { it.setReferenceCounted(false); wakeLock = it }
        // Renewed whenever the service is updated; the timeout is a backstop.
        lock.acquire(WAKE_LOCK_MS)
    }

    private fun stop() {
        holdWakeLock(false)
        ServiceCompat.stopForeground(this, ServiceCompat.STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    override fun onDestroy() {
        holdWakeLock(false)
        super.onDestroy()
    }

    companion object {
        const val ACTION_DISCONNECT_ALL = "io.github.dmdhrumilmistry.setu.DISCONNECT_ALL"
        private const val NOTIFICATION_ID = 1
        private const val WAKE_LOCK_MS = 60 * 60 * 1000L

        /** Starts, updates or stops the service for this many live terminals. */
        fun update(context: Context, live: Int) {
            val intent = Intent(context, SessionService::class.java)
            if (live == 0) {
                context.stopService(intent)
                return
            }
            try {
                ContextCompat.startForegroundService(context, intent)
            } catch (_: Exception) {
                // Android refuses to start it from the background (the app was
                // restarted without the user): the terminals still resume, and
                // the service starts the next time the app is opened.
            }
        }
    }
}

/** The app's notifications. None carries terminal output: they show on the lock screen. */
object Notifications {
    private const val SESSIONS = "sessions"
    private const val ALERTS = "alerts"

    fun createChannels(context: Context) {
        val nm = context.getSystemService(NotificationManager::class.java)
        nm.createNotificationChannel(
            NotificationChannel(SESSIONS, context.getString(R.string.channel_sessions), NotificationManager.IMPORTANCE_LOW)
                .apply { description = context.getString(R.string.channel_sessions_desc); setShowBadge(false) },
        )
        nm.createNotificationChannel(
            NotificationChannel(ALERTS, context.getString(R.string.channel_alerts), NotificationManager.IMPORTANCE_DEFAULT)
                .apply { description = context.getString(R.string.channel_alerts_desc) },
        )
    }

    fun ongoing(context: Context, count: Int): Notification {
        val open = PendingIntent.getActivity(
            context, 0, Intent(context, MainActivity::class.java),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        val disconnect = PendingIntent.getService(
            context, 1, Intent(context, SessionService::class.java).setAction(SessionService.ACTION_DISCONNECT_ALL),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        val text = if (count == 1) "1 terminal connected" else "$count terminals connected"
        return NotificationCompat.Builder(context, SESSIONS)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle("setu")
            .setContentText(text)
            .setContentIntent(open)
            .setOngoing(true)
            .setSilent(true)
            .setVisibility(NotificationCompat.VISIBILITY_PUBLIC)
            .setForegroundServiceBehavior(NotificationCompat.FOREGROUND_SERVICE_IMMEDIATE)
            .addAction(0, "Disconnect all", disconnect)
            .build()
    }

    fun alert(context: Context, hostId: String, title: String, text: String) {
        if (ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) return
        val open = PendingIntent.getActivity(
            context, hostId.hashCode(), TerminalActivity.intent(context, hostId),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        val n = NotificationCompat.Builder(context, ALERTS)
            .setSmallIcon(R.drawable.ic_notification)
            .setContentTitle(title)
            .setContentText(text)
            .setContentIntent(open)
            .setAutoCancel(true)
            .setGroup(hostId)
            .build()
        NotificationManagerCompat.from(context).notify(hostId.hashCode(), n)
    }
}
