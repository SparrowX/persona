package persona.core.designsystem

import androidx.compose.foundation.layout.Column
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

/** A letter avatar draws the name's whole first character, not one UTF-16 unit of it (#40541). */
@RunWith(AndroidJUnit4::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class AvatarInitialTest {
    @get:Rule val rule = createComposeRule()

    @Test fun theSharedAvatarAndTheLetterTilesKeepAnEmojiWhole() {
        rule.setContent {
            PersonaTheme(darkTheme = false, reduceMotion = true, style = AppStyle.Glass) {
                Column {
                    JAvatar("🦊 Fox den")
                    JAvatar(" 🇯🇵 Tokyo")
                    JAvatar("李雷")
                    JProviderTile("👩‍💻 dev")
                    JProviderTile("openrouter")
                }
            }
        }
        for (shown in listOf("🦊", "🇯🇵", "李", "👩‍💻", "O")) rule.onNodeWithText(shown).assertIsDisplayed()
    }
}
