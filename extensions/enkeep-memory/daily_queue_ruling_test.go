package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func newQueueRulingApp(t *testing.T, now *time.Time) *app {
	t.Helper()
	a, _ := toolApp(t)
	a.c.Live = &curate.Live{}
	a.c.Now = func() time.Time { return *now }
	a.c.Loc = time.UTC
	a.c.Cfg.DailyAt = ""
	a.c.Cfg.WeeklyAt = ""
	a.c.Cfg.FastMinutes = 0
	a.c.Cfg.BackfillDays = 0
	a.c.Cfg.RerunRange = ""
	a.hubLoc = time.UTC
	return a
}

func seedDailyBackoff(a *app, day string, failures int, nextTry time.Time) {
	a.mu.Lock()
	if a.dailyBackoff == nil {
		a.dailyBackoff = map[string]dailyBackoffState{}
	}
	a.dailyBackoff[day] = dailyBackoffState{failures: failures, nextTry: nextTry}
	a.mu.Unlock()
}

func seedValidCompletedDailyRun(a *app, day string, started time.Time) {
	a.c.St.Lock()
	a.c.St.S.Runs = append(a.c.St.S.Runs, &store.Run{
		Kind: "daily", Period: day,
		Started:  started.Format(time.RFC3339),
		Finished: started.Add(10 * time.Minute).Format(time.RFC3339),
	})
	a.c.St.Unlock()
}

func failAllReads(a *app) *toggleFailSource {
	src := &toggleFailSource{Source: a.c.Src, failNext: true, failErr: errors.New("synthetic transient read failure")}
	a.c.Src = src
	return src
}

func TestCompletedDayRerunFailureWaitsForBackoff(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	const day = "2026-12-04"
	seedValidCompletedDailyRun(a, day, time.Date(2026, 12, 5, 4, 0, 0, 0, time.UTC))
	if _, err := a.c.QueueRerun(day, day, now.Format("2006-01-02"), false); err != nil {
		t.Fatal(err)
	}
	src := failAllReads(a)

	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	if _, failures, ok := a.dailyBackoffUntil(day); !ok || failures != 1 {
		t.Fatalf("rerun backoff = ok=%v failures=%d, want 1", ok, failures)
	}
	calls := src.recentN.Load()
	now = now.Add(time.Minute)
	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	if got := src.recentN.Load(); got != calls {
		t.Fatalf("rerun retried after one minute: calls %d -> %d", calls, got)
	}
	now = now.Add(4 * time.Minute)
	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	if got := src.recentN.Load(); got <= calls {
		t.Fatalf("rerun did not retry when backoff expired: calls %d -> %d", calls, got)
	}
}

func TestYesterdayForcedFailureGetsBackoff(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	const day = "2026-12-06"
	if _, err := a.c.QueueRerun(day, day, now.Format("2006-01-02"), true); err != nil {
		t.Fatal(err)
	}
	failAllReads(a)
	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	if _, failures, ok := a.dailyBackoffUntil(day); !ok || failures != 1 {
		t.Fatalf("forced yesterday backoff = ok=%v failures=%d, want 1", ok, failures)
	}
}

func TestOldForcedBackoffDoesNotBlockYesterdayOrWeekly(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	const oldDay = "2026-12-05"
	t.Run("yesterday", func(t *testing.T) {
		a := newQueueRulingApp(t, &now)
		a.c.Cfg.DailyAt = "03:30"
		writeAppCheckpointMeta(t, a.c.St.Dir, oldDay, curate.DailyStageS2)
		if _, err := a.c.QueueRerun(oldDay, oldDay, now.Format("2006-01-02"), true); err != nil {
			t.Fatal(err)
		}
		seedDailyBackoff(a, oldDay, 1, now.Add(time.Hour))
		a.tick(context.Background())
		if !a.attempted("2026-12-06") {
			t.Fatal("yesterday's formal run did not start behind the blocked old day")
		}
		waitUntilIdle(t, a, 15*time.Second)
	})
	t.Run("weekly", func(t *testing.T) {
		a := newQueueRulingApp(t, &now)
		a.c.Cfg.DailyAt = "03:30"
		a.c.Cfg.WeeklyAt = "05:30"
		seedValidCompletedDailyRun(a, "2026-12-06", time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC))
		writeAppCheckpointMeta(t, a.c.St.Dir, oldDay, curate.DailyStageS2)
		seedDailyBackoff(a, oldDay, 1, now.Add(time.Hour))
		a.tick(context.Background())
		waitUntilIdle(t, a, 15*time.Second)
		lastWeek := curate.ISOWeek("2026-12-06")
		if !a.ran("weekly", lastWeek) {
			t.Fatalf("weekly run did not complete behind the blocked old day; tried=%v", a.tried)
		}
	})
}

