package curate

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestFrozenSnapshotRoundTripPermissionsAndVersionCheck(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	cp := &dailyCheckpoint{dir: dir, day: "2026-12-24", now: func() time.Time { return now }, logf: func(string, ...any) {}}
	unit := Unit{Ref: "chats/normal-01", Entity: "chats", Day: "2026-12-24",
		Meta:  kbsrc.Meta{ID: "normal-01", Name: "Synthetic Harbor"},
		Lines: []norm.Line{{N: 1, Speaker: "Harbor Scout", Body: "Check the mooring line before dawn."}}}
	decision := triage.Decision{Chat: unit.Ref, Action: triage.Include, Shown: map[int]bool{1: true}}
	payload := dailyStage1Snapshot{
		PromptVersion: schema.DailyPrompt,
		Ruleset:       schema.Ruleset,
		Language:      "en",
		UnitsTotal:    8,
		AdmittedTotal: 1,
		Units:         []dailyFrozenUnit{freezeDailyUnit(unit)},
		Decisions:     []triage.Decision{decision},
		DroppedRefs:   []string{"chats/dropped-01"},
		TriageCounts:  map[string]int{"triage_include": 1},
	}
	if err := cp.writeStage1Snapshot(payload); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	if fi, err := os.Stat(snapshotPath(dir)); err != nil {
		t.Fatal(err)
	} else if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("snapshot mode = %o, want 600", got)
	}
	if fi, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	} else if got := fi.Mode().Perm(); got != 0o700 {
		t.Fatalf("checkpoint dir mode = %o, want 700", got)
	}
	got, err := cp.readStage1Snapshot(schema.DailyPrompt, schema.Ruleset)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if len(got.Units) != 1 || got.Units[0].Ref != unit.Ref || got.AdmittedTotal != 1 || got.UnitsTotal != 8 {
		t.Fatalf("unexpected snapshot: %+v", got)
	}
	if _, err := cp.readStage1Snapshot(schema.DailyPrompt+"-changed", schema.Ruleset); err == nil {
		t.Fatal("prompt version change was accepted")
	}
	if _, err := cp.readStage1Snapshot(schema.DailyPrompt, schema.Ruleset+"-changed"); err == nil {
		t.Fatal("ruleset change was accepted")
	}
	cp.removeStage1Snapshot()
	if _, err := os.Stat(snapshotPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("snapshot still exists after removal: %v", err)
	}
}

func TestChangedPromptOrRulesetStartsWithoutFrozenSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prompt  string
		ruleset string
	}{
		{"prompt", schema.DailyPrompt + "-changed", schema.Ruleset},
		{"ruleset", schema.DailyPrompt, schema.Ruleset + "-changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			day := "2026-12-24"
			dir := DailyCheckpointDir(dataDir, day)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			meta := DailyCheckpointMeta{Version: DailyCheckpointVersion, Day: day, PromptVer: tc.prompt, Ruleset: tc.ruleset}
			b, _ := json.Marshal(meta)
			if err := os.WriteFile(filepath.Join(dir, dailyMetaFile), b, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(snapshotPath(dir), []byte("synthetic invalidated snapshot"), 0o600); err != nil {
				t.Fatal(err)
			}
			cp, err := openDailyCheckpoint(dataDir, day, false, time.Now, func(string, ...any) {})
			if err != nil {
				t.Fatal(err)
			}
			defer cp.stop(true, "test done")
			if cp.resumed {
				t.Fatal("checkpoint with changed prompt/ruleset was resumed")
			}
			if _, err := os.Stat(snapshotPath(dir)); !os.IsNotExist(err) {
				t.Fatalf("invalid snapshot survived checkpoint reset: %v", err)
			}
		})
	}
}

func TestFrozenDocumentIgnoresLaterUpdatedTimestamp(t *testing.T) {
	day := "2026-12-24"
	start, _ := time.Parse("2006-01-02", day)
	unit := Unit{Ref: "docs/doc-01", Entity: "docs", Day: day, EntryUpdated: start.Add(36 * time.Hour),
		Meta:  kbsrc.Meta{ID: "doc-01", Kind: "document", Name: "Synthetic design note"},
		Lines: []norm.Line{{N: 1, Speaker: "Document", Body: "The frozen target-day revision remains readable."}}}
	decision := triage.Decision{Chat: unit.Ref, Action: triage.Include, Shown: map[int]bool{1: true}}
	c := &Curator{St: &store.Store{S: &store.State{}}}
	units, decisions, rep := c.recheckFrozenDailyAdmission(day, []Unit{unit}, []triage.Decision{decision}, triage.Config{})
	if len(units) != 1 || len(decisions) != 1 || rep.ForgottenUnits+rep.BlockedChats+rep.EmptyUnits != 0 {
		t.Fatalf("frozen document was filtered by its later timestamp: units=%d rep=%+v", len(units), rep)
	}
}

