package httpauth

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/db"
)

type renewalMemStore struct {
	mu          sync.Mutex
	hash        string
	sessions    map[string]db.AdminSession
	now         func() time.Time
	extendCalls atomic.Int32
	extendErr   error
	extendFalse bool
	onExtend    func()
}

func newRenewalMemStore(hash string, now func() time.Time) *renewalMemStore {
	return &renewalMemStore{
		hash:     hash,
		sessions: map[string]db.AdminSession{},
		now:      now,
	}
}

func (s *renewalMemStore) AdminPasswordHash(context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hash, nil
}

func (s *renewalMemStore) SetAdminPassword(_ context.Context, hash string, ifUnset bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ifUnset && s.hash != "" {
		return false, nil
	}
	s.hash = hash
	return true, nil
}

func (s *renewalMemStore) SetAdminPasswordSignOut(_ context.Context, hash, keep string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hash = hash
	for k := range s.sessions {
		if k != keep {
			delete(s.sessions, k)
		}
	}
	return nil
}

func (s *renewalMemStore) CreateAdminSession(_ context.Context, sess db.AdminSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[sess.IDHash] = sess
	return nil
}

func (s *renewalMemStore) AdminSessionByHash(_ context.Context, hash string) (*db.AdminSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[hash]
	if !ok || !s.now().Before(sess.ExpiresAt) {
		return nil, nil
	}
	cp := sess
	return &cp, nil
}

func (s *renewalMemStore) DeleteAdminSession(_ context.Context, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, hash)
	return nil
}

