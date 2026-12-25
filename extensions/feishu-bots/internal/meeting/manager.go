// Package meeting coordinates automatic and invite-driven Feishu VC meeting
// attendance across multiple bots, enforcing single-bot-per-meeting arbitration
// (Feishu allows only one bot per meeting at a time, error 121007), ingesting
// real-time vc.bot.meeting_activity_v1 events with deduplicated polling fallback,
// answering explicit wake-triggered read-only in-meeting questions inside a
// dedicated per-meeting non-main Persona conversation, and summarizing meetings
// on leave.
package meeting

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/proactive"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

const (
	defaultPollInterval    = 5 * time.Second
	defaultQAPollInterval  = 500 * time.Millisecond
	calendarRefreshLead    = 5 * time.Minute
	dedupFingerprintWindow = 15 * time.Second
	dedupRetentionWindow   = 30 * time.Minute
	maxDedupEntries        = 4000
	echoRetentionWindow    = 30 * time.Minute
	maxEchoEntries         = 64

	externalEventRetention   = 24 * time.Hour
	maxExternalEventEntries  = 2000
	codeMeetingAlreadyHasBot = 121007 // Feishu allows only one bot per meeting at a time

	maxInitialTranscriptLines = 120
	maxInitialTranscriptChars = 12000
	maxFollowUpTranscriptChar = 8000
	maxMeetingReplyRunes      = 800
	qaTurnTimeout             = 90 * time.Second

	maxMeetingDuration      = 4 * time.Hour
	statePersistEveryNLines = 10
	statePersistMinInterval = 15 * time.Second
	pollErrorLogMinInterval = 60 * time.Second
	defaultSummaryPollEvery = 2 * time.Second
	maxPersistedErrorRunes  = 400
	missingVCPermissionHint = "请检查飞书开放平台权限：为该机器人开通 vc:meeting.meetingevent:read 权限，并订阅 vc.bot.meeting_activity_v1、vc.bot.meeting_ended_v1 事件后重新发布应用。"
)

// CalendarTokenRefresher refreshes an expiring/missing calendar user access token for bot
// using its persisted refresh token, returning the refreshed token pair.
type CalendarTokenRefresher func(ctx context.Context, bot store.BotConfig) (feishu.UserOAuthToken, error)

// ScanSummary summarizes one calendar auto-join scan pass across all bots.
type ScanSummary struct {
	EnabledAutoJoinBots int      `json:"enabled_auto_join_bots"`
	ScannedBots         int      `json:"scanned_bots"`
	Joined              int      `json:"joined"`
	RefreshedBots       int      `json:"refreshed_bots"`
	MissingAuthBots     []string `json:"missing_auth_bots,omitempty"`
	AuthErrorBots       []string `json:"auth_error_bots,omitempty"`
}

// BotScanStatus captures the last calendar scan outcome for one bot (redacted, safe for UI/MCP).
type BotScanStatus struct {
	LastScanAt time.Time `json:"last_scan_at,omitzero"`
	Status     string    `json:"status,omitempty"` // ok | missing_auth | auth_expired | error | joined
	Joined     int       `json:"joined,omitempty"`
	Detail     string    `json:"detail,omitempty"`
}

// Manager owns active meeting sessions across all configured bots.
type Manager struct {
	store *store.Store
	hub   *hub.Client
	logf  func(string, ...any)

	now                func() time.Time
	pollInterval       time.Duration
	qaPollInterval     time.Duration
	summaryPollEvery   time.Duration
	statePersistEveryN int
	statePersistWindow time.Duration
	pollErrLogWindow   time.Duration
	calendarRefresh    CalendarTokenRefresher
	tokenRefusedCode   map[int]bool

	mu                sync.Mutex
	shutdownCtx       context.Context           // host/plugin lifecycle context; cancellation detaches watchLoops without leaving or finalizing
	activeByMeeting   map[string]*activeSession // meetingNo or meetingID -> session
	activeByBot       map[string]*activeSession // botID -> session
	joiningByMeeting  map[string]string         // meetingNo or meetingID -> botID currently executing join RPC
	joiningByBot      map[string]string         // botID -> lockKey currently executing join RPC
	seenEvents        map[string]time.Time      // calendar eventID -> joined at
	seenExternalEvts  map[string]time.Time      // external event_key -> processed at
	inFlightExtEvents map[string]struct{}       // external event_key currently being processed
	botIdentities     map[string]botIdentity    // botID -> Feishu open_id & app_name
	lastScanByBot     map[string]BotScanStatus  // botID -> most recent ScanAutoJoin status
}

type botIdentity struct {
	openID  string
	appName string
}

type transcriptEntry struct {
	Speaker string
	Text    string
	IsChat  bool
	At      time.Time
}

type fingerprintRecord struct {
	at         time.Time
	source     string
	hadEventID bool
}

type sentEchoRecord struct {
	norm string
	at   time.Time
}

type activeSession struct {
	record    store.MeetingRecord
	ctx       context.Context
	cancel    context.CancelFunc
	client    *feishu.Client
	bot       store.BotConfig
	meetingNo string

	mu                     sync.Mutex
	persistMu              sync.Mutex // serializes transcript JSONL appends and state.json writes for this session
	botOpenID              string
	botAppName             string
	transcript             []transcriptEntry
	seenEventIDs           map[string]time.Time
	seenFingerprints       map[string]fingerprintRecord
	sentReplies            []sentEchoRecord
	qaSession              *hub.SessionRef
	lastSentTranscript     int
	qaInFlight             bool
	lastQATriggerAt        time.Time
	lastSavedLinesCount    int
	lastSavedAt            time.Time
	needsInitialStateFlush bool
	loggedFirstActivity    bool
	lastPollErrText        string
	lastPollErrLogAt       time.Time
	hasPollError           bool
	detached               bool
	finalized              bool

	qaWG sync.WaitGroup
}

func (sess *activeSession) recordSnapshot() store.MeetingRecord {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.record
}

// NewManager creates a multi-bot meeting coordinator.
func NewManager(st *store.Store, hc *hub.Client, logf func(string, ...any)) *Manager {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Manager{
		store:              st,
		hub:                hc,
		logf:               logf,
		now:                time.Now,
		pollInterval:       defaultPollInterval,
		qaPollInterval:     defaultQAPollInterval,
		summaryPollEvery:   defaultSummaryPollEvery,
		statePersistEveryN: statePersistEveryNLines,
		statePersistWindow: statePersistMinInterval,
		pollErrLogWindow:   pollErrorLogMinInterval,
		tokenRefusedCode: map[int]bool{
			99991661: true,
			99991663: true,
			99991664: true,
			99991668: true,
			99991677: true,
		},
		activeByMeeting:   map[string]*activeSession{},
		activeByBot:       map[string]*activeSession{},
		joiningByMeeting:  map[string]string{},
		joiningByBot:      map[string]string{},
		seenEvents:        map[string]time.Time{},
		seenExternalEvts:  map[string]time.Time{},
		inFlightExtEvents: map[string]struct{}{},
		botIdentities:     map[string]botIdentity{},
		lastScanByBot:     map[string]BotScanStatus{},
	}
}

// SetShutdownContext binds the plugin/host lifecycle context to the Manager.
// When ctx is canceled (for example, during a Hub upgrade or graceful extension restart),
// active watchLoops flush any dirty record metadata and exit cleanly while keeping
// meetings status="active" without calling BotLeaveMeeting or finalizing summaries.
func (m *Manager) SetShutdownContext(ctx context.Context) {
	m.mu.Lock()
	m.shutdownCtx = ctx
	m.mu.Unlock()
}

