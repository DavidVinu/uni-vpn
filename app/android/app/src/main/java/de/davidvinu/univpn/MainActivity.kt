package de.davidvinu.univpn

import android.Manifest
import android.content.ActivityNotFoundException
import android.content.Intent
import android.content.pm.PackageManager
import android.net.VpnService
import android.os.Build
import android.os.Bundle
import android.os.SystemClock
import android.provider.Settings
import androidx.activity.ComponentActivity
import androidx.activity.compose.BackHandler
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.activity.viewModels
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import de.davidvinu.univpn.ui.App
import de.davidvinu.univpn.ui.UniVpnTheme

class MainActivity : ComponentActivity() {
    private val model: AppModel by viewModels()

    private var promptAt = 0L
    private val vpnPermission = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
        if (result.resultCode == RESULT_OK) {
            started()
        } else if (SystemClock.elapsedRealtime() - promptAt < 1500) {
            // No one can tap Cancel that fast: Android said no without asking, because another
            // app's VPN is always on or the phone's administrator forbids VPNs.
            model.vpnRefused = true
        }
    }
    private val notificationPermission = registerForActivityResult(ActivityResultContracts.RequestPermission()) {}

    /** The switch: on needs Android's one-time "connection request" prompt (as in Tailscale). */
    fun turnOn() {
        val prompt = VpnService.prepare(this)
        if (prompt == null) {
            started()
        } else {
            promptAt = SystemClock.elapsedRealtime()
            vpnPermission.launch(prompt)
        }
    }

    /** Android's VPN list: always-on and "Block connections without VPN" are set there. */
    fun openVpnSettings() {
        try {
            startActivity(Intent(Settings.ACTION_VPN_SETTINGS))
        } catch (_: ActivityNotFoundException) {
            // A phone without that page: nothing to open.
        }
    }

    /** Android's "Install unknown apps" switch for this app (ApkUpdate.askToAllow). */
    fun allowUpdates() {
        try {
            startActivity(ApkUpdate.allowIntent(this))
        } catch (_: ActivityNotFoundException) {
            // A phone without that page: the Update row's tap still walks through it.
        }
    }

    /** Then the notification permission, one system prompt after the other. */
    private fun started() {
        UniVpnService.start(this)
        if (Build.VERSION.SDK_INT >= 33 &&
            checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
        ) {
            notificationPermission.launch(Manifest.permission.POST_NOTIFICATIONS)
        }
    }

    fun turnOff() = UniVpnService.stop(this)

    /** The notification's "Update Uni VPN": straight to Android's installer. */
    private fun handle(intent: Intent?) {
        if (intent?.action != ACTION_UPDATE || intent.getStringExtra(EXTRA_KEY) != ApkUpdate.tapKey) return
        // Opened again from Recents, Android hands over the first intent again: not a new tap.
        if (intent.flags and Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY != 0) return
        // Once only, not again when the phone is turned.
        setIntent(Intent(this, MainActivity::class.java))
        model.installUpdate()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        handle(intent)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        if (savedInstanceState == null) handle(intent)
        enableEdgeToEdge()
        setContent {
            UniVpnTheme {
                val lifecycle = LocalLifecycleOwner.current.lifecycle
                LaunchedEffect(Unit) {
                    lifecycle.repeatOnLifecycle(Lifecycle.State.STARTED) { model.pollWhileVisible() }
                }
                val vpnOn by UniVpnService.isOn.collectAsState()
                BackHandler(enabled = model.stack.size > 1) { model.back() }
                App(model, vpnOn, this)
            }
        }
    }

    companion object {
        const val ACTION_UPDATE = "de.davidvinu.univpn.UPDATE"
        const val EXTRA_KEY = "key"
    }

    override fun onStart() {
        super.onStart()
        // On screen: an update waits for a tap (ApkUpdate.installUnattended).
        ApkUpdate.shown.incrementAndGet()
    }

    override fun onStop() {
        ApkUpdate.shown.decrementAndGet()
        super.onStop()
    }

    override fun onResume() {
        super.onResume()
        // On screen, Android lets the app start the VPN that its last process left on.
        UniVpnService.restore(this)
        // Back from Android's VPN settings: "Block connections without VPN" may have changed.
        UniVpnService.refresh(this)
    }
}
