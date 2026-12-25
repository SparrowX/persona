package persona.android.accessibility

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.provider.Settings
import androidx.core.app.NotificationCompat
import persona.android.R
import persona.android.capsule.CapsuleKeeper
import persona.platform.phonetools.control.PhoneControlAccessibilityRecovery
import persona.platform.phonetools.control.PrivacySafePauseStore

/**
 * Coordinates recovery of Persona's two accessibility services after an update or restart: the floating-capsule
 * keeper and remote screen control.
 *
 * Both services share one notification id and one channel, so when both need the person there is exactly one reminder
 * that opens Android's accessibility settings. [refresh] recomputes it from both services when a service changes or
 * the remote-control master switch changes. Banking Safe Pause owns its restore flow and suppresses the reminder.
 */
object AccessibilityRecovery {
    private const val CHANNEL = "accessibility-recovery"
    const val NOTIFICATION_ID = 7301

    /** Installs the process-wide hooks from the platform module and watches the system list from app start. */
    fun install(context: Context) {
        val appContext = context.applicationContext
        PhoneControlAccessibilityRecovery.onStateChanged = { refresh(appContext) }
        PhoneControlAccessibilityRecovery.startWatching(appContext)
    }

    /**
     * Runs both recoveries and then recomputes the shared reminder. [legacyRemoteControlEnabled] is the pairing-scoped
     * master switch read once by the startup path for installs from before intent was recorded; null means the value is
     * not known yet, so remote control is neither restored nor reminded until the runtime reads the real switch.
     *
     * Returns true when a reminder is posted (or was already up).
     */
    fun recover(context: Context, legacyRemoteControlEnabled: Boolean? = null): Boolean {
        if (PrivacySafePauseStore.isPaused(context)) {
            clear(context)
            return false
        }

        val capsuleWanted = CapsuleKeeper.wanted(context) && !CapsuleKeeper.enabled(context)
        if (capsuleWanted) CapsuleKeeper.restore(context)

        PhoneControlAccessibilityRecovery.recover(
            context,
            masterEnabled = legacyRemoteControlEnabled,
            legacyMasterEnabled = legacyRemoteControlEnabled,
        )

        return refresh(context)
    }

    /**
     * Recomputes the single notification from the current state of both services. Shows the combined copy when both
     * need attention, the service-specific copy when only one does, and cancels the notification only when neither is
     * missing. Safe Pause always clears it.
     */
    fun refresh(context: Context): Boolean {
        if (PrivacySafePauseStore.isPaused(context)) {
            clear(context)
            return false
        }
        val capsuleNeeded = CapsuleKeeper.wanted(context) && !CapsuleKeeper.enabled(context)
        val remoteNeeded = PhoneControlAccessibilityRecovery.reminderNeeded(context)

        if (capsuleNeeded || remoteNeeded) {
            show(context, capsuleNeeded, remoteNeeded)
            return true
        }
        clear(context)
        return false
    }

    /** Cancels the shared notification unconditionally (Safe Pause and teardown). */
    fun clear(context: Context) {
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.cancel(NOTIFICATION_ID)
    }

    private fun show(context: Context, capsuleNeeded: Boolean, remoteNeeded: Boolean) {
        val manager = context.getSystemService(NotificationManager::class.java)
        manager.createNotificationChannel(
            NotificationChannel(
                CHANNEL,
                context.getString(R.string.app_accessibility_recovery_channel),
                NotificationManager.IMPORTANCE_DEFAULT,
            ),
        )
        val open = PendingIntent.getActivity(
            context,
            NOTIFICATION_ID,
            Intent(Settings.ACTION_ACCESSIBILITY_SETTINGS).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        val (titleRes, textRes) = when {
            capsuleNeeded && remoteNeeded ->
                R.string.app_accessibility_off_title to R.string.app_accessibility_off_text
            remoteNeeded ->
                R.string.app_accessibility_remote_off_title to R.string.app_accessibility_remote_off_text
            else ->
                R.string.app_capsule_keeper_off_title to R.string.app_capsule_keeper_off_text
        }
        val title = context.getString(titleRes)
        val text = context.getString(textRes)
        val notification = NotificationCompat.Builder(context, CHANNEL)
            .setSmallIcon(persona.core.designsystem.R.drawable.ic_stat)
            .setContentTitle(title)
            .setContentText(text)
            .setStyle(NotificationCompat.BigTextStyle().bigText(text))
            .setContentIntent(open)
            .setOnlyAlertOnce(true)
            .setAutoCancel(true)
            .build()
        val _ = runCatching { manager.notify(NOTIFICATION_ID, notification) }
    }
}