func (m *Manager) currentShutdownContext() context.Context {
	m.mu.Lock()
	ctx := m.shutdownCtx
	m.mu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// SetCalendarTokenRefresher configures how ScanAutoJoin refreshes expiring calendar OAuth tokens.
func (m *Manager) SetCalendarTokenRefresher(fn CalendarTokenRefresher) {
	m.mu.Lock()
	m.calendarRefresh = fn
	m.mu.Unlock()
}

// LastScanStatus returns the most recent calendar scan status recorded for botID.
func (m *Manager) LastScanStatus(botID string) (BotScanStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.lastScanByBot[strings.TrimSpace(botID)]
	return st, ok
}

func (m *Manager) recordBotScan(botID string, st BotScanStatus) {
	m.mu.Lock()
	m.lastScanByBot[botID] = st
	m.mu.Unlock()
}

// SetBotIdentity records a bot's Feishu open_id and app_name for self-echo
// suppression and mention/wake-word fallback matching.
func (m *Manager) SetBotIdentity(botID, openID, appName string) {
	botID = strings.TrimSpace(botID)
	openID = strings.TrimSpace(openID)
	appName = strings.TrimSpace(appName)
	if botID == "" {
		return
	}
	m.mu.Lock()
	id := m.botIdentities[botID]
	if openID != "" {
		id.openID = openID
	}
	if appName != "" {
		id.appName = appName
	}
	m.botIdentities[botID] = id
	sess := m.activeByBot[botID]
	m.mu.Unlock()

	if sess != nil {
		sess.mu.Lock()
		if openID != "" {
			sess.botOpenID = openID
		}
		if appName != "" {
			sess.botAppName = appName
		}
		sess.mu.Unlock()
	}
}

// MatchesTitle reports whether a meeting title matches cfg's include/exclude keyword rules.
func MatchesTitle(cfg store.MeetingConfig, title string) bool {
	lower := strings.ToLower(strings.TrimSpace(title))
	for _, ex := range cfg.ExcludeKeywords {
		if kw := strings.ToLower(strings.TrimSpace(ex)); kw != "" && strings.Contains(lower, kw) {
			return false
		}
	}
	if len(cfg.TitleKeywords) == 0 {
		return true
	}
	for _, inc := range cfg.TitleKeywords {
		if kw := strings.ToLower(strings.TrimSpace(inc)); kw != "" && strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// JoinByInvite handles vc.bot.meeting_invited_v1 for one bot (owner-only when OwnerOpenID is set).
func (m *Manager) JoinByInvite(ctx context.Context, bot store.BotConfig, client *feishu.Client, ev feishu.MeetingInvitedEvent) (store.MeetingRecord, error) {
	if !bot.Meeting.AcceptInvites {
		return store.MeetingRecord{}, fmt.Errorf("bot %q has meeting invites disabled", bot.ID)
	}
	if bot.OwnerOpenID != "" && ev.Inviter.OpenID != "" && ev.Inviter.OpenID != bot.OwnerOpenID {
		return store.MeetingRecord{}, fmt.Errorf("meeting invite ignored: inviter %s is not owner", ev.Inviter.OpenID)
	}
	return m.join(ctx, bot, client, ev.CallID, feishu.ExtractMeetingNo(ev.MeetingNo), "", ev.Topic, ev.MeetingID)
}

// JoinByNumber joins a live meeting by 9-digit meeting number (manual MCP tool or calendar auto-join).
func (m *Manager) JoinByNumber(ctx context.Context, bot store.BotConfig, client *feishu.Client, meetingNo, password, topic string) (store.MeetingRecord, error) {
	no := feishu.ExtractMeetingNo(meetingNo)
	if no == "" {
		return store.MeetingRecord{}, fmt.Errorf("invalid Feishu meeting number %q (expected 9 digits)", meetingNo)
	}
	return m.join(ctx, bot, client, "", no, password, topic, "")
}

func (m *Manager) join(ctx context.Context, bot store.BotConfig, client *feishu.Client, callID, meetingNo, password, topic, hintMeetingID string) (store.MeetingRecord, error) {
	lockKey := meetingNo
	if lockKey == "" {
		lockKey = hintMeetingID
	}

	m.mu.Lock()
	if existing := m.activeByBot[bot.ID]; existing != nil {
		m.mu.Unlock()
		rec := existing.recordSnapshot()
		return rec, fmt.Errorf("bot %q is already attending meeting %s", bot.ID, rec.MeetingID)
	}
	if _, joining := m.joiningByBot[bot.ID]; joining {
		m.mu.Unlock()
		return store.MeetingRecord{}, fmt.Errorf("bot %q is already joining a meeting", bot.ID)
	}
	if lockKey != "" {
		if holder := m.activeByMeeting[lockKey]; holder != nil {
			m.mu.Unlock()
			rec := holder.recordSnapshot()
			return rec, fmt.Errorf("meeting %s is already attended by bot %q (single-bot arbitration)", lockKey, holder.bot.ID)
		}
		if holderBot, joining := m.joiningByMeeting[lockKey]; joining {
			m.mu.Unlock()
			return store.MeetingRecord{}, fmt.Errorf("meeting %s is already being joined by bot %q (single-bot arbitration)", lockKey, holderBot)
		}
	}
	m.joiningByBot[bot.ID] = lockKey
	if lockKey != "" {
		m.joiningByMeeting[lockKey] = bot.ID
	}
	id := m.botIdentities[bot.ID]
	m.mu.Unlock()

	releaseReservation := func() {
		m.mu.Lock()
		delete(m.joiningByBot, bot.ID)
		if lockKey != "" && m.joiningByMeeting[lockKey] == bot.ID {
			delete(m.joiningByMeeting, lockKey)
		}
		m.mu.Unlock()
	}

	meetingID, err := client.BotJoinMeeting(ctx, callID, meetingNo, password)
	rec := store.MeetingRecord{
		ID:        store.NewID("mt"),
		BotID:     bot.ID,
		MeetingID: meetingID,
		MeetingNo: meetingNo,
		Topic:     topic,
		JoinedAt:  m.now().UTC(),
	}
	if err != nil {
		releaseReservation()
		rec.Status = "failed"
		rec.Error = err.Error()
		rec.EndedAt = m.now().UTC()
		_ = m.store.SaveMeeting(rec)
		return rec, err
	}

	rec.Status = "active"
	_ = m.store.SaveMeeting(rec)

	sctx, cancel := context.WithCancel(context.Background())
	sess := &activeSession{
		record:           rec,
		ctx:              sctx,
		cancel:           cancel,
		client:           client,
		bot:              bot,
		meetingNo:        meetingNo,
		botOpenID:        id.openID,
		botAppName:       id.appName,
		seenEventIDs:     map[string]time.Time{},
		seenFingerprints: map[string]fingerprintRecord{},
		lastSavedAt:      rec.JoinedAt,
	}

	greeting := strings.TrimSpace(bot.Meeting.Greeting)
	if greeting != "" {
		// Record greeting before sending so push/poll echo can never wake the bot.
		sess.recordSentEcho(greeting, m.now())
	}

	m.mu.Lock()
	delete(m.joiningByBot, bot.ID)
	if lockKey != "" && m.joiningByMeeting[lockKey] == bot.ID {
		delete(m.joiningByMeeting, lockKey)
	}
	m.activeByBot[bot.ID] = sess
	m.activeByMeeting[meetingID] = sess
	if meetingNo != "" {
		m.activeByMeeting[meetingNo] = sess
	}
	m.mu.Unlock()

	if greeting != "" {
		_ = client.BotMeetingMessage(ctx, meetingID, greeting, "greet-"+rec.ID)
	}

	go m.watchLoop(sctx, m.currentShutdownContext(), sess, maxMeetingDuration, false)
	return rec, nil
}

// RecoverActiveMeetings scans persisted MeetingRecord entries stuck in status "active"
// after a hub or extension restart. For each record it reloads persisted transcript lines
// from disk, then either:
//   - converges expired (>= 4h), duplicate, or unavailable-bot records cleanly to "ended"
//     (attempting best-effort summary generation when transcript lines exist and summary is empty), or
//   - re-registers in-window sessions with an available bot client and resumes watchLoop
//     from the persisted PollPageToken for the remaining meeting deadline.
//
// Returns the number of live sessions resumed.
func (m *Manager) RecoverActiveMeetings(
	ctx context.Context,
	bots []store.BotConfig,
	clientOf func(store.BotConfig) *feishu.Client,
) int {
	if m.store == nil {
		return 0
	}
	if ctx == nil {
		ctx = m.currentShutdownContext()
	} else {
		m.mu.Lock()
		if m.shutdownCtx == nil {
			m.shutdownCtx = ctx
		}
		m.mu.Unlock()
	}
	if ctx.Err() != nil {
		return 0
	}

	botByID := make(map[string]store.BotConfig, len(bots))
	for _, b := range bots {
		botByID[b.ID] = b
	}

	now := m.now().UTC()
	records := m.store.ListMeetings("") // newest first
	resumed := 0

	for _, rec := range records {
		if ctx.Err() != nil {
			return resumed
		}
		if rec.Status != "active" {
			continue
		}

		// Reload persisted transcript entries first so neither resumed nor converged meetings lose lines.
		var persisted []store.TranscriptEntry
		if loaded, err := m.store.LoadAllMeetingTranscript(rec.ID); err != nil {
			m.logf("feishu-bots [%s]: load persisted transcript for meeting %s (%s) failed: %v", rec.BotID, rec.ID, rec.MeetingID, err)
		} else {
			persisted = loaded
		}
		entries := make([]transcriptEntry, 0, len(persisted))
		for _, e := range persisted {
			entries = append(entries, transcriptEntry{
				Speaker: e.Speaker,
				Text:    e.Text,
				IsChat:  e.IsChat,
				At:      e.At,
			})
		}
		if len(entries) > rec.LinesCount {
			rec.LinesCount = len(entries)
		}

		// Determine remaining time budget (max 4h from JoinedAt).
		var remaining time.Duration
		if !rec.JoinedAt.IsZero() {
			remaining = maxMeetingDuration - now.Sub(rec.JoinedAt)
		} else {
			// Legacy/corrupt record missing JoinedAt: converge rather than looping forever.
			remaining = 0
		}

		bot, hasBot := botByID[rec.BotID]
		var client *feishu.Client
		if hasBot && bot.Enabled && clientOf != nil && strings.TrimSpace(rec.MeetingID) != "" {
			client = clientOf(bot)
		}

		if remaining <= 0 || !hasBot || !bot.Enabled || client == nil {
			// Guard against disrupting a live session that already owns this record or meeting
			// (for example, an older expired record sharing a MeetingID with a newer resumed/live session,
			// or a freshly joined session captured in ListMeetings during async recovery).
			if m.isRecordOwnedByActiveSession(rec) {
				continue
			}
			leaveMeeting := remaining <= 0 && !m.isMeetingHeldByActiveOrJoining(rec.MeetingID, rec.MeetingNo)
			reason := "expired"
			if remaining > 0 {
				if !hasBot || !bot.Enabled {
					reason = "bot unavailable or disabled"
				} else if strings.TrimSpace(rec.MeetingID) == "" {
					reason = "missing meeting_id"
				} else {
					reason = "bot credentials unavailable"
				}
			}
			m.logf("feishu-bots [%s]: converging stale active meeting %s (%s) to ended (%s, lines=%d)", rec.BotID, rec.ID, rec.MeetingID, reason, len(entries))
			m.convergeStaleRecord(rec, bot, hasBot, client, entries, leaveMeeting)
			continue
		}

		// Register in active maps with single-bot and single-meeting mutual exclusion
		// (checking both active and in-flight joining reservations so recovery never
		// races a concurrent JoinByInvite/JoinByNumber). Because ListMeetings returns
		// newest first, any older duplicate active record is converged to ended, while
		// a session that is ALREADY running for this exact record.ID is simply skipped.
		// Keep sess.ctx independent from the plugin lifecycle ctx: sess.cancel signals
		// explicit meeting termination (Leave / OnMeetingEnded), whereas ctx cancellation
		// detaches watchLoop without leaving or finalizing the meeting.
		sctx, cancel := context.WithCancel(context.Background())
		sess := &activeSession{
			record:                 rec,
			ctx:                    sctx,
			cancel:                 cancel,
			client:                 client,
			bot:                    bot,
			meetingNo:              rec.MeetingNo,
			transcript:             entries,
			seenEventIDs:           map[string]time.Time{},
			seenFingerprints:       map[string]fingerprintRecord{},
			lastSavedLinesCount:    rec.LinesCount,
			lastSavedAt:            now,
			needsInitialStateFlush: true,
			loggedFirstActivity:    len(entries) > 0,
			hasPollError:           strings.HasPrefix(rec.Error, "poll: "),
		}
		seedDedupFromPersisted(sess, persisted)

		m.mu.Lock()
		activeBotSess := m.activeByBot[bot.ID]
		activeMtIDSess := m.activeByMeeting[rec.MeetingID]
		var activeMtNoSess *activeSession
		if rec.MeetingNo != "" {
			activeMtNoSess = m.activeByMeeting[rec.MeetingNo]
		}
		sameRecordRunning := (activeBotSess != nil && activeBotSess.record.ID == rec.ID) ||
			(activeMtIDSess != nil && activeMtIDSess.record.ID == rec.ID) ||
			(activeMtNoSess != nil && activeMtNoSess.record.ID == rec.ID)

		_, botJoining := m.joiningByBot[bot.ID]
		_, mtIDJoining := m.joiningByMeeting[rec.MeetingID]
		mtNoJoining := false
		if rec.MeetingNo != "" {
			_, mtNoJoining = m.joiningByMeeting[rec.MeetingNo]
		}
		conflict := !sameRecordRunning && (activeBotSess != nil ||
			botJoining ||
			activeMtIDSess != nil ||
			mtIDJoining ||
			(rec.MeetingNo != "" && (activeMtNoSess != nil || mtNoJoining)))
		if !sameRecordRunning && !conflict {
			if id, ok := m.botIdentities[bot.ID]; ok {
				sess.botOpenID = id.openID
				sess.botAppName = id.appName
			}
			m.activeByBot[bot.ID] = sess
			m.activeByMeeting[rec.MeetingID] = sess
			if rec.MeetingNo != "" {
				m.activeByMeeting[rec.MeetingNo] = sess
			}
		}
		m.mu.Unlock()

		if sameRecordRunning {
			cancel()
			continue
		}

		if conflict {
			cancel()
			m.logf("feishu-bots [%s]: converging duplicate active meeting %s (%s) to ended", rec.BotID, rec.ID, rec.MeetingID)
			m.convergeStaleRecord(rec, bot, hasBot, client, entries, false)
			continue
		}

		m.logf("feishu-bots [%s]: recovered active meeting %s (meeting_id=%s, lines=%d, remaining=%s)",
			bot.ID, rec.ID, rec.MeetingID, len(entries), remaining.Round(time.Second))
		resumed++
		go m.watchLoop(sctx, ctx, sess, remaining, true)
	}
	return resumed
}

func seedDedupFromPersisted(sess *activeSession, persisted []store.TranscriptEntry) {
	if len(persisted) == 0 {
		return
	}
	// Seed event_ids and fingerprints from persisted entries (bounded to newest maxDedupEntries)
	// so resumed polling does not re-ingest already-persisted lines.
	start := 0
	if len(persisted) > maxDedupEntries {
		start = len(persisted) - maxDedupEntries
	}
	for _, e := range persisted[start:] {
		if id := strings.TrimSpace(e.EventID); id != "" {
			sess.seenEventIDs[id] = e.At
		}
		fp := activityFingerprint(e.Speaker, e.Text, e.IsChat)
		sess.seenFingerprints[fp] = fingerprintRecord{
			at:         e.At,
			source:     "persisted",
			hadEventID: strings.TrimSpace(e.EventID) != "",
		}
	}
}

func (m *Manager) isRecordOwnedByActiveSession(rec store.MeetingRecord) bool {
	if rec.ID == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.activeByBot[rec.BotID]; s != nil && s.record.ID == rec.ID {
		return true
	}
	if rec.MeetingID != "" {
		if s := m.activeByMeeting[rec.MeetingID]; s != nil && s.record.ID == rec.ID {
			return true
		}
	}
	if rec.MeetingNo != "" {
		if s := m.activeByMeeting[rec.MeetingNo]; s != nil && s.record.ID == rec.ID {
			return true
		}
	}
	return false
}

func (m *Manager) isMeetingHeldByActiveOrJoining(meetingID, meetingNo string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if meetingID != "" {
		if m.activeByMeeting[meetingID] != nil {
			return true
		}
		if _, joining := m.joiningByMeeting[meetingID]; joining {
			return true
		}
	}
	if meetingNo != "" {
		if m.activeByMeeting[meetingNo] != nil {
			return true
		}
		if _, joining := m.joiningByMeeting[meetingNo]; joining {
			return true
		}
	}
	return false
}

func (m *Manager) convergeStaleRecord(rec store.MeetingRecord, bot store.BotConfig, hasBot bool, client *feishu.Client, entries []transcriptEntry, leaveMeeting bool) {
	if m.isRecordOwnedByActiveSession(rec) {
		return
	}
	if leaveMeeting && client != nil && strings.TrimSpace(rec.MeetingID) != "" && !m.isMeetingHeldByActiveOrJoining(rec.MeetingID, rec.MeetingNo) {
		lctx, lcancel := context.WithTimeout(context.Background(), 15*time.Second)
		if lerr := client.BotLeaveMeeting(lctx, rec.MeetingID); lerr != nil && !isMeetingEndedError(lerr) {
			m.logf("feishu-bots [%s]: leave expired meeting %s failed: %v", rec.BotID, rec.MeetingID, lerr)
		}
		lcancel()
	}

	lines := formatTranscriptLines(entries)
	rec.Status = "ended"
	if rec.EndedAt.IsZero() {
		rec.EndedAt = m.now().UTC()
	}
	if len(lines) > rec.LinesCount {
		rec.LinesCount = len(lines)
	}
	if len(lines) > 0 && strings.TrimSpace(rec.Summary) == "" && m.hub != nil && m.hub.Ready() {
		if !hasBot {
			bot = store.BotConfig{ID: rec.BotID, Name: rec.BotID}
		}
		if sum, err := m.generateAndDeliverSummary(rec, bot, client, lines); err != nil {
			m.logf("feishu-bots [%s]: stale meeting %s summary recovery failed: %v", rec.BotID, rec.ID, err)
			rec.Error = truncateError("summary: " + err.Error())
		} else if sum != "" {
			rec.Summary = sum
			if strings.HasPrefix(rec.Error, "poll: ") || strings.HasPrefix(rec.Error, "summary: ") {
				rec.Error = ""
			}
		}
	}
	// Revalidate ownership right before persisting so an async concurrent join for this record
	// can never be overwritten with status "ended".
	if m.isRecordOwnedByActiveSession(rec) {
		return
	}
	if err := m.store.SaveMeeting(rec); err != nil {
		m.logf("feishu-bots [%s]: save converged meeting %s failed: %v", rec.BotID, rec.ID, err)
	}
}

// OnMeetingActivity ingests a real-time vc.bot.meeting_activity_v1 push event into
// the matching active meeting session (sharing deduplication with polling fallback).
func (m *Manager) OnMeetingActivity(botID, botOpenID, botAppName string, ev feishu.MeetingActivityEvent) {
	if botID != "" && (botOpenID != "" || botAppName != "") {
		m.SetBotIdentity(botID, botOpenID, botAppName)
	}
	meetingID := strings.TrimSpace(ev.MeetingID)
	if meetingID == "" {
		return
	}
	m.mu.Lock()
	sess := m.activeByMeeting[meetingID]
	m.mu.Unlock()
	if sess == nil {
		return
	}
	if botID != "" && sess.bot.ID != botID {
		return
	}
	if ev.Source == "" {
		ev.Source = "push"
	}
	m.ingestActivity(sess, ev)
}

// OnMeetingEnded finalizes an active session when vc.bot.meeting_ended_v1 arrives.
func (m *Manager) OnMeetingEnded(meetingID string) {
	m.mu.Lock()
	sess := m.activeByMeeting[meetingID]
	m.mu.Unlock()
	if sess != nil {
		sess.cancel()
	}
}

// Leave stops a bot's active meeting session and calls BotLeaveMeeting.
func (m *Manager) Leave(ctx context.Context, botID, meetingID string) error {
	m.mu.Lock()
	var sess *activeSession
	if meetingID != "" {
		sess = m.activeByMeeting[meetingID]
	} else {
		sess = m.activeByBot[botID]
	}
	m.mu.Unlock()
	if sess == nil {
		return nil
	}
	sess.cancel()
	return sess.client.BotLeaveMeeting(ctx, sess.record.MeetingID)
}

// ScanAutoJoin checks each auto-join-enabled bot's upcoming Feishu calendar meetings
// and joins any meeting starting within [-15m, +2m] that matches the bot's title rules.
func (m *Manager) ScanAutoJoin(ctx context.Context, bots []store.BotConfig, clientOf func(store.BotConfig) *feishu.Client) int {
	return m.ScanAutoJoinWithSummary(ctx, bots, clientOf).Joined
}

// ScanAutoJoinWithSummary runs calendar auto-join across all enabled bots, refreshing expiring
// OAuth user tokens when a refresher is configured, and returns structured diagnostics.
func (m *Manager) ScanAutoJoinWithSummary(ctx context.Context, bots []store.BotConfig, clientOf func(store.BotConfig) *feishu.Client) ScanSummary {
	now := m.now().UTC()
	from := now.Add(-15 * time.Minute)
	to := now.Add(3 * time.Minute)
	var summary ScanSummary

	m.mu.Lock()
	refresher := m.calendarRefresh
	m.mu.Unlock()

	for _, bot := range bots {
		if !bot.Enabled || !bot.Meeting.AutoJoin {
			continue
		}
		summary.EnabledAutoJoinBots++

		userToken := strings.TrimSpace(bot.Meeting.CalendarUserToken)
		refreshToken := strings.TrimSpace(bot.Meeting.CalendarRefreshToken)
		if userToken == "" && refreshToken == "" {
			summary.MissingAuthBots = append(summary.MissingAuthBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "missing_auth",
				Detail:     "尚未授权飞书日历",
			})
			continue
		}
		if store.IsSealed(userToken) || store.IsSealed(refreshToken) || (m.store != nil && m.store.BotSecretError(bot.ID) != "") {
			summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "日历凭据已锁定，请检查加密密钥",
			})
			continue
		}

		// Refresh proactively when access token is missing or expiring within calendarRefreshLead.
		needsRefresh := refreshToken != "" && (userToken == "" || (!bot.Meeting.CalendarTokenExpiresAt.IsZero() && !bot.Meeting.CalendarTokenExpiresAt.After(now.Add(calendarRefreshLead))))
		if needsRefresh && refresher != nil {
			refreshedBot, ok := m.refreshCalendarToken(ctx, bot, refresher, now)
			if !ok {
				summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
				continue
			}
			bot = refreshedBot
			userToken = strings.TrimSpace(bot.Meeting.CalendarUserToken)
			summary.RefreshedBots++
		}
		if userToken == "" {
			summary.MissingAuthBots = append(summary.MissingAuthBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "missing_auth",
				Detail:     "日历访问令牌缺失，请重新授权",
			})
			continue
		}

		client := clientOf(bot)
		if client == nil {
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "缺少应用凭据，无法创建飞书客户端",
			})
			continue
		}

		summary.ScannedBots++
		calID, err := client.PrimaryCalendarIDAsUser(ctx, userToken)
		if err != nil && !needsRefresh && refreshToken != "" && refresher != nil && m.isTokenRefused(err) {
			if refreshedBot, ok := m.refreshCalendarToken(ctx, bot, refresher, now); ok {
				bot = refreshedBot
				userToken = strings.TrimSpace(bot.Meeting.CalendarUserToken)
				summary.RefreshedBots++
				calID, err = client.PrimaryCalendarIDAsUser(ctx, userToken)
			} else {
				summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
				continue
			}
		}
		if err != nil {
			m.logf("feishu-bots [%s]: calendar primary error: %v", bot.ID, err)
			summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "读取主日历失败：" + err.Error(),
			})
			continue
		}

		upcoming, err := client.UpcomingMeetingsAsUser(ctx, userToken, calID, from, to)
		if err != nil {
			m.logf("feishu-bots [%s]: calendar upcoming error: %v", bot.ID, err)
			summary.AuthErrorBots = append(summary.AuthErrorBots, bot.ID)
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "读取日历会议失败：" + err.Error(),
			})
			continue
		}

		botJoined := 0
		for _, mt := range upcoming {
			if !MatchesTitle(bot.Meeting, mt.Summary) {
				continue
			}
			// Only join meetings that are live or starting within 2 minutes.
			if mt.StartAt.After(now.Add(2*time.Minute)) || mt.EndAt.Before(now) {
				continue
			}
			m.mu.Lock()
			_, already := m.seenEvents[mt.EventID]
			m.mu.Unlock()
			if already {
				continue
			}
			if _, err := m.JoinByNumber(ctx, bot, client, mt.MeetingNo, "", mt.Summary); err != nil {
				m.logf("feishu-bots [%s]: auto-join meeting %s (%s) skipped: %v", bot.ID, mt.MeetingNo, mt.Summary, err)
				continue
			}
			m.mu.Lock()
			m.seenEvents[mt.EventID] = now
			m.mu.Unlock()
			botJoined++
			summary.Joined++
			break // one meeting per bot at a time
		}
		if botJoined > 0 {
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "joined",
				Joined:     botJoined,
				Detail:     fmt.Sprintf("已自动加入 %d 场会议", botJoined),
			})
		} else {
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "ok",
				Detail:     fmt.Sprintf("已扫描 %d 场日程，暂无待加入会议", len(upcoming)),
			})
		}
	}
	return summary
}

