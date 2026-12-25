package persona.module.weeklyreview

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config

/** The rhythm day's spoken line says "1 message" for one (#40550); Chinese and Japanese have one form. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class WeeklyReviewCountWordsTest {
    private val resources = ApplicationProvider.getApplicationContext<Context>().resources

    private fun busy(count: Int) = resources.getQuantityString(R.plurals.weekly_review_rhythm_day_busy, count, "Mon", count, "9 AM")

    @Config(qualifiers = "en") @Test fun englishSaysOneAndSeveral() {
        assertEquals("Mon: 1 message, most at 9 AM", busy(1))
        assertEquals("Mon: 12 messages, most at 9 AM", busy(12))
    }

    @Config(qualifiers = "zh") @Test fun chineseKeepsItsWording() {
        assertEquals("Mon：1 条消息，9 AM 最多", busy(1))
    }

    @Config(qualifiers = "ja") @Test fun japaneseKeepsItsWording() {
        assertEquals("Mon：メッセージ 1 件（最多 9 AM）", busy(1))
    }
}
