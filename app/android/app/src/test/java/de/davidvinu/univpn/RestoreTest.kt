package de.davidvinu.univpn

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class RestoreTest {
    private fun no(): Boolean = throw AssertionError("asked although not needed")

    @Test
    fun onAsLeftComesBack() {
        assertTrue(UniVpnService.shouldRestore(true, false, true, { false }, { true }))
    }

    @Test
    fun notWhenOffRunningOrNotAllowed() {
        // Off, running or not set up: VpnService.prepare (which takes the VPN from another app)
        // is never called.
        assertFalse(UniVpnService.shouldRestore(false, false, true, ::no, ::no))
        assertFalse(UniVpnService.shouldRestore(true, true, true, ::no, ::no))
        assertFalse(UniVpnService.shouldRestore(true, false, false, ::no, ::no))
        assertFalse(UniVpnService.shouldRestore(true, false, true, { false }, { false }))
    }

    @Test
    fun notOverAnotherAppsVpn() {
        assertFalse(UniVpnService.shouldRestore(true, false, true, { true }, ::no))
    }
}