func TestFrozenSnapshotRecheckAppliesCurrentPrivacyRules(t *testing.T) {
	day := "2026-12-24"
	refs := []string{
		"chats/normal-01",
		"chats/forgotten-01",
		"chats/blocked-chat-01",
		"chats/sender-partial-01",
		"chats/sender-empty-01",
		"chats/privacy-partial-01",
		"chats/privacy-empty-01",
	}
	units := make([]Unit, len(refs))
	decisions := make([]triage.Decision, len(refs))
	for i, ref := range refs {
		id := strings.TrimPrefix(ref, "chats/")
		units[i] = Unit{Ref: ref, Entity: "chats", Day: day, Meta: kbsrc.Meta{ID: id, Name: "Synthetic " + id}, Lines: []norm.Line{
			{N: 1, Speaker: "Harbor Scout", Body: "Ordinary synthetic line one."},
			{N: 2, Speaker: "Harbor Scout", Body: "Ordinary synthetic line two."},
		}}
		decisions[i] = triage.Decision{Chat: ref, Action: triage.Include, Shown: map[int]bool{1: true, 2: true}}
	}
	blockedSpeaker := "Blocked Bot"
	units[3].Lines[0].Speaker = blockedSpeaker
	units[4].Lines[0].Speaker, units[4].Lines[1].Speaker = blockedSpeaker, blockedSpeaker
	units[5].Lines[0].Body = "This line contains private-needle and must be removed."
	units[6].Lines[0].Body, units[6].Lines[1].Body = "private-needle one", "private-needle two"
	st := &store.Store{S: &store.State{
		Admitted:         map[string][]string{day: slices.Clone(refs)},
		ForgottenSources: map[string]uint64{"forgotten": 1},
	}}
	c := &Curator{St: st}
	cfg := triage.Config{
		BlockChats:   []string{"blocked-chat-01"},
		BlockSenders: []string{blockedSpeaker},
		Private:      []string{"private-needle"},
	}
	keptUnits, keptDecisions, rep := c.recheckFrozenDailyAdmission(day, units, decisions, cfg)
	want := []string{"chats/normal-01", "chats/sender-partial-01", "chats/privacy-partial-01"}
	gotRefs := make([]string, len(keptUnits))
	for i := range keptUnits {
		gotRefs[i] = keptUnits[i].Ref
		if keptDecisions[i].Chat != keptUnits[i].Ref {
			t.Fatalf("decision alignment broken at %d", i)
		}
		for _, line := range keptUnits[i].Lines {
			if triage.BlockedSender(line.Speaker, cfg.BlockSenders) || triage.PrivateLine(line.Body, cfg.Private) {
				t.Fatalf("filtered line survived in %s: %+v", keptUnits[i].Ref, line)
			}
			if !keptDecisions[i].Shown[line.N] {
				t.Fatalf("kept line %d is not shown for %s", line.N, keptUnits[i].Ref)
			}
		}
	}
	if !slices.Equal(gotRefs, want) {
		t.Fatalf("kept refs = %v, want %v (report=%+v)", gotRefs, want, rep)
	}
	if rep.ForgottenUnits != 1 || rep.BlockedChats != 1 || rep.EmptyUnits != 2 || rep.BlockedSenders == 0 || rep.PrivateLines == 0 {
		t.Fatalf("unexpected recheck report: %+v", rep)
	}
	if slices.Contains(st.S.Admitted[day], "chats/forgotten-01") || slices.Contains(st.S.Admitted[day], "chats/blocked-chat-01") {
		t.Fatalf("dropped refs remained on the coverage list: %v", st.S.Admitted[day])
	}
}

func TestLegacyUnitFramePreservesDocumentEditedAfterDayEnd(t *testing.T) {
	day := "2026-12-23"
	start, err := time.Parse("2006-01-02", day)
	if err != nil {
		t.Fatal(err)
	}
	src := recentSource{}
	allowed := map[string]bool{}
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("doc-%02d", i)
		src.entries = append(src.entries, wire.KBEntry{
			Kind: "docs", ID: id, Name: id,
			Updated: start.Add(36 * time.Hour), // edited during the following day
		})
		if i <= 3 {
			allowed["docs/"+id] = true
		}
	}
	c := &Curator{Src: src, Cfg: Defaults(), Loc: time.UTC}
	allow := func(kind, id string) bool { return allowed[kind+"/"+id] }
	units, _, _, err := c.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(context.Background(), day, allow)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range units {
		got = append(got, u.Ref)
	}
	slices.Sort(got)
	want := []string{"docs/doc-01", "docs/doc-02", "docs/doc-03"}
	if !slices.Equal(got, want) {
		t.Fatalf("legacy resume units = %v, want %v", got, want)
	}
	withoutGuard, _, _, err := c.unitsWithStatsAndRecordingResolutionsAllowingPastEnd(context.Background(), day, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(withoutGuard) != 0 {
		t.Fatalf("without the frame guard got %d updated documents, want 0", len(withoutGuard))
	}
}

