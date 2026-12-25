package tuisubmit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
)

type inputReportWakeKey struct{}

// WithInputReportWake binds wakeups to one serving connection. The journal
// keeps outcomes safe when the connection is replaced or the channel fills.
func WithInputReportWake(ctx context.Context) context.Context {
	return context.WithValue(ctx, inputReportWakeKey{}, make(chan string, 32))
}

func inputReportWake(ctx context.Context) chan string {
	if ctx == nil {
		return nil
	}
	wake, _ := ctx.Value(inputReportWakeKey{}).(chan string)
	return wake
}

// ScheduleInputReport wakes the reporter for a session with a journal update.
func ScheduleInputReport(ctx context.Context, id string) {
	select {
	case inputReportWake(ctx) <- id:
	default: // the periodic scan picks up a missed wake
	}
}

// ForEachInputJournal visits the sessions with a journal or accepted messages on disk.
func ForEachInputJournal(ctx context.Context, dir string, visit func(string)) {
	entries, _ := os.ReadDir(dir)
	seen := map[string]bool{}
	for _, file := range entries {
		if ctx.Err() != nil {
			return
		}
		id, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok {
			id, ok = strings.CutSuffix(file.Name(), ".accepted")
		}
		if ok && !seen[id] {
			seen[id] = true
			visit(id)
		}
	}
}

// RunInputReports uses one sender for the connection. Journal updates wake it
// immediately, and the scan retries failures and wakes that did not fit.
func RunInputReports(ctx context.Context, dir string, send func(context.Context, devicewire.ModelInputReport) error,
	result func(string, bool, error)) {
	wake := inputReportWake(ctx)
	flush := func(id string) {
		notice, err := FlushInputReports(ctx, filepath.Join(dir, id+".json"), send)
		if errors.Is(err, os.ErrNotExist) || ctx.Err() != nil {
			err = nil
		}
		if notice || err != nil {
			result(id, notice, err)
		}
	}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	ForEachInputJournal(ctx, dir, flush)
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-wake:
			flush(id)
		case <-tick.C:
			ForEachInputJournal(ctx, dir, flush)
		}
	}
}

func readInputAcks(path string) ([]devicewire.ModelInputReport, error) {
	raw, err := os.ReadFile(path + ".acks")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var acks []devicewire.ModelInputReport
	err = json.Unmarshal(raw, &acks)
	return acks, err
}

func writeInputAcks(path string, acks []devicewire.ModelInputReport) error {
	raw, err := json.Marshal(acks)
	if err != nil {
		return err
	}
	return writeTUIInputFile(path+".acks", raw)
}

func reportedInputs(path string) func(tuiPendingInput) bool {
	acks, err := readInputAcks(path)
	reported := make(map[devicewire.ModelInputReport]bool, len(acks))
	for _, ack := range acks {
		reported[ack] = err == nil
	}
	return func(in tuiPendingInput) bool { return in.Status != "" && reported[in.report()] }
}

// unacknowledgedInputs drops what the hub has, except a recent input that can still turn out read.
func unacknowledgedInputs(path string, inputs []tuiPendingInput) []tuiPendingInput {
	reported := reportedInputs(path)
	return slices.DeleteFunc(inputs, func(in tuiPendingInput) bool {
		return reported(in) && (!in.lateRead() || time.Since(in.Sent) > lateReadKeep)
	})
}

// unreportedInputs are the settled inputs the hub does not have yet.
func unreportedInputs(path string, inputs []tuiPendingInput) []tuiPendingInput {
	reported := reportedInputs(path)
	return slices.DeleteFunc(slices.Clone(inputs), func(in tuiPendingInput) bool { return in.Status == "" || reported(in) })
}

// FlushInputReports records acknowledgements separately so a resident bridge
// can own and write the journal without waiting on a network call. The report
// lock also serializes sends across overlapping node connections.
func FlushInputReports(ctx context.Context, path string, send func(context.Context, devicewire.ModelInputReport) error) (unconfirmed bool, err error) {
	wait, cancel := context.WithTimeout(ctx, tuiRecoveryWait)
	defer cancel()
	lock, err := lockTUIInputs(wait, path+".report.lock")
	if err != nil {
		return false, err
	}
	defer lock.Close()
	inputs, err := readTUIInputs(path)
	if err != nil {
		return false, err
	}
	acks, err := readInputAcks(path)
	if err != nil {
		return false, err
	}
	reports := inputReports(inputs)
	active := make(map[devicewire.ModelInputReport]bool, len(reports))
	for _, proof := range reports {
		active[proof] = true
	}
	oldLen := len(acks)
	acks = slices.DeleteFunc(acks, func(proof devicewire.ModelInputReport) bool {
		if !active[proof] {
			return true
		}
		delete(active, proof)
		return false
	})
	if len(acks) != oldLen {
		if err := writeInputAcks(path, acks); err != nil {
			return false, err
		}
	}
	for _, proof := range reports {
		if !active[proof] || !proof.Valid() {
			continue
		}
		call, cancel := context.WithTimeout(ctx, 8*time.Second)
		err := send(call, proof)
		cancel()
		if err != nil {
			return unconfirmed, err
		}
		acks = append(acks, proof)
		if err := writeInputAcks(path, acks); err != nil {
			return unconfirmed, err
		}
		delete(active, proof)
		unconfirmed = unconfirmed || proof.State == devicewire.ModelInputUnconfirmed
	}
	return unconfirmed, nil
}