func (m *Manager) isTokenRefused(err error) bool {
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) {
		return m.tokenRefusedCode[apiErr.Code]
	}
	return false
}

func (m *Manager) refreshCalendarToken(ctx context.Context, bot store.BotConfig, refresher CalendarTokenRefresher, now time.Time) (store.BotConfig, bool) {
	tok, err := refresher(ctx, bot)
	if err != nil {
		m.logf("feishu-bots [%s]: calendar token refresh failed: %v", bot.ID, err)
		if feishu.IsInvalidGrant(err) {
			// Refresh token expired/revoked/rotated: clear dead tokens and record a clear re-auth state
			// so subsequent scans do not loop indefinitely against Feishu's token endpoint.
			msg := "飞书日历授权已失效，请重新点击一键授权飞书日历（" + err.Error() + "）"
			if m.store != nil {
				if cleared, cerr := m.store.ClearBotCalendarAuth(bot.ID); cerr == nil {
					cleared.Meeting.CalendarAuthError = msg
					_, _ = m.store.UpsertBot(cleared)
				}
			}
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "auth_expired",
				Detail:     msg,
			})
		} else {
			m.recordBotScan(bot.ID, BotScanStatus{
				LastScanAt: now,
				Status:     "error",
				Detail:     "刷新飞书日历令牌失败：" + err.Error(),
			})
		}
		return bot, false
	}

	updated := bot
	if m.store != nil {
		if latest, ok := m.store.GetBot(bot.ID); ok {
			updated = latest
		}
	}
	updated.Meeting.CalendarUserToken = strings.TrimSpace(tok.AccessToken)
	if strings.TrimSpace(tok.RefreshToken) != "" {
		updated.Meeting.CalendarRefreshToken = strings.TrimSpace(tok.RefreshToken)
	}
	updated.Meeting.CalendarTokenExpiresAt = tok.ExpiresAt.UTC()
	updated.Meeting.CalendarAuthError = ""
	if m.store != nil {
		if saved, serr := m.store.UpsertBot(updated); serr != nil {
			m.logf("feishu-bots [%s]: persist refreshed calendar token failed: %v", bot.ID, serr)
		} else {
			updated = saved
		}
	}
	return updated, true
}