func TestUnfinishedCheckpointRetentionAndLimitReport(t *testing.T) {
	day := "2026-12-23"
	now := time.Date(2026, 12, 31, 4, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	root := filepath.Join(dataDir, DailyCheckpointRoot)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	writeMeta := func(day string, finished bool) string {
		t.Helper()
		dir := filepath.Join(root, dailyCheckpointPref+day)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		meta := DailyCheckpointMeta{Version: DailyCheckpointVersion, Day: day, Finished: finished}
		b, _ := json.Marshal(meta)
		if err := os.WriteFile(filepath.Join(dir, dailyMetaFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	unfinished := writeMeta(day, false)
	completed := writeMeta("2026-12-20", true)
	var logs []string
	logf := func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	cp, err := openDailyCheckpoint(dataDir, "2026-12-31", false, func() time.Time { return now }, logf)
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.writeStage1Snapshot(dailyStage1Snapshot{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(snapshotPath(cp.dir)); err != nil {
		t.Fatal(err)
	}
	cp.finish()
	if _, err := os.Stat(cp.dir); !os.IsNotExist(err) {
		t.Fatalf("completed checkpoint directory remains after finish: %v", err)
	}
	if _, err := os.Stat(unfinished); err != nil {
		t.Fatalf("unfinished checkpoint was removed: %v", err)
	}
	if _, err := os.Stat(completed); !os.IsNotExist(err) {
		t.Fatalf("completed checkpoint was not age-pruned: %v", err)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "WARN daily checkpoint 2026-12-23") || !strings.Contains(joined, "unfinished; retained") {
		t.Fatalf("missing explicit retention warning: %s", joined)
	}

	for i := 0; i < 5; i++ {
		writeMeta(fmt.Sprintf("2026-12-%02d", 17+i), false)
	}
	report := assessUnfinishedCheckpointRoot(root, now, 7, DefaultUnfinishedCheckpointBytesLimit)
	if report.Count != 6 || report.Level != UnfinishedCheckpointLevelWarn {
		t.Fatalf("80%% count report = %+v, want 6/WARN", report)
	}
	writeMeta("2026-12-22", false)
	report = assessUnfinishedCheckpointRoot(root, now, 7, DefaultUnfinishedCheckpointBytesLimit)
	if report.Count != 7 || report.Level != UnfinishedCheckpointLevelError {
		t.Fatalf("count-limit report = %+v, want 7/ERROR", report)
	}
	if !strings.Contains(report.Summary(), "count=7/7") || !strings.Contains(report.Summary(), "bytes=") || !strings.Contains(report.Summary(), "days=") {
		t.Fatalf("summary lacks required fields: %s", report.Summary())
	}
}

func TestUnfinishedCheckpointByteLimitUsesRecursiveApparentSize(t *testing.T) {
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	root := filepath.Join(t.TempDir(), DailyCheckpointRoot)
	dir := filepath.Join(root, dailyCheckpointPref+"2026-12-24")
	if err := os.MkdirAll(filepath.Join(dir, "signals-staged"), 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(DailyCheckpointMeta{Version: DailyCheckpointVersion, Day: "2026-12-24"})
	if err := os.WriteFile(filepath.Join(dir, dailyMetaFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	large := filepath.Join(dir, "signals-staged", "large.bin")
	f, err := os.Create(large)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(103 << 20); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	report := assessUnfinishedCheckpointRoot(root, now, 7, DefaultUnfinishedCheckpointBytesLimit)
	if report.Level != UnfinishedCheckpointLevelWarn || !slices.Contains(report.Reasons, "bytes_warning") {
		t.Fatalf("80%% byte report = %+v", report)
	}
	if err := os.Truncate(large, 128<<20); err != nil {
		t.Fatal(err)
	}
	report = assessUnfinishedCheckpointRoot(root, now, 7, DefaultUnfinishedCheckpointBytesLimit)
	if report.Level != UnfinishedCheckpointLevelError || !slices.Contains(report.Reasons, "bytes_limit") {
		t.Fatalf("100%% byte report = %+v", report)
	}
}

func TestPendingUnfinishedDaysAreSortedAndExcludeFinished(t *testing.T) {
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	dataDir := t.TempDir()
	root := filepath.Join(dataDir, DailyCheckpointRoot)
	for _, tc := range []struct {
		day      string
		finished bool
	}{
		{"2026-12-24", false},
		{"2026-12-22", true},
		{"2026-12-23", false},
		{"2026-12-01", false},
	} {
		dir := filepath.Join(root, dailyCheckpointPref+tc.day)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(DailyCheckpointMeta{Version: DailyCheckpointVersion, Day: tc.day, Finished: tc.finished})
		if err := os.WriteFile(filepath.Join(dir, dailyMetaFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := PendingUnfinishedDailyCheckpointDaysAt(dataDir, 14, now)
	want := []string{"2026-12-23", "2026-12-24"}
	if !slices.Equal(got, want) {
		t.Fatalf("pending days = %v, want %v", got, want)
	}
}

func TestCheckpointProgressHighWaterAndReplayStage(t *testing.T) {
	dataDir := t.TempDir()
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	cp, err := openDailyCheckpoint(dataDir, "2026-12-24", false, func() time.Time { return now }, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	tag, err := os.ReadFile(filepath.Join(dataDir, DailyCheckpointRoot, dailyCacheTagFile))
	if err != nil {
		t.Fatalf("read CACHEDIR.TAG: %v", err)
	}
	if !strings.HasPrefix(string(tag), "Signature: 8a477f597d28d172789f06886806bc55") {
		t.Fatalf("unexpected cache tag: %q", string(tag))
	}
	cp.progress(70, 100)
	cp.progress(40, 90)
	done, total := cp.s2HighWater()
	if done != 70 || total != 100 {
		t.Fatalf("high water = %d/%d, want 70/100", done, total)
	}
	cp.beginS2Replay()
	meta, err := readDailyMeta(cp.dir)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Stage != DailyStageS2Replay || meta.Done != 70 || meta.Total != 100 {
		t.Fatalf("replay meta = %+v", meta)
	}
	cp.stop(true, "test complete")
}

func TestCheckpointConsolidateRepliesReplayByRequestHash(t *testing.T) {
	dataDir := t.TempDir()
	now := func() time.Time { return time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC) }
	logf := func(string, ...any) {}
	cp, err := openDailyCheckpoint(dataDir, "2026-12-24", false, now, logf)
	if err != nil {
		t.Fatal(err)
	}
	var firstCalls int
	first := modelFunc(func(context.Context, model.Request) (model.Response, error) {
		firstCalls++
		return model.Response{Text: `{"decisions":[]}`}, nil
	})
	reqs := make([]model.Request, 5)
	for i := range reqs {
		reqs[i] = model.Request{Step: "consolidate", User: fmt.Sprintf(`{"batch":%d}`, i)}
		if _, err := cp.model(first).Complete(context.Background(), reqs[i]); err != nil {
			t.Fatal(err)
		}
	}
	if firstCalls != 5 {
		t.Fatalf("first calls = %d, want 5", firstCalls)
	}
	cp.stop(true, "test interruption")
	cp2, err := openDailyCheckpoint(dataDir, "2026-12-24", false, now, logf)
	if err != nil {
		t.Fatal(err)
	}
	var secondCalls int
	second := modelFunc(func(context.Context, model.Request) (model.Response, error) {
		secondCalls++
		return model.Response{Text: `{"decisions":[]}`}, nil
	})
	for _, req := range reqs {
		if _, err := cp2.model(second).Complete(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	if secondCalls != 0 {
		t.Fatalf("recomputed %d completed consolidate replies, want 0", secondCalls)
	}
}

type countingDailySource struct {
	kbsrc.Source
	mu    sync.Mutex
	calls map[string]int
}

func (s *countingDailySource) bump(kind string) {
	s.mu.Lock()
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	s.calls[kind]++
	s.mu.Unlock()
}

func (s *countingDailySource) counts() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int{}
	for k, v := range s.calls {
		out[k] = v
	}
	return out
}

func (s *countingDailySource) List(ctx context.Context, kind string) ([]wire.KBEntry, error) {
	s.bump("List")
	return s.Source.List(ctx, kind)
}

func (s *countingDailySource) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	s.bump("Get")
	return s.Source.Get(ctx, kind, id)
}

func (s *countingDailySource) Day(ctx context.Context, chat, day string) (wire.KBDayResult, error) {
	s.bump("Day")
	return s.Source.Day(ctx, chat, day)
}

func (s *countingDailySource) Recent(ctx context.Context, since, until time.Time) ([]wire.KBEntry, error) {
	s.bump("Recent")
	return s.Source.Recent(ctx, since, until)
}

func (s *countingDailySource) Owner(ctx context.Context) (wire.KBOwner, error) {
	s.bump("Owner")
	return s.Source.Owner(ctx)
}

type recordingStepModel struct {
	inner     *ckptStepModel
	mu        sync.Mutex
	steps     map[string]int
	chats     []string
	languages []string
	payloads  []string
}

func (m *recordingStepModel) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	m.mu.Lock()
	if m.steps == nil {
		m.steps = map[string]int{}
	}
	m.steps[req.Step]++
	if req.Step == "daily" {
		var in schema.DailyInput
		if json.Unmarshal([]byte(req.User), &in) == nil && in.Chat != "" {
			m.chats = append(m.chats, in.Chat)
			m.languages = append(m.languages, in.Language)
			m.payloads = append(m.payloads, req.User)
		}
	}
	m.mu.Unlock()
	return m.inner.Complete(ctx, req)
}

func (m *recordingStepModel) snapshot() (map[string]int, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	steps := map[string]int{}
	for k, v := range m.steps {
		steps[k] = v
	}
	return steps, append([]string(nil), m.chats...)
}

func (m *recordingStepModel) dailyLanguages() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.languages...)
}

func (m *recordingStepModel) dailyPayloads() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.payloads...)
}

func TestResumeSkipsStageOneAndRestoresAdmittedOrder(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers_%d", workers), func(t *testing.T) {
			dir := t.TempDir()
			clock := ckptClock()
			first := newCkptStepModel(clock)
			c1 := openCkptCurator(t, dir, first, clock, true)
			ctx1, cancel1 := context.WithCancel(context.Background())
			c1.DailyStageHook = func(stage string) {
				if stage == DailyStageS1 {
					cancel1()
				}
			}
			if _, err := c1.RunDaily(ctx1, ckptDay, false); !errors.Is(err, context.Canceled) {
				t.Fatalf("first run error = %v, want context.Canceled", err)
			}
			cpDir := DailyCheckpointDir(dir, ckptDay)
			cp := &dailyCheckpoint{dir: cpDir, day: ckptDay, now: clock.Now, logf: func(string, ...any) {}}
			snap, err := cp.readStage1Snapshot(schema.DailyPrompt, schema.Ruleset)
			if err != nil {
				t.Fatalf("read first-run snapshot: %v", err)
			}
			if len(snap.Units) < 3 {
				t.Fatalf("snapshot admitted %d units, want at least 3", len(snap.Units))
			}

			second := newCkptStepModel(clock)
			c2 := openCkptCurator(t, dir, second, clock, false)
			c2.Workers = workers
			c2.Cfg.Language = "fr" // the frozen pass language must win
			counter := &countingDailySource{Source: c2.Src}
			c2.Src = counter
			recorder := &recordingStepModel{inner: second}
			c2.Model = recorder
			ctx2, cancel2 := context.WithCancel(context.Background())
			c2.DailyUnitHook = func(done int) {
				if done >= 2 {
					cancel2()
				}
			}
			if _, err := c2.RunDaily(ctx2, ckptDay, false); !errors.Is(err, context.Canceled) {
				t.Fatalf("resumed run error = %v, want context.Canceled", err)
			}
			for method, n := range counter.counts() {
				t.Errorf("resume issued KB %s %d time(s), want 0", method, n)
			}
			steps, chats := recorder.snapshot()
			if steps["triage"] != 0 {
				t.Fatalf("triage requests = %d, want 0", steps["triage"])
			}
			languages := recorder.dailyLanguages()
			if len(languages) == 0 {
				t.Fatal("no daily request observed")
			}
			for _, lang := range languages {
				if lang != snap.Language {
					t.Fatalf("daily language = %q, want frozen %q after config change", lang, snap.Language)
				}
			}
			seen := map[string]bool{}
			var gotOrder []string
			for _, ref := range chats {
				if !seen[ref] {
					seen[ref] = true
					gotOrder = append(gotOrder, ref)
				}
			}
			wantOrder := []string{snap.Units[0].Ref, snap.Units[1].Ref}
			if workers == 1 && (len(gotOrder) < 2 || !slices.Equal(gotOrder[:2], wantOrder)) {
				t.Fatalf("first resumed units = %v, want %v", gotOrder, wantOrder)
			}
			if workers > 1 && (!seen[wantOrder[0]] || !seen[wantOrder[1]]) {
				t.Fatalf("prefetch resumed units = %v, want both %v", gotOrder, wantOrder)
			}
		})
	}
}

func TestResumeProgressMonotonicAndMemoryLogsAfterCommit(t *testing.T) {
	dir := t.TempDir()
	clock := ckptClock()
	first := newCkptStepModel(clock)
	first.cancelSteps = []string{"consolidate"}
	first.cancelAt = 2
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	first.cancel = cancel1
	c1 := openCkptCurator(t, dir, first, clock, true)
	const logNeedle = "synthetic-log-needle-7f3a"
	kb := c1.Src.(*synthMeadowKB)
	dayResult := kb.days["meadow-cove-001@"+ckptDay]
	dayResult.Messages[0].Text += " " + logNeedle
	kb.days["meadow-cove-001@"+ckptDay] = dayResult
	if _, err := c1.RunDaily(ctx1, ckptDay, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("first run error = %v, want context.Canceled", err)
	}
	meta, err := readDailyMeta(DailyCheckpointDir(dir, ckptDay))
	if err != nil {
		t.Fatal(err)
	}
	if !meta.HasCompleted(DailyStageS2) || meta.Done == 0 || meta.Done != meta.Total {
		t.Fatalf("meta before resume = %+v, want completed S2 with high-water progress", meta)
	}
	highDone := meta.Done

	second := newCkptStepModel(clock)
	c2 := openCkptCurator(t, dir, second, clock, false)
	var logMu sync.Mutex
	var logs []string
	c2.Logf = func(format string, args ...any) {
		logMu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		logMu.Unlock()
	}
	var progressMu sync.Mutex
	var progress []int
	var stages []string
	var replayedAtS2, replayedAtS3 int
	snapshotGoneAtS5 := false
	c2.DailyStageHook = func(stage string) {
		m, err := readDailyMeta(DailyCheckpointDir(dir, ckptDay))
		if err != nil {
			return
		}
		switch stage {
		case DailyStageS2:
			replayedAtS2 = m.Replayed
		case DailyStageS3:
			replayedAtS3 = m.Replayed
		case DailyStageS5:
			_, statErr := os.Stat(snapshotPath(DailyCheckpointDir(dir, ckptDay)))
			snapshotGoneAtS5 = os.IsNotExist(statErr)
		}
	}
	c2.DailyUnitHook = func(done int) {
		progressMu.Lock()
		progress = append(progress, done)
		if m, rerr := readDailyMeta(DailyCheckpointDir(dir, ckptDay)); rerr == nil {
			stages = append(stages, m.Stage)
		}
		progressMu.Unlock()
	}
	if _, err := c2.RunDaily(context.Background(), ckptDay, false); err != nil {
		t.Fatalf("resumed run: %v", err)
	}
	progressMu.Lock()
	for i, done := range progress {
		if done < highDone {
			t.Fatalf("progress %d fell below high-water %d (sequence %v)", done, highDone, progress)
		}
		if i > 0 && done < progress[i-1] {
			t.Fatalf("progress moved backwards: %v", progress)
		}
	}
	if !slices.Contains(stages, DailyStageS2Replay) {
		t.Fatalf("resume stages = %v, want %s", stages, DailyStageS2Replay)
	}
	progressMu.Unlock()
	if calls := second.counts()["daily"]; calls != 0 {
		t.Fatalf("daily model calls during raw replay = %d, want 0", calls)
	}
	if replayedAtS3 <= replayedAtS2 {
		t.Fatalf("S3 checkpoint replays did not increase: at S2=%d at S3=%d", replayedAtS2, replayedAtS3)
	}
	if !snapshotGoneAtS5 {
		t.Fatal("frozen snapshot still present at the S5 hook, want immediate removal after commit")
	}
	logMu.Lock()
	joined := strings.Join(logs, "\n")
	logMu.Unlock()
	for _, want := range []string{"post-S5 mem:", "post-S6 mem:", "vm_rss_mib=", "vm_hwm_mib=", "live_heap_mib=", "heap_inuse_mib=", "gomemlimit_mib=", "gogc="} {
		if !strings.Contains(joined, want) {
			t.Errorf("memory log missing %q", want)
		}
	}
	for _, forbidden := range []string{dailyStage1SnapshotFile, logNeedle} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("log contains forbidden snapshot material %q", forbidden)
		}
	}
	if _, err := os.Stat(DailyCheckpointDir(dir, ckptDay)); !os.IsNotExist(err) {
		t.Fatalf("checkpoint directory remains after S6: %v", err)
	}
}

func TestRunDailyResumeRechecksBlocksAndPrivacyEndToEnd(t *testing.T) {
	const (
		blockedRef    = "chats/meadow-cove-001"
		allPrivateRef = "chats/meadow-cove-005"
		partialRef    = "chats/meadow-cove-006"
		normalRef     = "chats/meadow-cove-007"
		needle        = "synthetic-private-needle-91c2"
	)
	dir := t.TempDir()
	clock := ckptClock()
	first := newCkptStepModel(clock)
	c1 := openCkptCurator(t, dir, first, clock, true)
	kb := c1.Src.(*synthMeadowKB)
	for _, id := range []string{"meadow-cove-005"} {
		r := kb.days[id+"@"+ckptDay]
		for i := range r.Messages {
			r.Messages[i].Text += " " + needle
		}
		kb.days[id+"@"+ckptDay] = r
	}
	partial := kb.days["meadow-cove-006@"+ckptDay]
	partial.Messages[0].Text += " " + needle
	kb.days["meadow-cove-006@"+ckptDay] = partial

	ctx1, cancel1 := context.WithCancel(context.Background())
	c1.DailyStageHook = func(stage string) {
		if stage == DailyStageS1 {
			cancel1()
		}
	}
	if _, err := c1.RunDaily(ctx1, ckptDay, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("first run: %v", err)
	}
	cpDir := DailyCheckpointDir(dir, ckptDay)
	cp := &dailyCheckpoint{dir: cpDir, day: ckptDay, now: clock.Now, logf: func(string, ...any) {}}
	snap, err := cp.readStage1Snapshot(schema.DailyPrompt, schema.Ruleset)
	if err != nil {
		t.Fatal(err)
	}
	admitted := map[string]bool{}
	for _, u := range snap.Units {
		admitted[u.Ref] = true
	}
	for _, ref := range []string{blockedRef, allPrivateRef, partialRef, normalRef} {
		if !admitted[ref] {
			t.Fatalf("fixture %s was not admitted by the first pass", ref)
		}
	}

	second := newCkptStepModel(clock)
	c2 := openCkptCurator(t, dir, second, clock, false)
	c2.Cfg.BlockChats = []string{"meadow-cove-001"}
	c2.Cfg.PrivateKeywords = []string{needle}
	c2.stancesSnap.maxUnitsOverride = 100
	recorder := &recordingStepModel{inner: second}
	c2.Model = recorder
	ctx2, cancel2 := context.WithCancel(context.Background())
	c2.DailyStageHook = func(stage string) {
		if stage == DailyStageS2 {
			cancel2()
		}
	}
	if _, err := c2.RunDaily(ctx2, ckptDay, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("resumed run: %v", err)
	}
	_, chats := recorder.snapshot()
	seen := map[string]bool{}
	for _, ref := range chats {
		seen[ref] = true
	}
	for _, ref := range []string{blockedRef, allPrivateRef} {
		if seen[ref] {
			t.Fatalf("removed unit %s reached a daily model request", ref)
		}
	}
	if !seen[partialRef] || !seen[normalRef] {
		t.Fatalf(" surviving units were not digested: partial=%t normal=%t chats=%v", seen[partialRef], seen[normalRef], chats)
	}
	for _, payload := range recorder.dailyPayloads() {
		if strings.Contains(payload, needle) {
			t.Fatal("a filtered privacy line reached a model request")
		}
	}
	rawStage1, err := os.ReadFile(filepath.Join(cpDir, dailyStage1File))
	if err != nil {
		t.Fatal(err)
	}
	var saved dailyStage1
	if err := json.Unmarshal(rawStage1, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.StanceUnits) == 0 {
		t.Fatal("no stance units were saved; the privacy assertion is vacuous")
	}
	stanceJSON, _ := json.Marshal(saved.StanceUnits)
	if bytes.Contains(stanceJSON, []byte(needle)) {
		t.Fatal("a filtered privacy line reached the stance input")
	}
	for _, ref := range []string{blockedRef, allPrivateRef} {
		if bytes.Contains(stanceJSON, []byte(ref)) {
			t.Fatalf("removed unit %s remained in stance inputs", ref)
		}
	}
}

func TestReplayContactsSetsCursorWithoutKnowledgeBase(t *testing.T) {
	st := &store.Store{S: &store.State{}}
	c := &Curator{St: st}
	c.replayContacts(ckptDay, nil, []string{"Synthetic Owner"})
	if got := st.S.Cursors[contactsCursor]; got != ckptDay {
		t.Fatalf("contacts cursor = %q, want %s", got, ckptDay)
	}
}

func TestForgetCheckpointFailsClosedForUnverifiableSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name    string
		symlink bool
	}{
		{name: "corrupt_gzip"},
		{name: "symlink", symlink: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			day := "2026-12-24"
			dir := DailyCheckpointDir(dataDir, day)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			meta, _ := json.Marshal(DailyCheckpointMeta{Version: DailyCheckpointVersion, Day: day})
			if err := os.WriteFile(filepath.Join(dir, dailyMetaFile), meta, 0o600); err != nil {
				t.Fatal(err)
			}
			snapshot := snapshotPath(dir)
			var outside string
			if tc.symlink {
				outside = filepath.Join(t.TempDir(), "outside.json")
				if err := os.WriteFile(outside, []byte("orchard-01"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, snapshot); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			} else if err := os.WriteFile(snapshot, []byte("not a gzip stream"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := forgetInDailyCheckpoints(dataDir, [][]byte{[]byte("orchard-")}, func(string) bool { return false }, func(string, ...any) {}); err != nil {
				t.Fatalf("forget scan: %v", err)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("unverifiable checkpoint was not removed: %v", err)
			}
			if outside != "" {
				if _, err := os.Stat(outside); err != nil {
					t.Fatalf("symlink target was removed or followed unsafely: %v", err)
				}
			}
		})
	}
}

func TestForgetCheckpointScansCompressedSnapshot(t *testing.T) {
	dataDir := t.TempDir()
	day := "2026-12-24"
	cp, err := openDailyCheckpoint(dataDir, day, false, time.Now, func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	unit := Unit{Ref: "chats/orchard-01", Lines: []norm.Line{{N: 1, Body: "Synthetic"}}}
	decision := triage.Decision{Chat: unit.Ref, Action: triage.Include, Shown: map[int]bool{1: true}}
	if err := cp.writeStage1Snapshot(dailyStage1Snapshot{
		PromptVersion: schema.DailyPrompt, Ruleset: schema.Ruleset,
		UnitsTotal: 1, AdmittedTotal: 1,
		Units: []dailyFrozenUnit{freezeDailyUnit(unit)}, Decisions: []triage.Decision{decision},
	}); err != nil {
		t.Fatal(err)
	}
	if err := forgetInDailyCheckpoints(dataDir, [][]byte{[]byte("orchard-")}, func(string) bool { return false }, func(string, ...any) {}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cp.dir); !os.IsNotExist(err) {
		t.Fatalf("checkpoint containing the forgotten source remains: %v", err)
	}
}

func TestSnapshotScanRejectsOversizedDecompression(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(bytes.Repeat([]byte("synthetic payload "), 1024)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readerContainsAny(gz, [][]byte{[]byte("absent-needle")}, 128); err == nil {
		t.Fatal("oversized decompression was accepted")
	}
}

func TestRunDailyResumeLazyLedgersPrunesBlockedFromDiskAdmitted(t *testing.T) {
	const (
		blockedRef    = "chats/meadow-cove-001"
		allPrivateRef = "chats/meadow-cove-005"
		normalRef     = "chats/meadow-cove-007"
		needle        = "synthetic-private-needle-8b4e"
	)
	dir := t.TempDir()
	clock := ckptClock()
	first := newCkptStepModel(clock)
	c1 := openCkptCurator(t, dir, first, clock, true)
	kb := c1.Src.(*synthMeadowKB)
	privDay := kb.days["meadow-cove-005@"+ckptDay]
	for i := range privDay.Messages {
		privDay.Messages[i].Text += " " + needle
	}
	kb.days["meadow-cove-005@"+ckptDay] = privDay

	// Seed a previously committed split store whose on-disk admitted ledger
	// already contains the sessions that will later be blocked or excluded.
	c1.St.Lock()
	c1.St.S.Admitted[ckptDay] = []string{blockedRef, allPrivateRef, normalRef}
	if err := c1.St.Save(); err != nil {
		c1.St.Unlock()
		t.Fatalf("seed Save: %v", err)
	}
	if _, err := c1.St.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		c1.St.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	c1.St.Unlock()

	ctx1, cancel1 := context.WithCancel(context.Background())
	c1.DailyStageHook = func(stage string) {
		if stage == DailyStageS1 {
			cancel1()
		}
	}
	if _, err := c1.RunDaily(ctx1, ckptDay, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("first run: %v", err)
	}
	_ = c1.St.Close()

	cp := &dailyCheckpoint{dir: DailyCheckpointDir(dir, ckptDay), day: ckptDay, now: clock.Now, logf: func(string, ...any) {}}
	snap, err := cp.readStage1Snapshot(schema.DailyPrompt, schema.Ruleset)
	if err != nil {
		t.Fatalf("readStage1Snapshot: %v", err)
	}
	inSnap := map[string]bool{}
	for _, u := range snap.Units {
		inSnap[u.Ref] = true
	}
	for _, ref := range []string{blockedRef, allPrivateRef, normalRef} {
		if !inSnap[ref] {
			t.Fatalf("fixture %s missing from frozen snapshot", ref)
		}
	}

	second := newCkptStepModel(clock)
	c2 := openCkptCurator(t, dir, second, clock, false)
	_ = c2.St.Close()
	lazySt, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence: true,
		LazyLedgers:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions(LazyLedgers): %v", err)
	}
	lazySt.Now = c2.Now
	c2.St = lazySt
	c2.Live = &Live{}
	if !c2.St.LazyLedgersActive() {
		_ = lazySt.Close()
		t.Fatal("expected LazyLedgersActive() == true")
	}
	if len(c2.St.S.Admitted[ckptDay]) != 0 {
		_ = lazySt.Close()
		t.Fatalf("expected unloaded Admitted ledger before resume, got %v", c2.St.S.Admitted[ckptDay])
	}

	c2.Cfg.BlockChats = []string{"meadow-cove-001"}
	c2.Cfg.PrivateKeywords = []string{needle}
	if _, err := c2.RunDaily(context.Background(), ckptDay, false); err != nil {
		_ = lazySt.Close()
		t.Fatalf("resumed RunDaily commit: %v", err)
	}
	if err := lazySt.Close(); err != nil {
		t.Fatalf("Close lazy store: %v", err)
	}

	rawAdmitted, err := os.ReadFile(filepath.Join(dir, store.LedgerAdmittedFile))
	if err != nil {
		t.Fatalf("read %s: %v", store.LedgerAdmittedFile, err)
	}
	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen split store: %v", err)
	}
	defer reopened.Close()
	got := reopened.S.Admitted[ckptDay]
	for _, removed := range []string{blockedRef, allPrivateRef} {
		if slices.Contains(got, removed) {
			t.Fatalf("removed session %s remained in on-disk Admitted[%s]: %v", removed, ckptDay, got)
		}
		if bytes.Contains(rawAdmitted, []byte(removed)) {
			t.Fatalf("removed session %s remained in %s: %s", removed, store.LedgerAdmittedFile, string(rawAdmitted))
		}
	}
	if !slices.Contains(got, normalRef) {
		t.Fatalf("surviving session %s missing from on-disk Admitted[%s]: %v", normalRef, ckptDay, got)
	}
}
