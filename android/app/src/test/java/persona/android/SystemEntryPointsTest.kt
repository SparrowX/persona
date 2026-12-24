package persona.android

import android.app.Application
import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.android.quota.QuotaWidget
import persona.platform.notify.ActionReceiver
import persona.platform.notify.ExtensionNotificationActionReceiver

@RunWith(AndroidJUnit4::class)
@Config(application = Application::class, sdk = [35])
class SystemEntryPointsTest {
    private val context: Context = ApplicationProvider.getApplicationContext()

    @Test fun onlyTheShareSheetAcceptsSharedContent() {
        for (action in listOf(Intent.ACTION_SEND, Intent.ACTION_SEND_MULTIPLE)) {
            val intent = Intent(action).setPackage(context.packageName).setType("text/plain")
            val targets = context.packageManager.queryIntentActivities(intent, 0)
            assertEquals(listOf(ShareActivity::class.java.name), targets.map { it.activityInfo.name })
        }
    }

    @Test fun externalTemplateDeepLinksResolveToMainActivity() {
        val links = listOf(
            "persona://settings?tab=general&template=default",
            "persona://open/settings?tab=general&template=default",
        )
        for (link in links) {
            val intent = Intent(Intent.ACTION_VIEW, Uri.parse(link))
                .addCategory(Intent.CATEGORY_BROWSABLE)
                .setPackage(context.packageName)
            val targets = context.packageManager.queryIntentActivities(intent, 0)
            assertEquals(link, listOf(MainActivity::class.java.name), targets.map { it.activityInfo.name })
        }
    }

    @Test fun quotaAndNotificationActionsStayPrivateToTheirSystemIntents() {
        for (receiver in listOf(QuotaWidget::class.java, ActionReceiver::class.java, ExtensionNotificationActionReceiver::class.java)) {
            val info = context.packageManager.getReceiverInfo(ComponentName(context, receiver), 0)
            assertFalse(receiver.name, info.exported)
        }
    }
}