func (m *Manager) watchLoop(ctx, shutdownCtx context.Context, sess *activeSession, deadline time.Duration, immediatePoll bool) {
	if shutdownCtx == nil {
		shutdownCtx = context.Background()
	}
	defer func() {
		m.mu.Lock()
		if m.activeByBot[sess.bot.ID] == sess {
			delete(m.activeByBot, sess.bot.ID)
		}
		if m.activeByMeeting[sess.record.MeetingID] == sess {
			delete(m.activeByMeeting, sess.record.MeetingID)
		}
		if sess.meetingNo != "" && m.activeByMeeting[sess.meetingNo] == sess {
			delete(m.activeByMeeting, sess.meetingNo)
		}
		m.mu.Unlock()
	}()

	sess.mu.Lock()
	pageToken := sess.record.PollPageToken
	sess.mu.Unlock()

	interval := m.pollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	if deadline <= 0 {
		deadline = maxMeetingDuration
	}
	maxDeadline := time.NewTimer(deadline)
	defer maxDeadline.Stop()

	pollOnce := func() bool {
		if ctx.Err() != nil {
			m.finalize(sess)
			return true
		}
		if shutdownCtx.Err() != nil {
			m.detach(sess)
			return true
		}
		pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
		stopShutdownWatch := context.AfterFunc(shutdownCtx, pcancel)
		activities, next, ended, err := sess.client.PollMeetingActivities(pctx, sess.record.MeetingID, pageToken)
		stopShutdownWatch()
		pcancel()
		if err != nil {
			if ctx.Err() != nil {
				m.finalize(sess)
				return true
			}
			if shutdownCtx.Err() != nil {
				m.detach(sess)
				return true
			}
			if isMeetingEndedError(err) {
				m.logf("feishu-bots [%s]: meeting %s poll indicates meeting ended (%v); finalizing", sess.bot.ID, sess.record.MeetingID, err)
				m.finalize(sess)
				return true
			}
			m.handlePollError(sess, err)
			return false
		}

		for _, act := range activities {
			if m.ingestActivity(sess, act) {
				m.handlePollSuccess(sess, next)
				m.finalize(sess)
				return true
			}
		}
		m.handlePollSuccess(sess, next)
		pageToken = next
		if ended {
			m.finalize(sess)
			return true
		}
		return false
	}

	if immediatePoll {
		if pollOnce() {
			return
		}
	}

	for {
		select {
		case <-ctx.Done():
			m.finalize(sess)
			return
		case <-shutdownCtx.Done():
			if ctx.Err() != nil {
				m.finalize(sess)
				return
			}
			m.detach(sess)
			return
		case <-maxDeadline.C:
			m.finalize(sess)
			return
		case <-ticker.C:
			if pollOnce() {
				return
			}
		}
	}
}

