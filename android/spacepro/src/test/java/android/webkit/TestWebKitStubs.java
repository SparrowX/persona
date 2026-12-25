package android.webkit;

/** Test-only subclasses exposing Android's package-private WebKit constructors for Robolectric WebViewClient tests. */
public final class TestWebKitStubs {
    private TestWebKitStubs() {}

    public static final class StubWebResourceError extends WebResourceError {
        private final int code;
        private final CharSequence description;

        public StubWebResourceError(int code, CharSequence description) {
            this.code = code;
            this.description = description;
        }

        @Override
        public int getErrorCode() {
            return code;
        }

        @Override
        public CharSequence getDescription() {
            return description;
        }
    }

    public static final class RecordingSslErrorHandler extends SslErrorHandler {
        private int cancelCount = 0;
        private int proceedCount = 0;

        @Override
        public void cancel() {
            cancelCount += 1;
        }

        @Override
        public void proceed() {
            proceedCount += 1;
        }

        public int getCancelCount() {
            return cancelCount;
        }

        public int getProceedCount() {
            return proceedCount;
        }
    }
}
