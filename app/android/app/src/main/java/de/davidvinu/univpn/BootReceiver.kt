package de.davidvinu.univpn

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent

/**
 * Turns Uni VPN back on after the phone restarted or the app was updated, when it was on
 * before: otherwise the websites stop working without the user having done anything.
 */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action != Intent.ACTION_BOOT_COMPLETED && intent.action != Intent.ACTION_MY_PACKAGE_REPLACED) return
        // Not over another app's VPN that the user turned on since (VpnService.prepare would
        // take the VPN from it): the same checks as every other way back.
        UniVpnService.restore(context)
    }
}
