package db

import (
	"testing"
	"time"
)

func TestCodexWakeRecoveryPersistsAttemptAndAlert(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	row := CodexWakeRecovery{MachineID: "box", SessionID: "thread-1", Generation: "wake:park-1",
		Attempts: 1, LastError: "permission dialog", NextAttemptAt: now.Add(time.Minute), UpdatedAt: now}
	if err := d.PutCodexWakeRecovery(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, ok, err := d.GetCodexWakeRecovery(ctx, string(row.MachineID), string(row.SessionID))
	if err != nil || !ok || got.Attempts != 1 || got.Done || got.Alerted || got.LastError != row.LastError ||
		!got.NextAttemptAt.Equal(row.NextAttemptAt) {
		t.Fatalf("get row=%+v ok=%t err=%v", got, ok, err)
	}
	due, err := d.DueCodexWakeRecoveries(ctx, now, 20)
	if err != nil || len(due) != 0 {
		t.Fatalf("future attempt due=%+v err=%v", due, err)
	}
	row.Attempts, row.Done, row.Alerted = 3, true, true
	row.NextAttemptAt = now
	if err := d.PutCodexWakeRecovery(ctx, row); err != nil {
		t.Fatal(err)
	}
	due, err = d.DueCodexWakeRecoveries(ctx, now.Add(time.Hour), 20)
	if err != nil || len(due) != 0 {
		t.Fatalf("terminal row due=%+v err=%v", due, err)
	}
}
