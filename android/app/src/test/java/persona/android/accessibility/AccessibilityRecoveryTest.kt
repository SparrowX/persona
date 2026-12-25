package persona.android.accessibility

import android.Manifest
import android.app.Application
import android.app.NotificationManager
import android.content.ComponentName
import android.content.Context
import android.provider.Settings
import androidx.test.core.app.ApplicationProvider
import kotlinx.coroutines.test.runTest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import persona.android.R
import persona.android.capsule.CapsuleKeeper
import persona.core.contracts.HubScope
import persona.platform.phonetools.PhoneToolSettings
import persona.platform.phonetools.control.PhoneControlAccessibilityRecovery
import persona.platform.phonetools.control.PhoneControlAccessibilityService
import persona.platform.phonetools.control.PrivacySafePauseStore

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34])
class AccessibilityRecoveryTest {
    private lateinit var context: Context
    private lateinit var capsuleComponent: String
    private lateinit var remoteComponent: String
    private val thirdPartyComponent = "com.other.app/.Helper"

    private var nowMs = 1_000_000L
    private var processStartMs = 1_000_000L
    private var lastUpdateMs = 0L

    @Before
    fun setUp() {
        context = ApplicationProvider.getApplicationContext()
        capsuleComponent = ComponentName(context, persona.android.capsule.CapsuleKeeperService::class.java).flattenToString()
        remoteComponent = ComponentName(context, PhoneControlAccessibilityService::class.java).flattenToString()
        PrivacySafePauseStore.resetForTest(context)
        PhoneControlAccessibilityRecovery.resetForTest(context)
        PhoneControlAccessibilityRecovery.nowSource = { nowMs }
        PhoneControlAccessibilityRecovery.processStartSource = { processStartMs }
        PhoneControlAccessibilityRecovery.lastUpdateSource = { lastUpdateMs }
        context.getSharedPreferences("capsule-keeper", Context.MODE_PRIVATE).edit().clear().apply()
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "",
        )
        Settings.Secure.putInt(context.contentResolver, Settings.Secure.ACCESSIBILITY_ENABLED, 0)
        shadowOf(context as Application).denyPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
    }

    @After
    fun tearDown() {
        PrivacySafePauseStore.resetForTest(context)
        PhoneControlAccessibilityRecovery.resetForTest(context)
        context.getSystemService(NotificationManager::class.java).cancelAll()
    }

    private fun notificationManager() = context.getSystemService(NotificationManager::class.java)

    private fun notifications() = shadowOf(notificationManager()).allNotifications

    private fun notificationWithId(id: Int): android.app.Notification? =
        shadowOf(notificationManager()).getNotification(id)

    private fun markCapsuleWanted() {
        context.getSharedPreferences("capsule-keeper", Context.MODE_PRIVATE)
            .edit().putBoolean("wanted", true).apply()
    }

    private fun markRemoteWanted() {
        PhoneControlAccessibilityRecovery.setMasterSwitch(context, true)
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
    }

    /** Marks the service wanted without changing the master-switch mirror, for gating tests. */
    private fun markRemoteWantedKeepMaster() {
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
    }

    private fun setMaster(enabled: Boolean) =
        PhoneControlAccessibilityRecovery.setMasterSwitch(context, enabled)

    private fun listContains(component: String): Boolean =
        enabledServices().split(':').contains(component)

    private fun enabledServices(): String =
        Settings.Secure.getString(context.contentResolver, Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES)

    private fun writeEnabledServices(components: String) {
        Settings.Secure.putString(context.contentResolver, Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES, components)
    }

    private fun startWithRemoteEnabled(master: Boolean? = true) {
        processStartMs = nowMs - 5_000L
        writeEnabledServices("$thirdPartyComponent:$remoteComponent")
        if (master != null) setMaster(master)
        markRemoteWantedKeepMaster()
        AccessibilityRecovery.install(context)
        assertFalse(AccessibilityRecovery.recover(context))
    }

    private fun observeRemoteRemoval() {
        writeEnabledServices(thirdPartyComponent)
        PhoneControlAccessibilityRecovery.onSystemListChanged(context)
    }

    // ---- notification recompute (review point 1) ----

    @Test
    fun bothServicesWantedButOffWithoutPermissionPostExactlyOneCombinedNotification() {
        markCapsuleWanted()
        markRemoteWanted()

        val posted = AccessibilityRecovery.recover(context)

        assertTrue(posted)
        val all = notifications()
        assertEquals(1, all.size)
        assertTrue(notificationWithId(AccessibilityRecovery.NOTIFICATION_ID) != null)
    }

    @Test
    fun capsuleConnectingWhileRemoteStillOffKeepsRemoteReminder() {
        markCapsuleWanted()
        markRemoteWanted()
        AccessibilityRecovery.recover(context)
        assertEquals(1, notifications().size)

        // Capsule service connects: its component is now in the system list.
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            capsuleComponent,
        )
        AccessibilityRecovery.refresh(context)

        val all = notifications()
        assertEquals(1, all.size)
        assertEquals(
            context.getString(persona.android.R.string.app_accessibility_remote_off_title),
            all.single().extras.getString("android.title"),
        )
    }

    @Test
    fun remoteConnectingWhileCapsuleStillOffKeepsCapsuleReminder() {
        markCapsuleWanted()
        markRemoteWanted()
        AccessibilityRecovery.recover(context)
        assertEquals(1, notifications().size)

        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            remoteComponent,
        )
        AccessibilityRecovery.refresh(context)

        val all = notifications()
        assertEquals(1, all.size)
        assertEquals(
            context.getString(persona.android.R.string.app_capsule_keeper_off_title),
            all.single().extras.getString("android.title"),
        )
    }

    @Test
    fun userDisablingOneServiceKeepsReminderForTheOther() {
        markCapsuleWanted()
        markRemoteWanted()
        AccessibilityRecovery.recover(context)

        // User removes remote control outside the startup window; capsule is still wanted and off.
        processStartMs = nowMs - 10_000_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "com.other.app/.Helper",
        )
        PhoneControlAccessibilityRecovery.onSystemListChanged(context)
        AccessibilityRecovery.refresh(context)

        val all = notifications()
        assertEquals(1, all.size)
        assertEquals(
            context.getString(persona.android.R.string.app_capsule_keeper_off_title),
            all.single().extras.getString("android.title"),
        )
    }

    @Test
    fun bothServicesEnabledClearsNotification() {
        markCapsuleWanted()
        markRemoteWanted()
        AccessibilityRecovery.recover(context)
        assertEquals(1, notifications().size)

        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "$capsuleComponent:$remoteComponent",
        )
        AccessibilityRecovery.refresh(context)

        assertEquals(0, notifications().size)
    }

    // ---- master switch gating (review point 2) ----

    @Test
    fun masterSwitchOffBlocksRemoteRecoveryAndReminderButCapsuleStillNotifies() {
        // No WRITE_SECURE_SETTINGS: the capsule stays off and keeps its own reminder; remote must not be restored.
        markCapsuleWanted()
        setMaster(false)
        markRemoteWantedKeepMaster()

        val posted = AccessibilityRecovery.recover(context)

        assertTrue(posted)
        assertFalse(listContains(remoteComponent))
        assertEquals(1, notifications().size)
        assertEquals(
            context.getString(persona.android.R.string.app_capsule_keeper_off_title),
            notifications().single().extras.getString("android.title"),
        )
    }

    @Test
    fun masterSwitchUnknownDoesNotRestoreOrRemindRemote() {
        markCapsuleWanted()
        // No master mirror: the update receiver / early app start path before DataStore loads.
        PhoneControlAccessibilityRecovery.onServiceConnected(context)

        val outcome = PhoneControlAccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.MasterUnknown, outcome)
        assertFalse(PhoneControlAccessibilityRecovery.reminderNeeded(context))
    }

    @Test
    fun masterSwitchTurnedBackOnAllowsRemoteRecovery() {
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
        setMaster(false)
        markRemoteWantedKeepMaster()
        AccessibilityRecovery.recover(context)
        assertFalse(listContains(remoteComponent))

        setMaster(true)
        AccessibilityRecovery.recover(context)

        assertTrue(listContains(remoteComponent))
        assertEquals(0, notifications().size)
    }

    @Test
    fun switchingRemoteControlOffDismissesExistingNotification() = runTest {
        val settings = PhoneToolSettings(context, HubScope("accessibility-recovery", "remote"), backgroundScope)
        settings.setRemoteControlEnabled(true)
        markRemoteWantedKeepMaster()
        AccessibilityRecovery.install(context)
        assertTrue(AccessibilityRecovery.recover(context))
        assertEquals(context.getString(R.string.app_accessibility_remote_off_title), notifications().single().extras.getString("android.title"))

        settings.setRemoteControlEnabled(false)

        assertTrue(notifications().isEmpty())
    }

    @Test
    fun switchingRemoteControlOffKeepsOnlyCapsuleNotification() = runTest {
        val settings = PhoneToolSettings(context, HubScope("accessibility-recovery", "both"), backgroundScope)
        settings.setRemoteControlEnabled(true)
        markRemoteWantedKeepMaster()
        markCapsuleWanted()
        AccessibilityRecovery.install(context)
        assertTrue(AccessibilityRecovery.recover(context))
        assertEquals(context.getString(R.string.app_accessibility_off_title), notifications().single().extras.getString("android.title"))

        settings.setRemoteControlEnabled(false)

        assertEquals(context.getString(R.string.app_capsule_keeper_off_title), notifications().single().extras.getString("android.title"))
    }

    // ---- startup/update window (review point 3) ----

    @Test
    fun observedRemovalInsideStartupWindowRestoresWithoutReminder() {
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
        startWithRemoteEnabled()

        observeRemoteRemoval()

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals("$thirdPartyComponent:$remoteComponent", enabledServices())
        assertTrue(notifications().isEmpty())
    }

    @Test
    fun secondObservedRemovalInsideStartupWindowDoesNotRestoreAgain() {
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
        startWithRemoteEnabled()
        observeRemoteRemoval()
        assertEquals("$thirdPartyComponent:$remoteComponent", enabledServices())
        PhoneControlAccessibilityRecovery.onServiceConnected(context)

        observeRemoteRemoval()

        assertEquals(thirdPartyComponent, enabledServices())
        AccessibilityRecovery.recover(context)
        assertEquals(thirdPartyComponent, enabledServices())
        assertEquals(context.getString(R.string.app_accessibility_remote_off_title), notifications().single().extras.getString("android.title"))
    }

    @Test
    fun observedRemovalWithoutPermissionPostsOneReminderOpeningAccessibilitySettings() {
        startWithRemoteEnabled()

        observeRemoteRemoval()

        assertEquals(thirdPartyComponent, enabledServices())
        val notification = notifications().single()
        assertEquals(context.getString(R.string.app_accessibility_remote_off_title), notification.extras.getString("android.title"))
        assertEquals(Settings.ACTION_ACCESSIBILITY_SETTINGS, shadowOf(notification.contentIntent).savedIntent.action)
    }

    @Test
    fun observedRemovalDuringSafePauseDoesNotRestoreOrRemind() {
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
        startWithRemoteEnabled()
        PrivacySafePauseStore.setPaused(context, paused = true)

        observeRemoteRemoval()

        assertEquals(thirdPartyComponent, enabledServices())
        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        assertTrue(notifications().isEmpty())
    }

    @Test
    fun observedRemovalWithMasterSwitchOffDoesNotRestoreOrRemind() {
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
        startWithRemoteEnabled(master = false)

        observeRemoteRemoval()

        assertEquals(thirdPartyComponent, enabledServices())
        assertTrue(notifications().isEmpty())
    }

    @Test
    fun observedRemovalWithMasterSwitchUnknownDoesNotRestoreOrRemind() {
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
        startWithRemoteEnabled(master = null)

        observeRemoteRemoval()

        assertEquals(thirdPartyComponent, enabledServices())
        assertTrue(notifications().isEmpty())
    }

    @Test
    fun unrelatedListChangeDoesNotReclassifyAnEarlierRemoval() {
        startWithRemoteEnabled()
        observeRemoteRemoval()
        nowMs += PhoneControlAccessibilityRecovery.RECENT_CHANGE_WINDOW_MS
        writeEnabledServices("$thirdPartyComponent:com.another.app/.Helper")

        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Wanted, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals(context.getString(R.string.app_accessibility_remote_off_title), notifications().single().extras.getString("android.title"))
    }

    @Test
    fun removalOutsideWindowIsTreatedAsUserDisableAndNotRecovered() {
        setMaster(true)
        markRemoteWanted()
        processStartMs = nowMs - 10_000_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "com.other.app/.Helper",
        )
        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        AccessibilityRecovery.recover(context)

        assertEquals(PhoneControlAccessibilityRecovery.Intent.DisabledByUser, PhoneControlAccessibilityRecovery.intent(context))
        assertFalse(listContains(remoteComponent))
        assertEquals(0, notifications().size)
    }

    // ---- existing behavior ----

    @Test
    fun onlyCapsuleNeedsReminderUsesCapsuleCopy() {
        markCapsuleWanted()

        val posted = AccessibilityRecovery.recover(context)

        assertTrue(posted)
        val notification = notifications().single()
        assertTrue(notificationWithId(AccessibilityRecovery.NOTIFICATION_ID) != null)
        assertEquals(
            context.getString(persona.android.R.string.app_capsule_keeper_off_title),
            notification.extras.getString("android.title"),
        )
    }

    @Test
    fun onlyRemoteNeedsReminderUsesRemoteCopy() {
        markRemoteWanted()

        val posted = AccessibilityRecovery.recover(context)

        assertTrue(posted)
        val notification = notifications().single()
        assertTrue(notificationWithId(AccessibilityRecovery.NOTIFICATION_ID) != null)
        assertEquals(
            context.getString(persona.android.R.string.app_accessibility_remote_off_title),
            notification.extras.getString("android.title"),
        )
    }

    @Test
    fun safePauseSuppressesRecoveryAndNotification() {
        markCapsuleWanted()
        markRemoteWanted()
        PrivacySafePauseStore.setPaused(context, paused = true)

        val posted = AccessibilityRecovery.recover(context)

        assertFalse(posted)
        assertEquals(0, notifications().size)
    }

    @Test
    fun userDisabledRemoteIsNotRecoveredAndDoesNotNotify() {
        setMaster(true)
        markRemoteWanted()
        processStartMs = nowMs - 10_000_000L
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "com.other.app/.Helper",
        )
        PhoneControlAccessibilityRecovery.onSystemListChanged(context)

        val posted = AccessibilityRecovery.recover(context)

        assertFalse(posted)
        assertEquals(0, notifications().size)
    }

    @Test
    fun neverEnabledAnythingPostsNothing() {
        val posted = AccessibilityRecovery.recover(context)

        assertFalse(posted)
        assertEquals(0, notifications().size)
    }

    @Test
    fun newMasterSwitchChoiceWithoutAccessibilityGrantIsNotMigrated() = runTest {
        val settings = PhoneToolSettings(context, HubScope("accessibility-recovery", "fresh"), backgroundScope)
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
        writeEnabledServices(thirdPartyComponent)
        settings.setRemoteControlEnabled(true)

        AccessibilityRecovery.recover(context, legacyRemoteControlEnabled = settings.readStoredRemoteControlEnabled())

        assertEquals(PhoneControlAccessibilityRecovery.Intent.Unknown, PhoneControlAccessibilityRecovery.intent(context))
        assertEquals(thirdPartyComponent, enabledServices())
        assertTrue(notifications().isEmpty())
    }

    @Test
    fun grantedPermissionRestoresBothAndPostsNothingPreservingOtherApps() {
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
        markCapsuleWanted()
        markRemoteWanted()
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "com.other.app/.Helper",
        )

        val posted = AccessibilityRecovery.recover(context)

        assertFalse(posted)
        assertEquals(0, notifications().size)
        val entries = Settings.Secure.getString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
        ).split(':')
        assertTrue(entries.contains(capsuleComponent))
        assertTrue(entries.contains(remoteComponent))
        assertTrue(entries.contains("com.other.app/.Helper"))
    }

    @Test
    fun alreadyEnabledServicesClearStaleNotification() {
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.notify(
            AccessibilityRecovery.NOTIFICATION_ID,
            android.app.Notification.Builder(context, "accessibility-recovery")
                .setContentTitle("stale").build(),
        )
        Settings.Secure.putString(
            context.contentResolver,
            Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            "$capsuleComponent:$remoteComponent",
        )

        AccessibilityRecovery.recover(context)

        assertEquals(0, notifications().size)
    }

    @Test
    fun legacyMasterSwitchOnMigratesRemoteAndRemindsOnce() {
        val posted = AccessibilityRecovery.recover(context, legacyRemoteControlEnabled = true)

        assertTrue(posted)
        assertEquals(1, notifications().size)
        assertEquals(
            PhoneControlAccessibilityRecovery.Intent.Wanted,
            PhoneControlAccessibilityRecovery.intent(context),
        )
    }

    @Test
    fun legacyMasterSwitchOffDoesNotMigrateOrNotify() {
        val posted = AccessibilityRecovery.recover(context, legacyRemoteControlEnabled = false)

        assertFalse(posted)
        assertEquals(0, notifications().size)
        assertEquals(
            PhoneControlAccessibilityRecovery.Intent.Unknown,
            PhoneControlAccessibilityRecovery.intent(context),
        )
    }

    @Test
    fun capsuleRecoverReturnsWhetherReminderIsNeeded() {
        assertFalse(CapsuleKeeper.recover(context))
        markCapsuleWanted()
        assertTrue(CapsuleKeeper.recover(context))
    }

    // ---- unpairing (#40470 review P2) ----

    @Test
    fun unpairingClearsRemoteReminderAndRecomputeShowsCapsuleOnly() {
        markCapsuleWanted()
        markRemoteWanted()
        AccessibilityRecovery.recover(context)
        assertEquals(1, notifications().size)

        val scope = HubScope("test-hub", "generation")
        PhoneControlAccessibilityRecovery.bindPairing(context, scope)
        PhoneControlAccessibilityRecovery.onPairingClosed(context, null)
        AccessibilityRecovery.refresh(context)

        assertEquals(1, notifications().size)
        assertEquals(
            context.getString(R.string.app_capsule_keeper_off_title),
            notifications().single().extras.getString("android.title"),
        )
    }

    @Test
    fun unpairingWithNoCapsuleClearsTheSharedNotification() {
        markRemoteWanted()
        AccessibilityRecovery.recover(context)
        assertEquals(1, notifications().size)

        PhoneControlAccessibilityRecovery.onPairingClosed(context, null)
        AccessibilityRecovery.refresh(context)

        assertEquals(0, notifications().size)
    }

    @Test
    fun serviceRebindAfterUnpairDoesNotBringBackRemoteRecovery() {
        shadowOf(context as Application).grantPermissions(Manifest.permission.WRITE_SECURE_SETTINGS)
        markRemoteWanted()
        AccessibilityRecovery.recover(context)
        PhoneControlAccessibilityRecovery.onPairingClosed(context, null)

        // Android can rebind the still-enabled service while the process survives; unpairing must not re-create intent.
        PhoneControlAccessibilityRecovery.onServiceConnected(context)
        // Simulate the component disappearing after unpair (OEM reset or the person disabling it).
        writeEnabledServices(thirdPartyComponent)
        val outcome = PhoneControlAccessibilityRecovery.recover(context, masterEnabled = true)

        assertEquals(PhoneControlAccessibilityRecovery.Outcome.NotWanted, outcome)
        assertFalse(listContains(remoteComponent))
        assertFalse(AccessibilityRecovery.refresh(context))
        assertEquals(0, notifications().size)
    }

    @Test
    fun newPairingWithoutMasterSwitchDoesNotRecoverOrRemind() = runTest {
        val oldScope = HubScope("test-hub", "old-generation")
        val newScope = HubScope("test-hub", "new-generation")
        PhoneControlAccessibilityRecovery.bindPairing(context, oldScope)
        markRemoteWanted()
        PhoneControlAccessibilityRecovery.onPairingClosed(context, null)

        PhoneControlAccessibilityRecovery.bindPairing(context, newScope)
        val settings = PhoneToolSettings(context, newScope, backgroundScope)
        settings.setRemoteControlEnabled(false)

        val outcome = PhoneControlAccessibilityRecovery.recover(
            context,
            masterEnabled = settings.readStoredRemoteControlEnabled(),
            legacyMasterEnabled = settings.readStoredRemoteControlEnabled(),
            owner = newScope,
        )
        assertEquals(PhoneControlAccessibilityRecovery.Outcome.MasterDisabled, outcome)
        assertFalse(AccessibilityRecovery.refresh(context))
        assertEquals(0, notifications().size)
    }
}