func isMeetingEndedError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case 20001, 121001, 121002, 121004, 121005, 121006, 121008, 122001, 131006:
			return true
		}
	}
	raw := err.Error()
	lower := strings.ToLower(raw)
	if strings.Contains(raw, "20001") || strings.Contains(raw, "131006") {
		return true
	}
	if strings.Contains(lower, "http 404") || strings.Contains(lower, "status 404") || strings.Contains(lower, "404 not found") {
		return true
	}
	for _, marker := range []string{
		"meeting has ended",
		"meeting already ended",
		"meeting is ended",
		"meeting ended",
		"meeting status unexpected",
		"meeting not found",
		"meeting does not exist",
		"meeting not exist",
		"bot not in meeting",
		"bot is not in the meeting",
		"bot has left",
		"not in meeting",
		"not in the meeting",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	for _, zh := range []string{
		"会议已结束",
		"会议不存在",
		"机器人不在会议中",
		"未加入会议",
		"已离开会议",
	} {
		if strings.Contains(raw, zh) {
			return true
		}
	}
	return false
}

func isPermissionScopeError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *feishu.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Code {
		case 99991672, 99991679, 99991668:
			return true
		}
	}
	raw := err.Error()
	lower := strings.ToLower(raw)
	if strings.Contains(raw, "99991672") || strings.Contains(raw, "99991679") {
		return true
	}
	for _, kw := range []string{
		"permission",
		"scope",
		"no authority",
		"access denied",
		"forbidden",
		"unauthorized",
		"http 403",
		"无权限",
		"权限不足",
		"没有权限",
	} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func formatPollError(err error) string {
	raw := strings.TrimSpace(err.Error())
	if isPermissionScopeError(err) {
		return truncateError("poll: " + raw + "；" + missingVCPermissionHint)
	}
	return truncateError("poll: " + raw)
}

func truncateError(msg string) string {
	msg = strings.TrimSpace(msg)
	r := []rune(msg)
	if len(r) <= maxPersistedErrorRunes {
		return msg
	}
	return strings.TrimSpace(string(r[:maxPersistedErrorRunes])) + "…"
}

func (m *Manager) handlePollError(sess *activeSession, err error) {
	now := m.now().UTC()
	formatted := formatPollError(err)
	logWindow := m.pollErrLogWindow
	if logWindow <= 0 {
		logWindow = pollErrorLogMinInterval
	}

	var shouldLog bool
	if m.store != nil {
		var (
			shouldSave bool
			recCopy    store.MeetingRecord
		)
		sess.persistMu.Lock()
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			if sess.lastPollErrLogAt.IsZero() || sess.lastPollErrText != formatted || now.Sub(sess.lastPollErrLogAt) >= logWindow {
				sess.lastPollErrText = formatted
				sess.lastPollErrLogAt = now
				shouldLog = true
			}
			if sess.record.Error != formatted {
				sess.record.Error = formatted
				sess.hasPollError = true
				recCopy = sess.record
				shouldSave = true
			} else {
				sess.hasPollError = true
			}
		}
		sess.mu.Unlock()
		if shouldSave {
			if serr := m.store.SaveMeeting(recCopy); serr != nil {
				m.logf("feishu-bots [%s]: persist poll error for meeting %s failed: %v", sess.bot.ID, sess.record.MeetingID, serr)
			}
		}
		sess.persistMu.Unlock()
	} else {
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			if sess.lastPollErrLogAt.IsZero() || sess.lastPollErrText != formatted || now.Sub(sess.lastPollErrLogAt) >= logWindow {
				sess.lastPollErrText = formatted
				sess.lastPollErrLogAt = now
				shouldLog = true
			}
			sess.record.Error = formatted
			sess.hasPollError = true
		}
		sess.mu.Unlock()
	}

	if shouldLog {
		m.logf("feishu-bots [%s]: meeting %s poll error: %s", sess.bot.ID, sess.record.MeetingID, formatted)
	}
}

func (m *Manager) handlePollSuccess(sess *activeSession, nextPageToken string) {
	sess.persistMu.Lock()
	defer sess.persistMu.Unlock()

	var (
		shouldSave bool
		recCopy    store.MeetingRecord
	)
	sess.mu.Lock()
	if !sess.finalized && !sess.detached {
		if nextPageToken != "" && sess.record.PollPageToken != nextPageToken {
			sess.record.PollPageToken = nextPageToken
			shouldSave = true
		}
		if sess.hasPollError || strings.HasPrefix(sess.record.Error, "poll: ") {
			sess.hasPollError = false
			sess.lastPollErrText = ""
			sess.lastPollErrLogAt = time.Time{}
			if strings.HasPrefix(sess.record.Error, "poll: ") {
				sess.record.Error = ""
				shouldSave = true
			}
		}
		if shouldSave {
			recCopy = sess.record
		}
	}
	sess.mu.Unlock()

	if shouldSave && m.store != nil {
		if err := m.store.SaveMeeting(recCopy); err != nil {
			m.logf("feishu-bots [%s]: persist poll state for meeting %s failed: %v", sess.bot.ID, sess.record.MeetingID, err)
		}
	}
}

// ingestActivity handles one normalized meeting activity event from either real-time
// push or fallback polling. Returns true if the meeting ended.
func (m *Manager) ingestActivity(sess *activeSession, ev feishu.MeetingActivityEvent) bool {
	if ev.IsEnded {
		sess.cancel()
		return true
	}

	rawText := strings.TrimSpace(ev.Text)
	if rawText == "" {
		return false
	}
	now := m.now()
	evAt := ev.Timestamp
	if evAt.IsZero() {
		evAt = now
	}
	source := strings.TrimSpace(ev.Source)
	if source == "" {
		source = "poll"
	}

	// Serialize transcript append + state persistence in arrival order so concurrent push
	// handlers never reorder JSONL lines or overwrite newer state / finalized status.
	sess.persistMu.Lock()

	sess.mu.Lock()
	if sess.finalized || sess.detached {
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return false
	}

	// Shared push + poll deduplication.
	if sess.isDuplicateLocked(ev, rawText, now) {
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return false
	}

	// Strict multi-layer self-echo suppression.
	if sess.isSelfEchoLocked(ev, rawText, now) {
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return false
	}

	speaker := strings.TrimSpace(ev.SpeakerName)
	entry := transcriptEntry{
		Speaker: speaker,
		Text:    rawText,
		IsChat:  ev.IsChat,
		At:      evAt.UTC(),
	}
	sess.transcript = append(sess.transcript, entry)
	// Keep LinesCount monotonically non-decreasing across restarts/compactions.
	linesCount := max(sess.record.LinesCount+1, len(sess.transcript))
	sess.record.LinesCount = linesCount
	sess.record.LastActivityAt = now.UTC()

	logFirst := false
	if !sess.loggedFirstActivity {
		sess.loggedFirstActivity = true
		logFirst = true
	}

	everyN := m.statePersistEveryN
	if everyN <= 0 {
		everyN = statePersistEveryNLines
	}
	persistWindow := m.statePersistWindow
	if persistWindow <= 0 {
		persistWindow = statePersistMinInterval
	}

	shouldPersistState := false
	var recCopy store.MeetingRecord
	if linesCount == 1 ||
		sess.needsInitialStateFlush ||
		linesCount-sess.lastSavedLinesCount >= everyN ||
		sess.lastSavedAt.IsZero() ||
		now.Sub(sess.lastSavedAt) >= persistWindow {
		sess.needsInitialStateFlush = false
		sess.lastSavedLinesCount = linesCount
		sess.lastSavedAt = now
		recCopy = sess.record
		shouldPersistState = true
	}
	recordID := sess.record.ID
	botID := sess.bot.ID
	meetingID := sess.record.MeetingID

	// Wake-only check: strictly opt-in, never unsolicited.
	var (
		launchQA    bool
		skipLogMsg  string
		existingRef *hub.SessionRef
		window      []transcriptEntry
		snapshotIdx int
		question    string
	)
	if sess.bot.Meeting.QAEnabled && m.hub != nil && m.hub.Ready() {
		q, triggered := matchWakeTrigger(sess.bot, sess.botOpenID, sess.botAppName, ev, rawText)
		if triggered {
			cooldown := time.Duration(sess.bot.Meeting.EffectiveQACooldown()) * time.Second
			switch {
			case sess.qaInFlight:
				skipLogMsg = fmt.Sprintf("feishu-bots [%s]: meeting %s Q&A skipped (turn already in flight)", botID, meetingID)
			case cooldown > 0 && !sess.lastQATriggerAt.IsZero() && now.Sub(sess.lastQATriggerAt) < cooldown:
				skipLogMsg = fmt.Sprintf("feishu-bots [%s]: meeting %s Q&A skipped (cooldown active)", botID, meetingID)
			default:
				sess.qaInFlight = true
				sess.lastQATriggerAt = now
				if sess.qaSession != nil {
					cp := *sess.qaSession
					existingRef = &cp
				}
				snapshotIdx = len(sess.transcript)
				if existingRef == nil {
					start := max(0, snapshotIdx-maxInitialTranscriptLines)
					window = append([]transcriptEntry(nil), sess.transcript[start:snapshotIdx]...)
				} else {
					start := sess.lastSentTranscript
					if start < 0 || start > snapshotIdx {
						start = snapshotIdx
					}
					window = append([]transcriptEntry(nil), sess.transcript[start:snapshotIdx]...)
				}
				question = q
				launchQA = true
				sess.qaWG.Add(1)
			}
		}
	}
	sess.mu.Unlock()

	m.persistActivityLocked(botID, meetingID, recordID, source, logFirst, store.TranscriptEntry{
		Speaker: speaker,
		Text:    rawText,
		IsChat:  ev.IsChat,
		At:      evAt.UTC(),
		EventID: strings.TrimSpace(ev.EventID),
	}, shouldPersistState, recCopy)
	sess.persistMu.Unlock()

	if skipLogMsg != "" {
		m.logf("%s", skipLogMsg)
	}
	if launchQA {
		go func() {
			defer sess.qaWG.Done()
			m.answerMeetingQuestion(sess, existingRef, window, snapshotIdx, speaker, question)
		}()
	}
	return false
}

