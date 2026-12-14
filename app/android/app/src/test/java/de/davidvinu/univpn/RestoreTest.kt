package de.davidvinu.univpn

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class RestoreTest {
    @Test
    fun onAsLeftComesBack() {
        assertTrue(UniVpnService.shouldRestore(wanted = true, running = false, setupDone = true, prepared = true))
    }

    @Test
    fun notWhenOffRunningOrNotAllowed() {
        assertFalse(UniVpnService.shouldRestore(wanted = false, running = false, setupDone = true, prepared = true))
        assertFalse(UniVpnService.shouldRestore(wanted = true, running = true, setupDone = true, prepared = true))
        assertFalse(UniVpnService.shouldRestore(wanted = true, running = false, setupDone = false, prepared = true))
        assertFalse(UniVpnService.shouldRestore(wanted = true, running = false, setupDone = true, prepared = false))
    }
}