func TestAlternatingDailyFailuresKeepIndependentCounts(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	days := []string{"2026-12-03", "2026-12-04"}
	for _, day := range days {
		writeAppCheckpointMeta(t, a.c.St.Dir, day, curate.DailyStageS2)
	}
	failAllReads(a)

	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	for _, day := range days {
		if _, failures, ok := a.dailyBackoffUntil(day); !ok || failures != 1 {
			t.Fatalf("%s failures = %d ok=%v, want 1", day, failures, ok)
		}
	}
	now = now.Add(6 * time.Minute)
	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	if _, failures, _ := a.dailyBackoffUntil(days[0]); failures != 2 {
		t.Fatalf("%s failures = %d, want 2", days[0], failures)
	}
	if _, failures, ok := a.dailyBackoffUntil(days[1]); !ok || failures != 1 {
		t.Fatalf("%s record was reset by another day's failure: failures=%d ok=%v", days[1], failures, ok)
	}
}

func TestHistoryYieldStopsDuringBackoffAndResumesAfterExpiry(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	const day = "2026-12-05"
	writeAppCheckpointMeta(t, a.c.St.Dir, day, curate.DailyStageS2)
	if !a.historyYieldsForDailyResume(now) {
		t.Fatal("runnable unfinished day should yield history")
	}
	seedDailyBackoff(a, day, 1, now.Add(5*time.Minute))
	if a.historyYieldsForDailyResume(now) {
		t.Fatal("backing-off day must not yield history")
	}
	if !a.historyYieldsForDailyResume(now.Add(6 * time.Minute)) {
		t.Fatal("expired backoff should yield history again")
	}
}

func TestForcedFailureResumeKeepsCheckpointIdentity(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	const day = "2026-12-05"
	if _, err := a.c.QueueRerun(day, day, now.Format("2006-01-02"), true); err != nil {
		t.Fatal(err)
	}
	failAllReads(a)
	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	first, err := readDailyMetaForAppTest(a, day)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	second, err := readDailyMetaForAppTest(a, day)
	if err != nil {
		t.Fatal(err)
	}
	if second.Resumes == 0 || second.RunID != first.RunID {
		t.Fatalf("checkpoint was reset: first=%+v second=%+v", first, second)
	}
}

func TestS6YieldWaitsFirstTierWithoutFailureCount(t *testing.T) {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	a := newQueueRulingApp(t, &now)
	const day = "2026-12-06"
	dir := curate.DailyCheckpointDir(a.c.St.Dir, day)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta := curate.DailyCheckpointMeta{
		Version: curate.DailyCheckpointVersion, Day: day,
		PromptVer: schema.DailyPrompt, Ruleset: schema.Ruleset,
		CompletedStages: []string{curate.DailyStageS1, curate.DailyStageS2, curate.DailyStageS3,
			curate.DailyStageS3b, curate.DailyStageS4a, curate.DailyStageS4c, curate.DailyStageS5},
		Done: 1, Total: 1,
	}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	stage1 := map[string]any{
		"version": 1, "day": day, "complete": true, "stance_units_set": true,
		"stance_units": []stance.Unit{{Ref: "chats/synthetic-01", Day: day}},
	}
	b, _ = json.Marshal(stage1)
	if err := os.WriteFile(filepath.Join(dir, "stage1-triage.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	a.c.Cfg.StanceLayer = curate.StanceLayerShadow
	a.c.Cfg.ModelPrimary = []string{"gemini-2.5-flash"}
	a.c.Logf = func(format string, args ...any) {
		t.Logf(format, args...)
		if strings.Contains(format, "resumes after its commit") {
			a.SetPauseBackground(true)
		}
	}
	// Keep the memory guard independent from this deterministic pause signal.
	t.Setenv("ENKEEP_STANCE_MEMORY_YIELD_MIB", "1024")

	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	nextTry, failures, ok := a.dailyBackoffUntil(day)
	if !ok || failures != 0 {
		t.Fatalf("S6 yield backoff = ok=%v failures=%d, want a first-tier hold with 0 failures", ok, failures)
	}
	if got := nextTry.Sub(now); got != 5*time.Minute {
		t.Fatalf("S6 yield wait = %s, want 5m", got)
	}
	first, err := readDailyMetaForAppTest(a, day)
	if err != nil {
		t.Fatal(err)
	}
	a.SetPauseBackground(false)
	now = now.Add(time.Minute)
	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	afterMinute, _ := readDailyMetaForAppTest(a, day)
	if afterMinute.Resumes != first.Resumes {
		t.Fatalf("day re-entered during first-tier wait: resumes %d -> %d", first.Resumes, afterMinute.Resumes)
	}
	now = now.Add(4 * time.Minute)
	a.tick(context.Background())
	waitUntilIdle(t, a, 15*time.Second)
	afterRetry, err := readDailyMetaForAppTest(a, day)
	if err != nil {
		t.Fatal(err)
	}
	if afterRetry.Resumes <= first.Resumes {
		t.Fatalf("day did not retry when the first tier expired: resumes %d -> %d", first.Resumes, afterRetry.Resumes)
	}
	if _, failures, _ := a.dailyBackoffUntil(day); failures != 0 {
		t.Fatalf("S6 yield increased failure count to %d", failures)
	}
}

func readDailyMetaForAppTest(a *app, day string) (*curate.DailyCheckpointMeta, error) {
	b, err := os.ReadFile(filepath.Join(curate.DailyCheckpointDir(a.c.St.Dir, day), "meta.json"))
	if err != nil {
		return nil, err
	}
	var meta curate.DailyCheckpointMeta
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}