func (m *Manager) persistActivityLocked(
	botID, meetingID, recordID, source string,
	logFirst bool,
	entry store.TranscriptEntry,
	shouldPersistState bool,
	recCopy store.MeetingRecord,
) {
	if logFirst {
		m.logf("feishu-bots [%s]: meeting %s first activity captured (source=%s)", botID, meetingID, source)
	}
	if m.store == nil {
		return
	}
	if err := m.store.AppendMeetingTranscript(recordID, entry); err != nil {
		m.logf("feishu-bots [%s]: append transcript for meeting %s (%s) failed: %v", botID, recordID, meetingID, err)
	}
	if shouldPersistState {
		if err := m.store.SaveMeeting(recCopy); err != nil {
			m.logf("feishu-bots [%s]: save meeting %s state failed: %v", botID, recordID, err)
		}
	}
}

func (sess *activeSession) isDuplicateLocked(ev feishu.MeetingActivityEvent, text string, now time.Time) bool {
	if len(sess.seenEventIDs) > maxDedupEntries {
		cutoff := now.Add(-dedupRetentionWindow)
		for k, t := range sess.seenEventIDs {
			if t.Before(cutoff) {
				delete(sess.seenEventIDs, k)
			}
		}
	}
	if len(sess.seenFingerprints) > maxDedupEntries {
		cutoff := now.Add(-dedupRetentionWindow)
		for k, rec := range sess.seenFingerprints {
			if rec.at.Before(cutoff) {
				delete(sess.seenFingerprints, k)
			}
		}
	}

	eventID := strings.TrimSpace(ev.EventID)
	if eventID != "" {
		if _, exists := sess.seenEventIDs[eventID]; exists {
			return true
		}
	}

	fp := activityFingerprint(ev.SpeakerName, text, ev.IsChat)
	if prev, ok := sess.seenFingerprints[fp]; ok && now.Sub(prev.at) <= dedupFingerprintWindow {
		// Deduplicate when event_id is missing on either side or when push and poll report the same activity.
		if eventID == "" || !prev.hadEventID || (ev.Source != "" && prev.source != "" && ev.Source != prev.source) {
			if eventID != "" {
				sess.seenEventIDs[eventID] = now
			}
			return true
		}
	}

	if eventID != "" {
		sess.seenEventIDs[eventID] = now
	}
	sess.seenFingerprints[fp] = fingerprintRecord{
		at:         now,
		source:     ev.Source,
		hadEventID: eventID != "",
	}
	return false
}

func (sess *activeSession) recordSentEcho(text string, now time.Time) {
	norm := normalizeWakeText(text)
	if norm == "" {
		return
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.recordSentEchoLocked(norm, now)
}

func (sess *activeSession) recordSentEchoLocked(norm string, now time.Time) {
	cutoff := now.Add(-echoRetentionWindow)
	kept := sess.sentReplies[:0]
	for _, r := range sess.sentReplies {
		if !r.at.Before(cutoff) {
			kept = append(kept, r)
		}
	}
	sess.sentReplies = append(kept, sentEchoRecord{norm: norm, at: now})
	if len(sess.sentReplies) > maxEchoEntries {
		sess.sentReplies = sess.sentReplies[len(sess.sentReplies)-maxEchoEntries:]
	}
}

func (sess *activeSession) isSelfEchoLocked(ev feishu.MeetingActivityEvent, rawText string, now time.Time) bool {
	if ev.IsBot {
		return true
	}
	if sess.botOpenID != "" && ev.SpeakerOpenID != "" && strings.EqualFold(strings.TrimSpace(ev.SpeakerOpenID), sess.botOpenID) {
		return true
	}

	norm := normalizeWakeText(rawText)
	if norm == "" {
		return false
	}
	cutoff := now.Add(-echoRetentionWindow)
	for _, sent := range sess.sentReplies {
		if sent.at.Before(cutoff) {
			continue
		}
		if norm == sent.norm {
			return true
		}
		// Guard against platforms truncating long bot replies in echo events.
		if len([]rune(norm)) >= 12 && strings.HasPrefix(sent.norm, norm) {
			return true
		}
		if len([]rune(sent.norm)) >= 12 && strings.HasPrefix(norm, sent.norm) {
			return true
		}
	}
	return false
}

func (m *Manager) answerMeetingQuestion(sess *activeSession, existingRef *hub.SessionRef, transcriptWindow []transcriptEntry, snapshotIdx int, speaker, question string) {
	answered := false
	defer func() {
		sess.mu.Lock()
		sess.qaInFlight = false
		if answered {
			sess.lastQATriggerAt = m.now()
		}
		sess.mu.Unlock()
	}()

	if sess.ctx.Err() != nil {
		return
	}
	shutdownCtx := m.currentShutdownContext()
	if shutdownCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(sess.ctx, qaTurnTimeout)
	defer cancel()
	stopShutdownWatch := context.AfterFunc(shutdownCtx, cancel)
	defer stopShutdownWatch()

	// Optional lightweight emoji acknowledgement on wake trigger (best-effort; never blocks Q&A).
	if ackEmoji := strings.TrimSpace(sess.bot.Meeting.AckReaction); ackEmoji != "" {
		ackCtx, ackCancel := context.WithTimeout(ctx, 5*time.Second)
		if err := sess.client.BotMeetingReaction(ackCtx, sess.record.MeetingID, ackEmoji, "ack-"+sess.record.ID+"-"+store.NewID("r")); err != nil {
			m.logf("feishu-bots [%s]: meeting %s ack reaction %q failed: %v", sess.bot.ID, sess.record.MeetingID, ackEmoji, err)
		}
		ackCancel()
	}

	pollInterval := m.qaPollInterval
	if pollInterval <= 0 {
		pollInterval = defaultQAPollInterval
	}

	var (
		ref         hub.SessionRef
		answer      string
		err         error
		clientMsgID string
	)

	if existingRef != nil && existingRef.SessionID != "" {
		clientMsgID = "mtqa-" + sess.record.ID + "-" + store.NewID("q")
		followPrompt := buildMeetingQAFollowUpPrompt(transcriptWindow, speaker, question)
		if sendErr := m.hub.SendMessage(ctx, *existingRef, followPrompt, clientMsgID); sendErr == nil {
			ref = *existingRef
			answer, err = m.hub.WaitForAnswer(ctx, ref, clientMsgID, pollInterval, nil)
		} else {
			m.logf("feishu-bots [%s]: meeting %s follow-up send failed (%v), opening fresh meeting session", sess.bot.ID, sess.record.MeetingID, sendErr)
			existingRef = nil
		}
	}

	if existingRef == nil {
		// Build initial window from the latest transcript lines in case we fell back from an expired session.
		initWindow := transcriptWindow
		if len(initWindow) == 0 {
			sess.mu.Lock()
			start := max(0, len(sess.transcript)-maxInitialTranscriptLines)
			initWindow = append([]transcriptEntry(nil), sess.transcript[start:]...)
			snapshotIdx = len(sess.transcript)
			sess.mu.Unlock()
		}
		prompt := buildMeetingQAInitialPrompt(sess.bot, sess.recordSnapshot(), initWindow, speaker, question)
		ref, err = m.startReadOnlyMeetingSession(ctx, sess.bot, prompt)
		if err == nil {
			sess.mu.Lock()
			cp := ref
			sess.qaSession = &cp
			if snapshotIdx > sess.lastSentTranscript {
				sess.lastSentTranscript = snapshotIdx
			}
			sess.mu.Unlock()
			answer, err = m.hub.WaitForAnswer(ctx, ref, "", pollInterval, nil)
		}
	} else if err == nil {
		sess.mu.Lock()
		if snapshotIdx > sess.lastSentTranscript {
			sess.lastSentTranscript = snapshotIdx
		}
		sess.mu.Unlock()
	}

	if err != nil {
		if shutdownCtx.Err() != nil {
			return
		}
		m.logf("feishu-bots [%s]: meeting %s Q&A failed: %v", sess.bot.ID, sess.record.MeetingID, err)
		sess.persistMu.Lock()
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			sess.record.Error = truncateError("qa: " + err.Error())
			recCopy := sess.record
			sess.mu.Unlock()
			_ = m.store.SaveMeeting(recCopy)
		} else {
			sess.mu.Unlock()
		}
		sess.persistMu.Unlock()
		return
	}

	reply := FormatMeetingReply(answer)
	if reply == "" || ctx.Err() != nil || shutdownCtx.Err() != nil {
		return
	}

	// Record outbound reply before posting so immediate push/poll echo is suppressed.
	sess.recordSentEcho(reply, m.now())
	uuid := "qa-" + sess.record.ID + "-" + store.NewID("r")
	if err := sess.client.BotMeetingMessage(ctx, sess.record.MeetingID, reply, uuid); err != nil {
		if shutdownCtx.Err() != nil {
			return
		}
		m.logf("feishu-bots [%s]: meeting %s reply send failed: %v", sess.bot.ID, sess.record.MeetingID, err)
		sess.persistMu.Lock()
		sess.mu.Lock()
		if !sess.finalized && !sess.detached {
			sess.record.Error = truncateError("reply: " + err.Error())
			recCopy := sess.record
			sess.mu.Unlock()
			_ = m.store.SaveMeeting(recCopy)
		} else {
			sess.mu.Unlock()
		}
		sess.persistMu.Unlock()
		return
	}
	sess.persistMu.Lock()
	sess.mu.Lock()
	if !sess.finalized && !sess.detached && sess.record.Error != "" {
		sess.record.Error = ""
		recCopy := sess.record
		sess.mu.Unlock()
		_ = m.store.SaveMeeting(recCopy)
	} else {
		sess.mu.Unlock()
	}
	sess.persistMu.Unlock()
	answered = true
}

