package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func writeAppCheckpointMeta(t *testing.T, dataDir, day, stage string) {
	t.Helper()
	dir := curate.DailyCheckpointDir(dataDir, day)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := curate.DailyCheckpointMeta{
		Version: curate.DailyCheckpointVersion, Day: day, PromptVer: schema.DailyPrompt,
		Ruleset: schema.Ruleset, Stage: stage, Finished: false,
	}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTickRunsUnfinishedDaysOldestFirstSingleFlight(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	a.c.Now = func() time.Time { return now }
	a.c.Loc = time.UTC
	a.c.Cfg.DailyAt = ""
	a.c.Cfg.WeeklyAt = ""
	a.c.Cfg.FastMinutes = 0
	a.c.Cfg.BackfillDays = 0
	a.c.Cfg.RerunRange = ""
	a.hubLoc = time.UTC

	writeAppCheckpointMeta(t, st.Dir, "2026-12-23", curate.DailyStageS2)
	writeAppCheckpointMeta(t, st.Dir, "2026-12-24", curate.DailyStageS1)

	var mu sync.Mutex
	var started []string
	inFlight := false
	a.startPassForTest = func(_ context.Context, kind, period string) bool {
		if kind != "daily" {
			t.Errorf("start kind = %q, want daily", kind)
		}
		mu.Lock()
		defer mu.Unlock()
		if inFlight {
			t.Error("overlapping daily starts")
		}
		inFlight = true
		started = append(started, period)
		inFlight = false
		return true
	}

	a.tick(context.Background())
	if err := os.RemoveAll(curate.DailyCheckpointDir(st.Dir, "2026-12-23")); err != nil {
		t.Fatal(err)
	}
	a.tick(context.Background())
	mu.Lock()
	got := slices.Clone(started)
	mu.Unlock()
	want := []string{"2026-12-23", "2026-12-24"}
	if !slices.Equal(got, want) {
		t.Fatalf("daily start order = %v, want %v", got, want)
	}
}

func TestTickSkipsBlockedOldestDayAndStartsNext(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	a.c.Now = func() time.Time { return now }
	a.c.Loc = time.UTC
	a.c.Cfg.DailyAt = ""
	a.c.Cfg.WeeklyAt = ""
	a.c.Cfg.FastMinutes = 0
	a.c.Cfg.BackfillDays = 0
	a.c.Cfg.RerunRange = ""
	a.hubLoc = time.UTC
	writeAppCheckpointMeta(t, st.Dir, "2026-12-23", curate.DailyStageS2)
	writeAppCheckpointMeta(t, st.Dir, "2026-12-24", curate.DailyStageS1)
	var started []string
	a.startPassForTest = func(_ context.Context, _ string, period string) bool {
		started = append(started, period)
		return true
	}
	a.dailyBackoff = map[string]dailyBackoffState{"2026-12-23": {nextTry: now.Add(time.Hour)}}
	a.tick(context.Background())
	if !slices.Equal(started, []string{"2026-12-24"}) {
		t.Fatalf("starts = %v, want the unblocked newer day", started)
	}
}

func TestRealStartRetriesOlderUnfinishedDayAfterBackoff(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a.c.Now = func() time.Time { return now }
	a.c.Loc = time.UTC
	a.c.Cfg.DailyAt = ""
	a.c.Cfg.WeeklyAt = ""
	a.c.Cfg.FastMinutes = 0
	a.c.Cfg.BackfillDays = 0
	a.c.Cfg.RerunRange = ""
	a.hubLoc = time.UTC
	const day = "2026-12-05"
	writeAppCheckpointMeta(t, st.Dir, day, curate.DailyStageS2)
	src := &toggleFailSource{Source: a.c.Src, failNext: true, failErr: errors.New("synthetic transient read failure")}
	a.c.Src = src

	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	if _, failures, ok := a.dailyBackoffUntil(day); !ok || failures != 1 {
		t.Fatalf("older unfinished formal day backoff = ok=%v failures=%d, want 1", ok, failures)
	}
	if !a.attempted(day) {
		t.Fatal("expected the ordinary failed attempt to remain recorded")
	}

	src.mu.Lock()
	src.failNext = false
	src.mu.Unlock()
	now = now.Add(5 * time.Minute)
	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	if got := src.recentN.Load(); got < 2 {
		t.Fatalf("Recent calls = %d, want a retry after backoff", got)
	}
	if _, _, ok := a.dailyBackoffUntil(day); ok {
		t.Fatal("daily backoff was not cleared after the successful retry")
	}
}

type blockingRecentSource struct {
	kbsrc.Source
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *blockingRecentSource) Recent(ctx context.Context, since, until time.Time) ([]wire.KBEntry, error) {
	s.once.Do(func() { close(s.entered) })
	select {
	case <-s.release:
		return s.Source.Recent(ctx, since, until)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestRealStartPassIsSingleFlight(t *testing.T) {
	a, _ := toolApp(t)
	a.c.Live = &curate.Live{}
	src := &blockingRecentSource{Source: a.c.Src, entered: make(chan struct{}), release: make(chan struct{})}
	a.c.Src = src
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(src.release) }) }
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if !a.startPass(ctx, "daily", "2026-12-06") {
		t.Fatal("first real startPass was refused")
	}
	select {
	case <-src.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("first daily pass did not reach the knowledge-base read")
	}
	if a.startPass(ctx, "daily", "2026-12-05") {
		t.Fatal("second real startPass started while the first was running")
	}
	release()
	waitUntilIdle(t, a, 15*time.Second)
}

