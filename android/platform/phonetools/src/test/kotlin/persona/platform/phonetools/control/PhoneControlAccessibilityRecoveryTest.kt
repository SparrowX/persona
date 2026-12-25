package persona.platform.phonetools.control

import android.Manifest
import android.app.Application
import android.content.ComponentName
import android.content.Context
import android.provider.Settings
import androidx.test.core.app.ApplicationProvider
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import persona.core.contracts.HubScope

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class PhoneControlAccessibilityRecoveryTest {
    private lateinit var context: Context
    private lateinit var own: String
    private val thirdParty = "com.other.app/.HelperService"

    private var nowMs = 1_000_000L
    private var processStartMs = 1_000_000L
    private var lastUpdateMs = 0L

    @Before
    fun setUp() {
        context = ApplicationProvider.getApplicationContext()
        own = ComponentName(context, PhoneControlAccessibilityService::class.java).flattenToString()
        PhoneControlAccessibilityRecovery.resetForTest(context)
        PrivacySafePauseStore.resetForTest(context)
        nowMs = 1_000_000L
        processStartMs = 1_000_000L
        lastUpdateMs = 0L
        PhoneControlAccessibilityRecovery.nowSource = { nowMs }
        PhoneControlAccessibilityRecovery.processStartSource = { processStartMs }
        PhoneControlAccessibilityRecovery.lastUpdateSource = { lastUpdateMs }
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "",
        )
        Settings.Secure.putInt(context.contentResolver, Settings.Secure.ACCESSIBILITY_ENABLED, 0)
    }

    @After
    fun tearDown() {
        PhoneControlAccessibilityRecovery.resetForTest(context)
        PrivacySafePauseStore.resetForTest(context)
    }

    private fun grantWriteSecureSettings() {
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
    }

    private fun enabledList(): String =
        Settings.Secure.getString(context.contentResolver, Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES).orEmpty()

    private fun markWanted() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
    }

    private fun setMaster(enabled: Boolean) {
        PhoneControlAccessibilityRecovery.setMasterSwitch(context, enabled)
    }

    // ---- basic intent / persistence ----

    @Test
    fun freshInstallNeverWantedDoesNotRecoverOrWrite() {
        val outcome = PhoneControlAccessibilityRecovery.recover(context, masterEnabled = true)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.NotWanted, outcome)
        assertEquals("", enabledList())
    }

    @Test
    fun serviceConnectedMarksWantedAndRecoverRestoresKeepingOtherServices() {
        grantWriteSecureSettings()
        setMaster(true)
        markWanted()
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Restored, outcome)
        val entries = enabledList().split(':')
        assertTrue(entries.contains(own))
        assertTrue(entries.contains(thirdParty))
        assertEquals(1, Settings.Secure.getInt(context.contentResolver, Settings.Secure.ACCESSIBILITY_ENABLED, 0))
    }

    @Test
    fun alreadyEnabledIsReportedWithoutRewrite() {
        setMaster(true)
        markWanted()
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "$thirdParty:$own",
        )

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.AlreadyEnabled, outcome)
        assertEquals("$thirdParty:$own", enabledList())
    }

    @Test
    fun wantedWithoutPermissionFailsAndDoesNotWrite() {
        setMaster(true)
        markWanted()

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.RestoreFailed, outcome)
        assertEquals("", enabledList())
    }

    @Test
    fun wantedWithPermissionRestoresAndEnablesAccessibilityMasterSwitch() {
        grantWriteSecureSettings()
        setMaster(true)
        markWanted()

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Restored, outcome)
        assertEquals(1, Settings.Secure.getInt(context.contentResolver, Settings.Secure.ACCESSIBILITY_ENABLED, 0))
    }

    // ---- master switch gating (review point 2) ----

    @Test
    fun masterSwitchOffBlocksRestoreAndReminderEvenWhenWanted() {
        grantWriteSecureSettings()
        setMaster(false)
        markWanted()

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.MasterDisabled, outcome)
        assertEquals("", enabledList())
        assertFalse(PhoneControlAccessibilityRecovery.reminderNeeded(context))
    }

    @Test
    fun masterSwitchOffDoesNotRecordUserDisableOnSystemRemoval() {
        setMaster(false)
        markWanted()
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun masterSwitchTurnedBackOnRecoversWantedService() {
        grantWriteSecureSettings()
        setMaster(false)
        markWanted()
        assertEquals(
            PhoneControlAccessibilityRecovery.Outcome.MasterDisabled,
            PhoneControlAccessibilityRecovery.recover(context),
        )

        setMaster(true)
        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Restored, outcome)
        assertTrue(enabledList().split(':').contains(own))
    }

    @Test
    fun unknownMasterSwitchDoesNotDefaultToEnabled() {
        grantWriteSecureSettings()
        markWanted()

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.MasterUnknown, outcome)
        assertEquals("", enabledList())
        assertFalse(PhoneControlAccessibilityRecovery.reminderNeeded(context))
    }

    @Test
    fun explicitMasterEnabledArgumentIsUsedWithoutStoredMirror() {
        grantWriteSecureSettings()
        markWanted()

        val outcome = PhoneControlAccessibilityRecovery.recover(context, masterEnabled = true)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Restored, outcome)
    }

    // ---- startup/update window (review point 3) ----

    @Test
    fun removalInsideProcessStartupWindowKeepsWantedAndRecovers() {
        grantWriteSecureSettings()
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 5_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals("$thirdParty:$own", enabledList())
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.AlreadyEnabled, PhoneControlAccessibilityRecovery.recover(context))
    }

    @Test
    fun removalInsideUpdateWindowKeepsWantedAndRecovers() {
        grantWriteSecureSettings()
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 10_000_000L
        lastUpdateMs = nowMs - 10_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals("$thirdParty:$own", enabledList())
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.AlreadyEnabled, PhoneControlAccessibilityRecovery.recover(context))
    }

    @Test
    fun unbindInsideStartupWindowKeepsWanted() {
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 5_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onServiceUnbound(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun removalOutsideWindowMarksDisabledByUserAndRecoverySkips() {
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 10_000_000L
        lastUpdateMs = 0L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.DisabledByUser, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals(
            PhoneControlAccessibilityRecovery.Outcome.DisabledByUser,
            PhoneControlAccessibilityRecovery.recover(context),
        )
    }

    @Test
    fun unbindOutsideWindowWithComponentGoneMarksDisabledByUser() {
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 10_000_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onServiceUnbound(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.DisabledByUser, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun unbindWhileStillListedKeepsWantedRegardlessOfWindow() {
        setMaster(true)
        markWanted()
        processStartMs = nowMs - 10_000_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            own,
        )

        PhoneControlAccessibilityRecovery.onServiceUnbound(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    // ---- safe pause ----

    @Test
    fun safePausePausedBlocksRecoveryAndDoesNotChangeIntent() {
        setMaster(true)
        markWanted()
        PrivacySafePauseStore.setPaused(context, paused = true)

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.Paused, outcome)
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals("", enabledList())
    }

    @Test
    fun listRemovalDuringSafePauseDoesNotMarkDisabledByUser() {
        setMaster(true)
        markWanted()
        PrivacySafePauseStore.setPaused(context, paused = true)
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    // ---- legacy migration ----

    @Test
    fun legacyMasterSwitchOnMigratesOnceAndThenRecovers() {
        val first = PhoneControlAccessibilityRecovery.recover(
            context,
            masterEnabled = true,
            legacyMasterEnabled = true,
        )
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.RestoreFailed, first)
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))

        val second = PhoneControlAccessibilityRecovery.recover(context, masterEnabled = false)
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.MasterDisabled, second)
    }

    @Test
    fun legacyMasterSwitchOffDoesNotMigrate() {
        val outcome = PhoneControlAccessibilityRecovery.recover(context, masterEnabled = false)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.MasterDisabled, outcome)
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Unknown, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun legacyMigrationRunsOnlyOnceEvenWhenMasterLaterFalse() {
        assertTrue(PhoneControlAccessibilityRecovery.migrateFromLegacy(context, true))
        assertFalse(PhoneControlAccessibilityRecovery.migrateFromLegacy(context, false))
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun mergeComponentPreservesOrderAndDeduplicates() {
        val merged = PhoneControlAccessibilityRecovery.mergeComponent(
            "$thirdParty:$own:$thirdParty",
            own,
        )
        assertEquals("$thirdParty:$own", merged)
    }

    // ---- pairing teardown (review of #40470) ----

    @Test
    fun unpairingScopeClearsItsMirrorAndIntentAndStopsRecovery() {
        grantWriteSecureSettings()
        val scope = HubScope("hub-a", "gen-1")
        PhoneControlAccessibilityRecovery.bindPairing(context, scope)
        setMaster(true)
        markWanted()
        Settings.Secure.putString(context.contentResolver, Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES, thirdParty)

        // Disconnecting the only pairing takes the "all pairings erased" path (ConnectionRuntime.cleanupLocked).
        PhoneControlAccessibilityRecovery.onPairingClosed(context, null)

        assertNull(PhoneControlAccessibilityRecovery.masterSwitch(context))
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Unknown, PhoneControlAccessibilityRecovery.intent(context))
        assertFalse(PhoneControlAccessibilityRecovery.reminderNeeded(context))
        val outcome = PhoneControlAccessibilityRecovery.recover(context, masterEnabled = true)
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.NotWanted, outcome)
        assertFalse(enabledList().split(':').contains(own))
    }

    @Test
    fun deletingTheActiveGroupWhileAnotherPairingRemainsClearsMasterButKeepsDeviceIntent() {
        val active = HubScope("hub-a", "gen-1")
        val other = HubScope("hub-b", "gen-2")
        PhoneControlAccessibilityRecovery.bindPairing(context, active)
        setMaster(true)
        markWanted()

        // The active group's scope is erased while another pairing stays paired.
        PhoneControlAccessibilityRecovery.onPairingClosed(context, active)
        PhoneControlAccessibilityRecovery.bindPairing(context, other)

        assertNull(PhoneControlAccessibilityRecovery.masterSwitch(context))
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        // The surviving pairing's runtime has not read its own switch yet: no restore or reminder.
        assertEquals(
            PhoneControlAccessibilityRecovery.Outcome.MasterUnknown,
            PhoneControlAccessibilityRecovery.recover(context),
        )
        assertFalse(PhoneControlAccessibilityRecovery.reminderNeeded(context))
    }

    @Test
    fun closingAnotherPairingDoesNotClearActivePairingMirror() {
        val active = HubScope("hub-a", "gen-1")
        val other = HubScope("hub-b", "gen-2")
        PhoneControlAccessibilityRecovery.bindPairing(context, active)
        setMaster(true)
        markWanted()

        PhoneControlAccessibilityRecovery.onPairingClosed(context, other)

        assertEquals(true, PhoneControlAccessibilityRecovery.masterSwitch(context))
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun staleRuntimeWriteAfterUnpairIsIgnoredAndCannotRestore() {
        grantWriteSecureSettings()
        val scope = HubScope("hub-a", "gen-1")
        PhoneControlAccessibilityRecovery.bindPairing(context, scope)
        setMaster(true)
        markWanted()
        // Disconnecting the only pairing goes through the all-pairings-erased path.
        PhoneControlAccessibilityRecovery.onPairingClosed(context, null)

        // The pairing-scoped settings DataStore can still emit a late write while its runtime is closing.
        PhoneControlAccessibilityRecovery.setMasterSwitch(context, true, owner = scope)

        assertNull(PhoneControlAccessibilityRecovery.masterSwitch(context))
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Unknown, PhoneControlAccessibilityRecovery.intent(context))
        Settings.Secure.putString(context.contentResolver, Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES, thirdParty)
        PhoneControlAccessibilityRecovery.recover(context, masterEnabled = true, owner = scope)
        assertFalse(enabledList().split(':').contains(own))
    }

    @Test
    fun mirrorSurvivesRuntimeCloseWithoutScopeErasure() {
        val scope = HubScope("hub-a", "gen-1")
        PhoneControlAccessibilityRecovery.bindPairing(context, scope)
        setMaster(true)
        markWanted()

        // No scope erasure happened (hub switch, process death, update): the mirror stays for update recovery.
        PhoneControlAccessibilityRecovery.stopWatching(context)

        assertEquals(true, PhoneControlAccessibilityRecovery.masterSwitch(context))
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
    }

    @Test
    fun sameHubNewGenerationDropsOldIntentUntilNewRuntimeReadsSwitch() {
        val old = HubScope("hub-a", "gen-1")
        val fresh = HubScope("hub-a", "gen-2")
        PhoneControlAccessibilityRecovery.bindPairing(context, old)
        setMaster(true)
        markWanted()

        // Replacing the only pairing runs the all-pairings cleanup path and erases the old scope.
        PhoneControlAccessibilityRecovery.onPairingClosed(context, null)
        PhoneControlAccessibilityRecovery.bindPairing(context, fresh)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Unknown, PhoneControlAccessibilityRecovery.intent(context))
        assertNull(PhoneControlAccessibilityRecovery.masterSwitch(context))
        assertEquals(
            PhoneControlAccessibilityRecovery.Outcome.MasterUnknown,
            PhoneControlAccessibilityRecovery.recover(context),
        )
    }

    @Test
    fun switchingBetweenPairedGroupsKeepsDeviceIntentButReplacesMasterMirror() {
        val groupA = HubScope("hub-a", "gen-1")
        val groupB = HubScope("hub-b", "gen-2")
        PhoneControlAccessibilityRecovery.bindPairing(context, groupA)
        setMaster(true)
        markWanted()

        // Group switch closes runtimes without erasing any pairing; the device grant/intent survives.
        PhoneControlAccessibilityRecovery.bindPairing(context, groupB)
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        assertNull(PhoneControlAccessibilityRecovery.masterSwitch(context))
    }

    @Test
    fun repairingWithServiceStillEnabledRebuildsIntentSoUpdateCanRecoverIt() {
        grantWriteSecureSettings()
        val old = HubScope("hub-a", "gen-1")
        val fresh = HubScope("hub-a", "gen-2")
        PhoneControlAccessibilityRecovery.bindPairing(context, old)
        setMaster(true)
        markWanted()
        // Unpair while the system accessibility grant stays enabled.
        PhoneControlAccessibilityRecovery.onPairingClosed(context, null)
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Unknown, PhoneControlAccessibilityRecovery.intent(context))
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            own,
        )

        // Re-pair, reopen the master switch; the system service was never switched off.
        PhoneControlAccessibilityRecovery.bindPairing(context, fresh)
        PhoneControlAccessibilityRecovery.recover(
            context,
            masterEnabled = true,
            legacyMasterEnabled = true,
            owner = fresh,
        )
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))

        // An update/OEM reset drops the component within the recovery window: it must be written back.
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            thirdParty,
        )
        PhoneControlAccessibilityRecovery.onSystemListChanged(context)
        assertTrue(enabledList().split(':').contains(own))
    }

    @Test
    fun rebindingAfterUnpairFollowsNewPairingSwitch() {
        val old = HubScope("hub-a", "gen-1")
        val fresh = HubScope("hub-a", "gen-2")
        PhoneControlAccessibilityRecovery.bindPairing(context, old)
        setMaster(true)
        markWanted()
        PhoneControlAccessibilityRecovery.onPairingClosed(context, old)

        PhoneControlAccessibilityRecovery.bindPairing(context, fresh)
        PhoneControlAccessibilityRecovery.setMasterSwitch(context, false, owner = fresh)

        assertEquals(false, PhoneControlAccessibilityRecovery.masterSwitch(context))
        assertEquals(
            PhoneControlAccessibilityRecovery.Outcome.MasterDisabled,
            PhoneControlAccessibilityRecovery.recover(context, masterEnabled = false),
        )
    }

    // ---- same storage scope reopened with a new runtime token (#40731 review P2) ----

    @Test
    fun reopeningSameStorageScopeWithNewRuntimeAllowsRecoveryAndSwitchWrites() {
        val scope = HubScope("hub-a", "gen-1")
        val oldRuntime = Any()
        val newRuntime = Any()
        PhoneControlAccessibilityRecovery.bindPairing(context, scope, oldRuntime)
        setMaster(true)
        markWanted()

        // Replacing the group's home hub closes the runtime but keeps the group's storage scope; the new runtime
        // reopens the same scope and binds again.
        PhoneControlAccessibilityRecovery.onPairingClosed(context, scope, storageRetained = true)
        PhoneControlAccessibilityRecovery.bindPairing(context, scope, newRuntime)

        // The accessibility grant stayed enabled across the home-hub replacement (the system list is device-wide).
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            own,
        )

        // The reopened runtime's own startup recovery must be accepted instead of permanently rejected.
        val outcome = PhoneControlAccessibilityRecovery.recover(
            context,
            masterEnabled = true,
            legacyMasterEnabled = true,
            owner = scope,
            runtimeToken = newRuntime,
        )
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.AlreadyEnabled, outcome)

        PhoneControlAccessibilityRecovery.setMasterSwitch(
            context,
            enabled = false,
            owner = scope,
            runtimeToken = newRuntime,
        )
        assertEquals(false, PhoneControlAccessibilityRecovery.masterSwitch(context))
    }

    @Test
    fun lateWriteFromClosedRuntimeOfReopenedScopeIsStillRejected() {
        val scope = HubScope("hub-a", "gen-1")
        val oldRuntime = Any()
        val newRuntime = Any()
        PhoneControlAccessibilityRecovery.bindPairing(context, scope, oldRuntime)
        setMaster(true)

        PhoneControlAccessibilityRecovery.onPairingClosed(context, scope, storageRetained = true)
        PhoneControlAccessibilityRecovery.bindPairing(context, scope, newRuntime)
        PhoneControlAccessibilityRecovery.setMasterSwitch(
            context,
            enabled = false,
            owner = scope,
            runtimeToken = newRuntime,
        )
        assertEquals(false, PhoneControlAccessibilityRecovery.masterSwitch(context))

        // The closing runtime's DataStore callback arrives after the reopen: its token is retired.
        PhoneControlAccessibilityRecovery.setMasterSwitch(
            context,
            enabled = true,
            owner = scope,
            runtimeToken = oldRuntime,
        )
        assertEquals(false, PhoneControlAccessibilityRecovery.masterSwitch(context))
    }

    @Test
    fun masterWriteRacingUnpairBetweenCheckAndWriteCannotUndoTeardown() {
        val scope = HubScope("hub-a", "gen-1")
        val runtime = Any()
        PhoneControlAccessibilityRecovery.bindPairing(context, scope, runtime)
        PhoneControlAccessibilityRecovery.setMasterSwitch(
            context,
            enabled = true,
            owner = scope,
            runtimeToken = runtime,
        )
        markWanted()

        // Controlled interleaving point after the owner check. The check and mirror write must share the object
        // monitor, so a teardown running on another thread cannot enter between them.
        var checkHeldMonitor = false
        PhoneControlAccessibilityRecovery.ownerCheckPassedForTest = {
            checkHeldMonitor = Thread.holdsLock(PhoneControlAccessibilityRecovery)
        }

        PhoneControlAccessibilityRecovery.setMasterSwitch(
            context,
            enabled = true,
            owner = scope,
            runtimeToken = runtime,
        )
        assertTrue(checkHeldMonitor)

        // Teardown after the completed write still wins: it clears the mirror and the unpaired gate stays set.
        PhoneControlAccessibilityRecovery.onPairingClosed(context, null)

        assertNull(PhoneControlAccessibilityRecovery.masterSwitch(context))
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Unknown, PhoneControlAccessibilityRecovery.intent(context))
        assertFalse(PhoneControlAccessibilityRecovery.reminderNeeded(context))

        // The closing runtime's late write after the teardown is rejected as well.
        PhoneControlAccessibilityRecovery.setMasterSwitch(
            context,
            enabled = true,
            owner = scope,
            runtimeToken = runtime,
        )
        assertNull(PhoneControlAccessibilityRecovery.masterSwitch(context))
    }
}