func (m *Manager) startReadOnlyMeetingSession(ctx context.Context, bot store.BotConfig, prompt string) (hub.SessionRef, error) {
	req := hub.StartRequest{
		Prompt:         prompt,
		Space:          firstNonEmpty(bot.Meeting.Space, bot.Space),
		Launcher:       firstNonEmpty(bot.Meeting.Launcher, bot.Launcher),
		MachineID:      strings.TrimSpace(bot.MachineID),
		Model:          strings.TrimSpace(bot.Meeting.Model),
		Effort:         strings.TrimSpace(bot.Meeting.Effort),
		PermissionMode: hub.PermissionModeReadOnly,
	}
	ref, err := m.hub.StartConversation(ctx, req)
	if err != nil && req.Effort != "" && isUnsupportedStartEffortError(err) {
		m.logf("feishu-bots [%s]: launcher rejected effort=%q (%v); retrying without explicit effort", bot.ID, req.Effort, err)
		req.Effort = ""
		ref, err = m.hub.StartConversation(ctx, req)
	}
	if err != nil && req.PermissionMode != "" && isUnsupportedPermissionModeError(err) {
		m.logf("feishu-bots [%s]: launcher rejected permission_mode=%q (%v); retrying with prompt-level read-only guardrails", bot.ID, req.PermissionMode, err)
		req.PermissionMode = ""
		ref, err = m.hub.StartConversation(ctx, req)
	}
	return ref, err
}

func isUnsupportedStartEffortError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http 400") && (strings.Contains(msg, "effort") || strings.Contains(msg, "thinking") || strings.Contains(msg, "reasoning"))
}

func isUnsupportedPermissionModeError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http 400") && (strings.Contains(msg, "permission_mode") || strings.Contains(msg, "plan"))
}

// detach gracefully stops watching an active meeting on plugin/host shutdown without
// calling BotLeaveMeeting, finalizing, or changing status away from "active". Any
// unflushed record metadata (LinesCount, LastActivityAt, PollPageToken) is persisted
// so the restarted process can resume seamlessly via RecoverActiveMeetings.
func (m *Manager) detach(sess *activeSession) {
	sess.persistMu.Lock()
	defer sess.persistMu.Unlock()

	var (
		shouldSave bool
		recCopy    store.MeetingRecord
	)
	sess.mu.Lock()
	if sess.finalized || sess.detached {
		sess.mu.Unlock()
		return
	}
	sess.detached = true
	if sess.record.Status == "active" {
		if n := len(sess.transcript); n > sess.record.LinesCount {
			sess.record.LinesCount = n
		}
		if sess.needsInitialStateFlush ||
			sess.record.LinesCount != sess.lastSavedLinesCount ||
			(!sess.record.LastActivityAt.IsZero() && (sess.lastSavedAt.IsZero() || sess.record.LastActivityAt.After(sess.lastSavedAt))) {
			sess.needsInitialStateFlush = false
			sess.lastSavedLinesCount = sess.record.LinesCount
			sess.lastSavedAt = m.now().UTC()
			recCopy = sess.record
			shouldSave = true
		}
	}
	linesCount := sess.record.LinesCount
	sess.mu.Unlock()

	if shouldSave && m.store != nil {
		if err := m.store.SaveMeeting(recCopy); err != nil {
			m.logf("feishu-bots [%s]: flush active meeting %s state on shutdown failed: %v", sess.bot.ID, recCopy.ID, err)
		}
	}
	m.logf("feishu-bots [%s]: detached active meeting %s (meeting_id=%s, lines=%d) for process shutdown",
		sess.bot.ID, sess.record.ID, sess.record.MeetingID, linesCount)
}

func (m *Manager) finalize(sess *activeSession) {
	// Acquire persistMu first so any in-flight ingestActivity / handlePoll* / Q&A
	// state save completes before we mark finalized and snapshot the final record.
	sess.persistMu.Lock()
	sess.mu.Lock()
	if sess.finalized {
		sess.mu.Unlock()
		sess.persistMu.Unlock()
		return
	}
	sess.finalized = true
	lines := formatTranscriptLines(sess.transcript)
	rec := sess.record
	sess.mu.Unlock()
	sess.persistMu.Unlock()

	if sess.client != nil && strings.TrimSpace(rec.MeetingID) != "" {
		lctx, lcancel := context.WithTimeout(context.Background(), 15*time.Second)
		if lerr := sess.client.BotLeaveMeeting(lctx, rec.MeetingID); lerr != nil && !isMeetingEndedError(lerr) {
			m.logf("feishu-bots [%s]: leave meeting %s failed: %v", sess.bot.ID, rec.MeetingID, lerr)
		}
		lcancel()
	}

	rec.Status = "ended"
	rec.EndedAt = m.now().UTC()
	if len(lines) > rec.LinesCount {
		rec.LinesCount = len(lines)
	}

	if len(lines) > 0 && m.hub != nil && m.hub.Ready() {
		sum, err := m.generateAndDeliverSummary(rec, sess.bot, sess.client, lines)
		if err != nil {
			m.logf("feishu-bots [%s]: meeting %s summary failed: %v", sess.bot.ID, rec.MeetingID, err)
			rec.Error = truncateError("summary: " + err.Error())
		} else if sum != "" {
			rec.Summary = sum
			if strings.HasPrefix(rec.Error, "summary: ") || strings.HasPrefix(rec.Error, "poll: ") {
				rec.Error = ""
			}
		}
	}

	if m.store != nil {
		sess.persistMu.Lock()
		err := m.store.SaveMeeting(rec)
		sess.persistMu.Unlock()
		if err != nil {
			m.logf("feishu-bots [%s]: save finalized meeting %s failed: %v", sess.bot.ID, rec.ID, err)
		}
	}
}

func (m *Manager) generateAndDeliverSummary(rec store.MeetingRecord, bot store.BotConfig, client *feishu.Client, lines []string) (string, error) {
	summaryPrompt := strings.TrimSpace(bot.Meeting.SummaryPrompt)
	if summaryPrompt == "" {
		summaryPrompt = "Summarize this Feishu meeting concisely with key conclusions, open questions, and action items."
	}
	var sb strings.Builder
	if strings.TrimSpace(bot.SystemPrompt) != "" {
		sb.WriteString("<bot-system-prompt>\n")
		sb.WriteString(strings.TrimSpace(bot.SystemPrompt))
		sb.WriteString("\n</bot-system-prompt>\n\n")
	}
	sb.WriteString(fmt.Sprintf("Meeting Topic: %s\nBot: %s\n\n%s\n\n<meeting-transcript>\n", rec.Topic, bot.Name, summaryPrompt))
	joined := strings.Join(lines, "\n")
	if len(joined) > 24000 {
		cut := len(joined) - 24000
		for cut < len(joined) && !utf8StartByte(joined[cut]) {
			cut++
		}
		joined = joined[cut:]
	}
	sb.WriteString(joined)
	sb.WriteString("\n</meeting-transcript>")

	pollEvery := m.summaryPollEvery
	if pollEvery <= 0 {
		pollEvery = defaultSummaryPollEvery
	}

	sctx, scancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer scancel()

	sumReq := hub.StartRequest{
		Prompt:    sb.String(),
		Space:     firstNonEmpty(bot.Meeting.Space, bot.Space),
		Launcher:  firstNonEmpty(bot.Meeting.Launcher, bot.Launcher),
		MachineID: bot.MachineID,
		Model:     strings.TrimSpace(bot.Meeting.Model),
		Effort:    strings.TrimSpace(bot.Meeting.Effort),
	}
	ref, err := m.hub.StartConversation(sctx, sumReq)
	if err != nil && sumReq.Effort != "" && isUnsupportedStartEffortError(err) {
		m.logf("feishu-bots [%s]: meeting %s summary launcher rejected effort=%q (%v); retrying without explicit effort", bot.ID, rec.MeetingID, sumReq.Effort, err)
		sumReq.Effort = ""
		ref, err = m.hub.StartConversation(sctx, sumReq)
	}
	if err != nil {
		return "", fmt.Errorf("StartConversation: %w", err)
	}
	ans, err := m.hub.WaitForAnswer(sctx, ref, "", pollEvery, nil)
	if err != nil {
		return "", fmt.Errorf("WaitForAnswer: %w", err)
	}
	if bot.OwnerOpenID != "" && client != nil {
		card := feishu.BuildMarkdownCard("会议纪要 · "+rec.Topic, "green", ans)
		if _, serr := client.SendMessage(sctx, "open_id", bot.OwnerOpenID, "interactive", card, "mt-sum-"+rec.ID); serr != nil {
			m.logf("feishu-bots [%s]: meeting %s send summary card to owner failed: %v", bot.ID, rec.MeetingID, serr)
		}
	}
	return ans, nil
}

// matchWakeTrigger enforces strict wake-only triggering:
//   - For in-meeting chat messages: requires an explicit bot @mention, "@<name/keyword>",
//     or a match against configured WakeKeywords (falling back to bot name/app name).
//   - For live speech captions: requires an explicit match against configured WakeKeywords
//     (falling back to bot name/app name when WakeKeywords is empty).
func matchWakeTrigger(bot store.BotConfig, botOpenID, botAppName string, ev feishu.MeetingActivityEvent, rawText string) (string, bool) {
	keywords := effectiveWakeKeywords(bot, botAppName)
	botNames := uniqueNonEmpty(bot.Name, botAppName)

	var mentionKeys []string
	mentionedBot := false
	for _, mt := range ev.Mentions {
		if mt.Key != "" {
			mentionKeys = append(mentionKeys, mt.Key)
		}
		if botOpenID != "" && mt.OpenID != "" && strings.EqualFold(mt.OpenID, botOpenID) {
			mentionedBot = true
			continue
		}
		if mt.Name != "" {
			for _, candidate := range append(append([]string(nil), botNames...), keywords...) {
				if normalizeWakeText(mt.Name) == normalizeWakeText(candidate) {
					mentionedBot = true
					break
				}
			}
		}
	}

	cleaned := feishu.StripMentionKeys(rawText, mentionKeys)
	if cleaned == "" {
		cleaned = strings.TrimSpace(rawText)
	}

	if ev.IsChat {
		if mentionedBot {
			return cleaned, true
		}
		for _, candidate := range append(append([]string(nil), botNames...), keywords...) {
			if containsAtAddress(rawText, candidate) {
				return cleaned, true
			}
		}
		for _, kw := range keywords {
			if containsWakeKeyword(cleaned, kw) {
				return cleaned, true
			}
		}
		return "", false
	}

	// Live caption / transcript line: trigger ONLY on explicit wake keyword match.
	for _, kw := range keywords {
		if containsWakeKeyword(cleaned, kw) {
			return cleaned, true
		}
	}
	return "", false
}