func TestUnfinishedDailyPreemptsHistoryLane(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	now := time.Date(2026, 12, 25, 4, 0, 0, 0, time.UTC)
	a.c.Now = func() time.Time { return now }
	a.c.Loc = time.UTC
	a.c.Cfg.DailyAt = ""
	a.c.Cfg.WeeklyAt = ""
	a.c.Cfg.FastMinutes = 0
	a.c.Cfg.BackfillDays = 0
	a.c.Cfg.RerunRange = ""
	a.hubLoc = time.UTC
	writeAppCheckpointMeta(t, st.Dir, "2026-12-23", curate.DailyStageS2)

	a.startPassForTest = func(context.Context, string, string) bool { return true }
	a.tick(context.Background())

	hl := curate.DefaultHistoryLane()
	hl.Enabled = true
	hl.Mode = curate.HistoryModeShadow
	hl.Windows = []string{"00:00-23:59"}
	a.c.UpdateConfig(func(cf *curate.Config) { cf.HistoryLane = hl })
	a.histSeams = &historyRunSeams{
		Caller:       &wiringFakeCaller{},
		Now:          func() time.Time { return now },
		Sleep:        func(context.Context, time.Duration) error { return nil },
		MemorySample: func() int64 { return 64 },
	}
	a.histMu.Lock()
	a.histLastDiscover = now
	a.histMu.Unlock()
	a.maybeRunHistory(context.Background())
	a.histMu.Lock()
	running := a.histRunning
	a.histMu.Unlock()
	if running {
		t.Fatal("history lane started while an unfinished daily pass was runnable")
	}
	if !a.historyYieldsForDailyResume(now) {
		t.Fatal("history yield predicate = false, want true")
	}
}

func TestUnfinishedCheckpointWarningAppearsInStatusAndUI(t *testing.T) {
	a, st := toolApp(t)
	a.c.Live = &curate.Live{}
	days := []string{"2026-12-19", "2026-12-20", "2026-12-21", "2026-12-22", "2026-12-23", "2026-12-24"}
	for _, day := range days {
		writeAppCheckpointMeta(t, st.Dir, day, curate.DailyStageS2)
	}
	status, err := call(t, a, "enkeep_rerun_status", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Unfinished daily checkpoints: count=6/7", "level=WARN", "bytes=", "days=2026-12-19"} {
		if !strings.Contains(status, want) {
			t.Errorf("rerun status missing %q:\n%s", want, status)
		}
	}
	view, err := a.health(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(view); err != nil {
		t.Fatalf("health view: %v", err)
	}
	raw, _ := json.Marshal(view)
	page := string(raw)
	if !strings.Contains(page, "Unfinished daily checkpoints") || !strings.Contains(page, "count=6/7") {
		t.Fatalf("health page missing unfinished-checkpoint warning: %s", page)
	}
}