func (s *renewalMemStore) ExtendAdminSession(_ context.Context, hash string, expiresAt time.Time) (bool, error) {
	s.extendCalls.Add(1)
	if s.onExtend != nil {
		s.onExtend()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.extendErr != nil {
		return false, s.extendErr
	}
	if s.extendFalse {
		return false, nil
	}
	sess, ok := s.sessions[hash]
	if !ok || !s.now().Before(sess.ExpiresAt) || !expiresAt.After(sess.ExpiresAt) {
		return false, nil
	}
	sess.ExpiresAt = expiresAt
	s.sessions[hash] = sess
	return true, nil
}

// minimalAdminStore implements only AdminStore without AdminSessionExtender or Transaction.
type minimalAdminStore struct {
	inner *renewalMemStore
}

func (m *minimalAdminStore) AdminPasswordHash(ctx context.Context) (string, error) {
	return m.inner.AdminPasswordHash(ctx)
}
func (m *minimalAdminStore) SetAdminPassword(ctx context.Context, hash string, ifUnset bool) (bool, error) {
	return m.inner.SetAdminPassword(ctx, hash, ifUnset)
}
func (m *minimalAdminStore) SetAdminPasswordSignOut(ctx context.Context, hash, keep string) error {
	return m.inner.SetAdminPasswordSignOut(ctx, hash, keep)
}
func (m *minimalAdminStore) CreateAdminSession(ctx context.Context, s db.AdminSession) error {
	return m.inner.CreateAdminSession(ctx, s)
}
func (m *minimalAdminStore) AdminSessionByHash(ctx context.Context, hash string) (*db.AdminSession, error) {
	return m.inner.AdminSessionByHash(ctx, hash)
}
func (m *minimalAdminStore) DeleteAdminSession(ctx context.Context, hash string) error {
	return m.inner.DeleteAdminSession(ctx, hash)
}

type fakeRenewalTx struct {
	pgx.Tx
	sql       string
	args      []any
	rows      int64
	execError error
}

func (f *fakeRenewalTx) Exec(_ context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	f.sql = sql
	f.args = arguments
	if f.execError != nil {
		return pgconn.CommandTag{}, f.execError
	}
	return pgconn.NewCommandTag("UPDATE " + string(rune('0'+f.rows))), nil
}

type txOnlyAdminStore struct {
	*minimalAdminStore
	tx *fakeRenewalTx
}

func (t *txOnlyAdminStore) Transaction(_ context.Context, fn func(pgx.Tx) error) error {
	return fn(t.tx)
}

func newRenewalTestAdmin(t *testing.T, sessionHours int, store AdminStore, clock func() time.Time) *Admin {
	t.Helper()
	return New(Deps{
		Now:        clock,
		HubName:    func() string { return "Test Hub" },
		Version:    func() string { return "test" },
		File:       func() AdminConfig { return AdminConfig{Access: AccessLAN, SessionHours: sessionHours} },
		Security:   func() SecurityView { return SecurityView{} },
		Scope:      func() AdminScope { return AdminScope{Access: AccessAny} },
		AdminStore: func() (AdminStore, bool) { return store, true },
		Logf:       func(string, ...any) {},
	})
}

func newAdminRequest(method string, secure bool, cookieName, cookieVal, csrf string) *http.Request {
	scheme := "http"
	if secure {
		scheme = "https"
	}
	req := httptest.NewRequest(method, scheme+"://hub.example.test/api/v1/admin/state", nil)
	req.RemoteAddr = "127.0.0.1:43210"
	if secure {
		req.TLS = &tls.ConnectionState{}
	}
	if cookieVal != "" {
		req.AddCookie(&http.Cookie{Name: cookieName, Value: cookieVal})
	}
	if csrf != "" {
		req.Header.Set("X-Persona-CSRF", csrf)
	}
	return req
}

func TestAdminSessionSlidingRenewalBoundaries(t *testing.T) {
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	cur := base
	now := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return cur
	}
	setNow := func(ts time.Time) {
		nowMu.Lock()
		cur = ts
		nowMu.Unlock()
	}

	store := newRenewalMemStore("argon2-hash", now)
	admin := newRenewalTestAdmin(t, 12, store, now)

	cookieVal := "valid-admin-cookie-token"
	hash := SHA256Hex(cookieVal)
	if err := store.CreateAdminSession(context.Background(), db.AdminSession{
		IDHash:    hash,
		CSRF:      "csrf-token-1",
		ExpiresAt: base.Add(12 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. At exact 6h remaining (not below threshold): no renewal, no Set-Cookie.
	setNow(base.Add(6 * time.Hour))
	rec := httptest.NewRecorder()
	sess, ok := admin.Session(rec, newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieVal, ""))
	if !ok || sess == nil {
		t.Fatalf("expected valid session at 6h boundary")
	}
	if got := len(rec.Result().Cookies()); got != 0 {
		t.Fatalf("expected no Set-Cookie at exact 6h remaining, got %d", got)
	}
	if store.extendCalls.Load() != 0 {
		t.Fatalf("expected 0 extend calls at 6h boundary, got %d", store.extendCalls.Load())
	}

	// 2. Below 6h remaining (5h59m left) over TLS: renews to now+12h and emits hardened __Host- cookie.
	renewTime := base.Add(6*time.Hour + time.Minute)
	setNow(renewTime)
	rec = httptest.NewRecorder()
	sess, ok = admin.Session(rec, newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieVal, ""))
	if !ok || sess == nil {
		t.Fatalf("expected valid session below 6h threshold")
	}
	wantExp := renewTime.Add(12 * time.Hour)
	if !sess.ExpiresAt.Equal(wantExp) {
		t.Fatalf("returned session ExpiresAt = %v, want %v", sess.ExpiresAt, wantExp)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 renewed cookie, got %d", len(cookies))
	}
	ck := cookies[0]
	if ck.Name != "__Host-persona_admin" || ck.Value != cookieVal || ck.Path != "/" || ck.Domain != "" ||
		ck.MaxAge != 12*3600 || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode {
		t.Fatalf("unexpected renewed TLS cookie attributes: %+v", ck)
	}
	if store.extendCalls.Load() != 1 {
		t.Fatalf("expected 1 extend call, got %d", store.extendCalls.Load())
	}

	// 3. Immediate follow-up request sees 12h remaining: no second renewal.
	rec = httptest.NewRecorder()
	if _, ok := admin.Session(rec, newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieVal, "")); !ok {
		t.Fatal("expected valid session after renewal")
	}
	if len(rec.Result().Cookies()) != 0 || store.extendCalls.Load() != 1 {
		t.Fatalf("unexpected re-renewal immediately after extension: cookies=%d calls=%d", len(rec.Result().Cookies()), store.extendCalls.Load())
	}

	// 4. Advance another 7h (5h left) and hit GET /api/v1/admin/state: state response carries updated expiry + Set-Cookie.
	stateTime := renewTime.Add(7 * time.Hour)
	setNow(stateTime)
	rec = httptest.NewRecorder()
	admin.HandleState(rec, newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieVal, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("HandleState status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var view StateView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	wantStateExp := stateTime.Add(12 * time.Hour)
	if !view.LoggedIn || view.CSRF != "csrf-token-1" || view.SessionExpiresAt == nil || !view.SessionExpiresAt.Equal(wantStateExp) {
		t.Fatalf("HandleState view = %+v, want logged_in + expires_at %v", view, wantStateExp)
	}
	if len(rec.Result().Cookies()) != 1 || rec.Result().Cookies()[0].Name != "__Host-persona_admin" {
		t.Fatalf("expected renewed cookie on HandleState, got %+v", rec.Result().Cookies())
	}
}

func TestAdminSessionSlidingRenewalShorterLifetimeAndPlaintext(t *testing.T) {
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cur := base
	now := func() time.Time { return cur }

	store := newRenewalMemStore("argon2-hash", now)
	admin := newRenewalTestAdmin(t, 4, store, now) // 4h lifetime => 2h threshold

	cookieVal := "lan-admin-cookie"
	if err := store.CreateAdminSession(context.Background(), db.AdminSession{
		IDHash:    SHA256Hex(cookieVal),
		CSRF:      "csrf-lan",
		ExpiresAt: base.Add(4 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	// 3h remaining (> 2h half-lifetime): no renewal.
	cur = base.Add(1 * time.Hour)
	rec := httptest.NewRecorder()
	if _, ok := admin.Session(rec, newAdminRequest(http.MethodGet, false, "persona_admin", cookieVal, "")); !ok {
		t.Fatal("expected valid session")
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("expected no renewal with 3h left on 4h session, got %+v", rec.Result().Cookies())
	}

	// 1h30m remaining (< 2h): renews with plaintext cookie attributes.
	cur = base.Add(2*time.Hour + 30*time.Minute)
	rec = httptest.NewRecorder()
	if _, ok := admin.Session(rec, newAdminRequest(http.MethodGet, false, "persona_admin", cookieVal, "")); !ok {
		t.Fatal("expected valid session")
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected 1 renewed cookie, got %d", len(cookies))
	}
	ck := cookies[0]
	if ck.Name != "persona_admin" || ck.Path != "/api/v1/admin/" || ck.Secure || !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.MaxAge != 4*3600 {
		t.Fatalf("unexpected plaintext renewed cookie: %+v", ck)
	}
}

func TestAdminSessionSlidingRenewalSecurityGuards(t *testing.T) {
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cur := base.Add(8 * time.Hour) // 4h left on a 12h session
	now := func() time.Time { return cur }

	store := newRenewalMemStore("argon2-hash", now)
	admin := newRenewalTestAdmin(t, 12, store, now)

	cookieVal := "guard-admin-cookie"
	hash := SHA256Hex(cookieVal)
	if err := store.CreateAdminSession(context.Background(), db.AdminSession{
		IDHash:    hash,
		CSRF:      "csrf-secret",
		ExpiresAt: base.Add(12 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. CurrentSession is read-only (used by read-only session checks) and never renews.
	if s, err := admin.CurrentSession(newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieVal, "")); err != nil || s == nil {
		t.Fatalf("CurrentSession = %v, %v", s, err)
	}
	if store.extendCalls.Load() != 0 {
		t.Fatalf("CurrentSession must not renew, got %d calls", store.extendCalls.Load())
	}

	// 2. Write request without valid CSRF must NOT renew.
	rec := httptest.NewRecorder()
	if _, ok := admin.Session(rec, newAdminRequest(http.MethodPost, true, "__Host-persona_admin", cookieVal, "wrong-csrf")); !ok {
		t.Fatal("Session should still return session for caller's CSRF check")
	}
	if len(rec.Result().Cookies()) != 0 || store.extendCalls.Load() != 0 {
		t.Fatalf("POST with invalid CSRF must not renew: cookies=%d calls=%d", len(rec.Result().Cookies()), store.extendCalls.Load())
	}

	// 2b. Write request when stored session has an empty CSRF must NOT match an absent X-Persona-CSRF header.
	emptyCSRFCookie := "empty-csrf-cookie"
	if err := store.CreateAdminSession(context.Background(), db.AdminSession{
		IDHash:    SHA256Hex(emptyCSRFCookie),
		CSRF:      "",
		ExpiresAt: base.Add(12 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	if _, ok := admin.Session(rec, newAdminRequest(http.MethodPost, true, "__Host-persona_admin", emptyCSRFCookie, "")); !ok {
		t.Fatal("expected session lookup success for empty-CSRF defense test")
	}
	if len(rec.Result().Cookies()) != 0 || store.extendCalls.Load() != 0 {
		t.Fatalf("POST with empty stored CSRF and missing header must not renew: cookies=%d calls=%d", len(rec.Result().Cookies()), store.extendCalls.Load())
	}

	// 3. Duplicate cookie fails closed and never renews.
	dupReq := newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieVal, "")
	dupReq.AddCookie(&http.Cookie{Name: "__Host-persona_admin", Value: "other"})
	rec = httptest.NewRecorder()
	if _, ok := admin.Session(rec, dupReq); ok || rec.Code != http.StatusUnauthorized {
		t.Fatalf("duplicate cookie must fail 401, got ok=%v code=%d", ok, rec.Code)
	}
	if len(rec.Result().Cookies()) != 0 || store.extendCalls.Load() != 0 {
		t.Fatalf("duplicate cookie must not renew")
	}

	// 4. Store extension error does not fail request and does not block subsequent retry.
	store.extendErr = errors.New("transient db timeout")
	rec = httptest.NewRecorder()
	if _, ok := admin.Session(rec, newAdminRequest(http.MethodPost, true, "__Host-persona_admin", cookieVal, "csrf-secret")); !ok {
		t.Fatal("transient renewal error must not reject valid session")
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("failed extend must not emit Set-Cookie")
	}
	store.extendErr = nil

	// 5. Store returning extended=false (e.g., concurrently revoked) emits no cookie.
	store.extendFalse = true
	rec = httptest.NewRecorder()
	if _, ok := admin.Session(rec, newAdminRequest(http.MethodPost, true, "__Host-persona_admin", cookieVal, "csrf-secret")); !ok {
		t.Fatal("expected session lookup success")
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("extended=false must not emit Set-Cookie")
	}
	store.extendFalse = false

	// 6. Valid POST with matching CSRF now succeeds and renews.
	rec = httptest.NewRecorder()
	if _, ok := admin.Session(rec, newAdminRequest(http.MethodPost, true, "__Host-persona_admin", cookieVal, "csrf-secret")); !ok {
		t.Fatal("expected valid session")
	}
	if len(rec.Result().Cookies()) != 1 {
		t.Fatalf("expected renewed cookie on valid CSRF POST, got %d", len(rec.Result().Cookies()))
	}

	// 7. Expired session is rejected and never renewed.
	cur = base.Add(25 * time.Hour)
	rec = httptest.NewRecorder()
	if _, ok := admin.Session(rec, newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieVal, "")); ok || rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired session must be rejected 401, got ok=%v code=%d", ok, rec.Code)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("expired session must not emit Set-Cookie")
	}

	// 8. Minimal store without extender or transaction degrades cleanly.
	cur = base.Add(8 * time.Hour)
	minBase := newRenewalMemStore("argon2-hash", now)
	_ = minBase.CreateAdminSession(context.Background(), db.AdminSession{
		IDHash:    hash,
		CSRF:      "csrf-secret",
		ExpiresAt: base.Add(12 * time.Hour),
	})
	minAdmin := newRenewalTestAdmin(t, 12, &minimalAdminStore{inner: minBase}, now)
	rec = httptest.NewRecorder()
	if _, ok := minAdmin.Session(rec, newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieVal, "")); !ok {
		t.Fatal("minimal store session must still authenticate")
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("minimal store must not emit Set-Cookie")
	}
}

func TestAdminSessionSlidingRenewalTxSQLFallback(t *testing.T) {
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cur := base.Add(9 * time.Hour)
	now := func() time.Time { return cur }

	inner := newRenewalMemStore("argon2-hash", now)
	cookieVal := "tx-cookie"
	hash := SHA256Hex(cookieVal)
	_ = inner.CreateAdminSession(context.Background(), db.AdminSession{
		IDHash:    hash,
		CSRF:      "csrf-tx",
		ExpiresAt: base.Add(12 * time.Hour),
	})

	tx := &fakeRenewalTx{rows: 1}
	txStore := &txOnlyAdminStore{minimalAdminStore: &minimalAdminStore{inner: inner}, tx: tx}
	admin := newRenewalTestAdmin(t, 12, txStore, now)

	rec := httptest.NewRecorder()
	sess, ok := admin.Session(rec, newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieVal, ""))
	if !ok || sess == nil {
		t.Fatal("expected valid session")
	}
	if !strings.Contains(tx.sql, "UPDATE admin_sessions SET expires_at = $2") ||
		!strings.Contains(tx.sql, "expires_at > now()") ||
		!strings.Contains(tx.sql, "expires_at < $2") {
		t.Fatalf("unexpected SQL: %q", tx.sql)
	}
	if len(rec.Result().Cookies()) != 1 {
		t.Fatalf("expected 1 renewed cookie on tx rows=1, got %d", len(rec.Result().Cookies()))
	}

	// RowsAffected == 0 (revoked/expired concurrently) must emit no cookie.
	tx2 := &fakeRenewalTx{rows: 0}
	txStore2 := &txOnlyAdminStore{minimalAdminStore: &minimalAdminStore{inner: inner}, tx: tx2}
	admin2 := newRenewalTestAdmin(t, 12, txStore2, now)
	rec2 := httptest.NewRecorder()
	if _, ok := admin2.Session(rec2, newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieVal, "")); !ok {
		t.Fatal("expected valid session")
	}
	if len(rec2.Result().Cookies()) != 0 {
		t.Fatalf("expected no cookie when SQL UPDATE affected 0 rows")
	}
}

func TestAdminSessionSlidingRenewalConcurrentSingleFlight(t *testing.T) {
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cur := base.Add(8 * time.Hour) // 4h remaining
	now := func() time.Time { return cur }

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once

	store := newRenewalMemStore("argon2-hash", now)
	store.onExtend = func() {
		enterOnce.Do(func() { close(entered) })
		<-release
	}
	admin := newRenewalTestAdmin(t, 12, store, now)

	cookieVal := "concurrent-admin-cookie"
	if err := store.CreateAdminSession(context.Background(), db.AdminSession{
		IDHash:    SHA256Hex(cookieVal),
		CSRF:      "csrf-concurrent",
		ExpiresAt: base.Add(12 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	const workers = 16
	var wg sync.WaitGroup
	var cookiesEmitted atomic.Int32
	var nonWinnersDone atomic.Int32
	allNonWinnersDone := make(chan struct{})
	start := make(chan struct{})

	for range workers {
		wg.Go(func() {
			<-start
			rec := httptest.NewRecorder()
			sess, ok := admin.Session(rec, newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieVal, ""))
			if !ok || sess == nil {
				t.Errorf("concurrent request failed auth")
				return
			}
			if len(rec.Result().Cookies()) > 0 {
				cookiesEmitted.Add(1)
			} else if nonWinnersDone.Add(1) == workers-1 {
				close(allNonWinnersDone)
			}
		})
	}

	close(start)
	<-entered
	// Wait deterministically until every sibling goroutine has observed the in-flight renewal and finished.
	<-allNonWinnersDone
	close(release)
	wg.Wait()

	if got := store.extendCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 ExtendAdminSession call under %d concurrent requests, got %d", workers, got)
	}
	if got := cookiesEmitted.Load(); got != 1 {
		t.Fatalf("expected exactly 1 Set-Cookie under %d concurrent requests, got %d", workers, got)
	}
}

func TestAdminSessionRenewalCacheCleanupAndEviction(t *testing.T) {
	base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	cur := base.Add(8 * time.Hour)
	now := func() time.Time { return cur }

	pwHash, err := HashAdminPassword("Initial-Strong-Pass-123!")
	if err != nil {
		t.Fatal(err)
	}
	store := newRenewalMemStore(pwHash, now)
	admin := newRenewalTestAdmin(t, 12, store, now)

	cookieA := "session-cookie-a"
	cookieB := "session-cookie-b"
	hashA := SHA256Hex(cookieA)
	hashB := SHA256Hex(cookieB)
	for _, item := range []struct {
		hash string
		csrf string
	}{{hashA, "csrf-a"}, {hashB, "csrf-b"}} {
		if err := store.CreateAdminSession(context.Background(), db.AdminSession{
			IDHash:    item.hash,
			CSRF:      item.csrf,
			ExpiresAt: base.Add(12 * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Trigger renewal on both sessions so both populate admin.renewedAt.
	for _, ck := range []string{cookieA, cookieB} {
		rec := httptest.NewRecorder()
		if _, ok := admin.Session(rec, newAdminRequest(http.MethodGet, true, "__Host-persona_admin", ck, "")); !ok {
			t.Fatalf("expected valid session for %s", ck)
		}
		if len(rec.Result().Cookies()) != 1 {
			t.Fatalf("expected initial renewal cookie for %s", ck)
		}
	}

	// HandleLogout removes cookieA's cooldown entry while leaving cookieB intact.
	logoutRec := httptest.NewRecorder()
	admin.HandleLogout(logoutRec, newAdminRequest(http.MethodPost, true, "__Host-persona_admin", cookieA, "csrf-a"))
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("HandleLogout status = %d, body = %s", logoutRec.Code, logoutRec.Body.String())
	}
	admin.renewMu.Lock()
	_, hasA := admin.renewedAt[hashA]
	_, hasB := admin.renewedAt[hashB]
	admin.renewMu.Unlock()
	if hasA || !hasB {
		t.Fatalf("after HandleLogout: hasA=%v hasB=%v, want false/true", hasA, hasB)
	}

	// Re-create cookieA, renew it so both A and B are cached, then change password as B:
	// HandlePassword must clear other sessions (A) and keep only the active session (B).
	if err := store.CreateAdminSession(context.Background(), db.AdminSession{
		IDHash:    hashA,
		CSRF:      "csrf-a2",
		ExpiresAt: base.Add(12 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if _, ok := admin.Session(rec, newAdminRequest(http.MethodGet, true, "__Host-persona_admin", cookieA, "")); !ok {
		t.Fatal("expected valid recreated session A")
	}
	pwReq := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/admin/password",
		strings.NewReader(`{"current":"Initial-Strong-Pass-123!","new":"Rotated-Strong-Pass-456!"}`))
	pwReq.TLS = &tls.ConnectionState{}
	pwReq.RemoteAddr = "127.0.0.1:43210"
	pwReq.AddCookie(&http.Cookie{Name: "__Host-persona_admin", Value: cookieB})
	pwReq.Header.Set("Content-Type", "application/json")
	pwReq.Header.Set("X-Persona-CSRF", "csrf-b")
	pwRec := httptest.NewRecorder()
	admin.HandlePassword(pwRec, pwReq)
	if pwRec.Code != http.StatusOK {
		t.Fatalf("HandlePassword status = %d, body = %s", pwRec.Code, pwRec.Body.String())
	}
	admin.renewMu.Lock()
	_, hasA = admin.renewedAt[hashA]
	_, hasB = admin.renewedAt[hashB]
	admin.renewMu.Unlock()
	if hasA || !hasB {
		t.Fatalf("after HandlePassword: hasA=%v hasB=%v, want false/true", hasA, hasB)
	}

	// Cache eviction: first prune expired entries at capacity, then clear when all entries are still active.
	evictAdmin := newRenewalTestAdmin(t, 12, store, now)
	expiredAt := cur.Add(-2 * adminSessionRenewCooldown)
	for i := range adminSessionRenewCacheMax {
		evictAdmin.finishSessionRenew(SHA256Hex("expired-"+strconv.Itoa(i)), expiredAt, true)
	}
	evictAdmin.finishSessionRenew("fresh-after-expired", cur, true)
	evictAdmin.renewMu.Lock()
	gotAfterExpiredPrune := len(evictAdmin.renewedAt)
	_, hasFresh := evictAdmin.renewedAt["fresh-after-expired"]
	evictAdmin.renewMu.Unlock()
	if gotAfterExpiredPrune != 1 || !hasFresh {
		t.Fatalf("expired prune left len=%d hasFresh=%v, want 1/true", gotAfterExpiredPrune, hasFresh)
	}

	// Fill a fresh cache to capacity with active entries; inserting one more triggers full clear so size stays bounded.
	activeEvictAdmin := newRenewalTestAdmin(t, 12, store, now)
	for i := range adminSessionRenewCacheMax {
		activeEvictAdmin.finishSessionRenew(SHA256Hex("active-"+strconv.Itoa(i)), cur, true)
	}
	activeEvictAdmin.renewMu.Lock()
	gotAtCap := len(activeEvictAdmin.renewedAt)
	activeEvictAdmin.renewMu.Unlock()
	if gotAtCap != adminSessionRenewCacheMax {
		t.Fatalf("cache at capacity len=%d, want %d", gotAtCap, adminSessionRenewCacheMax)
	}
	activeEvictAdmin.finishSessionRenew("newest-active", cur, true)
	activeEvictAdmin.renewMu.Lock()
	gotAfterActiveClear := len(activeEvictAdmin.renewedAt)
	_, hasNewest := activeEvictAdmin.renewedAt["newest-active"]
	activeEvictAdmin.renewMu.Unlock()
	if gotAfterActiveClear != 1 || !hasNewest {
		t.Fatalf("active cap eviction left len=%d hasNewest=%v, want 1/true", gotAfterActiveClear, hasNewest)
	}
}
