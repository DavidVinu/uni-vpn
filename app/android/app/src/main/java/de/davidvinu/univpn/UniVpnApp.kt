package de.davidvinu.univpn

import android.app.Application
import android.app.NotificationChannel
import android.app.NotificationManager

class UniVpnApp : Application() {
    lateinit var core: Core
        private set

    override fun onCreate() {
        super.onCreate()
        core = Core(this)
        getSystemService(NotificationManager::class.java).createNotificationChannel(
            NotificationChannel(UniVpnService.CHANNEL, getString(R.string.channel), NotificationManager.IMPORTANCE_LOW)
                .apply { setShowBadge(false) },
        )
        // A process that ended without onDestroy (force-stop, crash) left the widget "on". The
        // tile redraws itself when the panel opens.
        VpnWidget.update(this)
        UniVpnService.restore(this)
    }
}

val android.content.Context.core: Core get() = (applicationContext as UniVpnApp).core
