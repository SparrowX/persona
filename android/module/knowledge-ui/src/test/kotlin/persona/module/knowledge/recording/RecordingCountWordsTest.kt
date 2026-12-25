package persona.module.knowledge.recording

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.module.knowledge.R

/** A count of one has its own English wording (#40550); Chinese and Japanese have one form. */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class RecordingCountWordsTest {
    private val resources = ApplicationProvider.getApplicationContext<Context>().resources

    private fun words(count: Int) = listOf(
        resources.getQuantityString(R.plurals.knowledge_ui_record_bookmarks_count, count, count),
        resources.getQuantityString(R.plurals.knowledge_ui_record_sync_uploaded, count, count),
        resources.getQuantityString(R.plurals.knowledge_ui_record_sync_waiting, count, count),
    )

    @Config(qualifiers = "en") @Test fun englishSaysOneAndSeveral() {
        assertEquals(listOf("1 bookmark", "Synced 1 segment to Knowledge", "Waiting to sync (1 segment saved on phone)"), words(1))
        assertEquals(listOf("3 bookmarks", "Synced 3 segments to Knowledge", "Waiting to sync (3 segments saved on phone)"), words(3))
        assertEquals("0 bookmarks", words(0).first())
    }

    @Config(qualifiers = "zh") @Test fun chineseKeepsItsWording() {
        assertEquals(listOf("已标记 1 处", "已同步 1 段至知识库", "等待同步（本机已保存 1 段）"), words(1))
    }

    @Config(qualifiers = "ja") @Test fun japaneseKeepsItsWording() {
        assertEquals(listOf("ブックマーク 1 件", "1 セグメントをナレッジへ同期済み", "同期待機中（端末に 1 セグメント保存済み）"), words(1))
    }
}