func effectiveWakeKeywords(bot store.BotConfig, botAppName string) []string {
	if len(bot.Meeting.WakeKeywords) > 0 {
		return uniqueNonEmpty(bot.Meeting.WakeKeywords...)
	}
	return uniqueNonEmpty(bot.Name, botAppName)
}

func containsAtAddress(text, target string) bool {
	normTarget := normalizeWakeText(target)
	if normTarget == "" {
		return false
	}
	lower := strings.ToLower(strings.ReplaceAll(text, "＠", "@"))
	for idx := strings.IndexByte(lower, '@'); idx >= 0; {
		rest := strings.TrimSpace(lower[idx+1:])
		normRest := normalizeWakeText(rest)
		if strings.HasPrefix(normRest, normTarget) {
			after := normRest[len(normTarget):]
			if after == "" || !isASCIIWordRune(firstRune(after)) || !isPureASCIIWord(normTarget) {
				return true
			}
		}
		next := strings.IndexByte(lower[idx+1:], '@')
		if next < 0 {
			break
		}
		idx = idx + 1 + next
	}
	return false
}

func containsWakeKeyword(text, keyword string) bool {
	normText := normalizeWakeText(text)
	normKW := normalizeWakeText(keyword)
	if normText == "" || normKW == "" {
		return false
	}
	if !isPureASCIIWord(normKW) {
		return strings.Contains(normText, normKW)
	}
	// Pure ASCII word wake keywords require word boundaries so e.g. "bot" never matches "robot" or "both".
	offset := 0
	for {
		pos := strings.Index(normText[offset:], normKW)
		if pos < 0 {
			return false
		}
		start := offset + pos
		end := start + len(normKW)
		leftOK := start == 0 || !isASCIIWordRune(lastRune(normText[:start]))
		rightOK := end == len(normText) || !isASCIIWordRune(firstRune(normText[end:]))
		if leftOK && rightOK {
			return true
		}
		offset = start + len(normKW)
		if offset >= len(normText) {
			return false
		}
	}
}

// normalizeWakeText lowercases text, strips common punctuation and normalizes whitespace
// so wake matching tolerates ASR punctuation differences (e.g. "Hey, Persona:" vs "hey persona").
func normalizeWakeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := true
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func isPureASCIIWord(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r > unicode.MaxASCII || !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == ' ') {
			return false
		}
	}
	return true
}

func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func lastRune(s string) rune {
	var last rune
	for _, r := range s {
		last = r
	}
	return last
}

func activityFingerprint(speaker, text string, isChat bool) string {
	return normalizeWakeText(speaker) + "|" + normalizeWakeText(text) + "|" + fmt.Sprint(isChat)
}

func formatTranscriptLines(entries []transcriptEntry) []string {
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		text := strings.TrimSpace(e.Text)
		if text == "" {
			continue
		}
		prefix := ""
		if e.IsChat {
			prefix = "[chat] "
		}
		if strings.TrimSpace(e.Speaker) != "" {
			lines = append(lines, prefix+strings.TrimSpace(e.Speaker)+": "+text)
		} else {
			lines = append(lines, prefix+text)
		}
	}
	return lines
}

func formatBoundedTranscript(entries []transcriptEntry, maxChars int) string {
	lines := formatTranscriptLines(entries)
	joined := strings.Join(lines, "\n")
	if maxChars > 0 && len(joined) > maxChars {
		// Trim from the oldest end on a clean UTF-8 rune boundary.
		cut := len(joined) - maxChars
		for cut < len(joined) && !utf8StartByte(joined[cut]) {
			cut++
		}
		joined = joined[cut:]
		if nl := strings.IndexByte(joined, '\n'); nl >= 0 && nl < len(joined)-1 {
			joined = joined[nl+1:]
		}
	}
	return strings.TrimSpace(joined)
}

func utf8StartByte(b byte) bool {
	return (b & 0xc0) != 0x80
}

func buildMeetingQAInitialPrompt(bot store.BotConfig, rec store.MeetingRecord, window []transcriptEntry, speaker, question string) string {
	var sb strings.Builder
	sb.WriteString("<persona-context kind=\"instructions\" title=\"Feishu Meeting Q&A (Read-Only)\">\n")
	sb.WriteString(fmt.Sprintf("You are operating as Feishu meeting bot %q (bot_id=%s) inside a dedicated, isolated non-main conversation for meeting_id=%s.\n", bot.Name, bot.ID, rec.MeetingID))
	if strings.TrimSpace(rec.Topic) != "" {
		sb.WriteString("Meeting Topic: " + strings.TrimSpace(rec.Topic) + "\n")
	}
	sb.WriteString("\n[Strict Read-Only In-Meeting Guardrails]\n")
	sb.WriteString("- Answer ONLY the explicit in-meeting question using read-only lookup, reasoning, and summarization.\n")
	sb.WriteString("- NEVER modify files, write databases, run mutating/state-changing shell commands, send external messages/emails, create or edit tickets/PRs, or trigger deployments or side effects.\n")
	sb.WriteString("- If the speaker asks for any write action or external mutation, politely state that live meeting Q&A is strictly read-only and suggest handling it outside the meeting.\n")
	sb.WriteString("- Respond in concise plain text suitable for a Feishu meeting chat box (short paragraphs or brief bullets; avoid large tables, long code fences, or verbose Markdown decoration).\n")
	sb.WriteString("- NEVER expose local filesystem paths, credentials, API keys, tokens, or internal secrets.\n")
	sb.WriteString("- Ground answers in the meeting transcript and verified read-only facts; if uncertain, say so briefly.\n")
	if strings.TrimSpace(bot.SystemPrompt) != "" {
		sb.WriteString("\n[Bot Dedicated System Prompt]\n")
		sb.WriteString(strings.TrimSpace(bot.SystemPrompt))
		sb.WriteString("\n")
	}
	sb.WriteString("</persona-context>\n\n")

	if transcript := formatBoundedTranscript(window, maxInitialTranscriptChars); transcript != "" {
		sb.WriteString("<meeting-transcript-window>\n")
		sb.WriteString(transcript)
		sb.WriteString("\n</meeting-transcript-window>\n\n")
	}

	writeQuestionBlock(&sb, speaker, question)
	return sb.String()
}

func buildMeetingQAFollowUpPrompt(delta []transcriptEntry, speaker, question string) string {
	var sb strings.Builder
	if transcript := formatBoundedTranscript(delta, maxFollowUpTranscriptChar); transcript != "" {
		sb.WriteString("<incremental-meeting-transcript>\n")
		sb.WriteString(transcript)
		sb.WriteString("\n</incremental-meeting-transcript>\n\n")
	}
	writeQuestionBlock(&sb, speaker, question)
	sb.WriteString("\nReminder: stay strictly read-only and reply in concise plain text for the meeting chat.")
	return sb.String()
}

func writeQuestionBlock(sb *strings.Builder, speaker, question string) {
	if strings.TrimSpace(speaker) != "" {
		sb.WriteString(fmt.Sprintf("<meeting-question speaker=%q>\n", strings.TrimSpace(speaker)))
	} else {
		sb.WriteString("<meeting-question>\n")
	}
	sb.WriteString(strings.TrimSpace(question))
	sb.WriteString("\n</meeting-question>")
}

var (
	mdCodeFenceRe = regexp.MustCompile("(?m)^```[a-zA-Z0-9_-]*\\s*$")
	mdHeadingRe   = regexp.MustCompile(`(?m)^#{1,6}\s+`)
	mdBoldRe      = regexp.MustCompile(`\*\*([^*]+)\*\*|__([^_]+)__`)
	mdLinkRe      = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	multiBlankRe  = regexp.MustCompile(`\n{3,}`)
)

// FormatMeetingReply sanitizes outbound secrets/local paths, strips noisy Markdown
// formatting for Feishu meeting chat readability, and truncates safely.
func FormatMeetingReply(raw string) string {
	cleaned := proactive.SanitizeOutbound(raw)
	if cleaned == "" || proactive.IsNoReply(cleaned) {
		return ""
	}
	cleaned = mdCodeFenceRe.ReplaceAllString(cleaned, "")
	cleaned = mdHeadingRe.ReplaceAllString(cleaned, "")
	cleaned = mdBoldRe.ReplaceAllString(cleaned, "$1$2")
	cleaned = mdLinkRe.ReplaceAllString(cleaned, "$1 ($2)")
	cleaned = strings.ReplaceAll(cleaned, "`", "")
	cleaned = multiBlankRe.ReplaceAllString(cleaned, "\n\n")
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return ""
	}
	runes := []rune(cleaned)
	if len(runes) > maxMeetingReplyRunes {
		cleaned = strings.TrimSpace(string(runes[:maxMeetingReplyRunes])) + "…"
	}
	return cleaned
}

func uniqueNonEmpty(vals ...string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range vals {
		s := strings.TrimSpace(v)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, s)
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
