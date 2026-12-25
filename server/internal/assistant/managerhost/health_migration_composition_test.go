package managerhost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

type fakeHealthDrainSource struct {
	report extmgr.ExtensionDrainReport
}

func (s fakeHealthDrainSource) DrainExtensions(context.Context, extmgr.ExtensionDrainRequest) extmgr.ExtensionDrainReport {
	return s.report
}

func (s fakeHealthDrainSource) ResumeExtensions(context.Context, []string) extmgr.ExtensionDrainReport {
	return s.report
}

func TestHealthMigrationResumeUsesItemResultNotDrainedFlag(t *testing.T) {
	report := extmgr.ExtensionDrainReport{
		AllSafe: true,
		Drained: false,
		Extensions: []extmgr.ExtensionDrainItem{{
			ID:     wireids.ExtensionID(healthhost.ProviderID),
			Result: wire.DrainResult{Resumed: true},
		}},
	}
	drain := healthMigrationDrain{source: fakeHealthDrainSource{report: report}}
	if err := drain.ResumeLegacyHealth(t.Context()); err != nil {
		t.Fatalf("resume with Resumed=true and Drained=false: %v", err)
	}
	if err := drain.StartClaimedHealth(t.Context()); err != nil {
		t.Fatalf("claimed start should use the same item result: %v", err)
	}

	report.Extensions[0].Error = "process failed"
	if err := drain.ResumeLegacyHealth(t.Context()); err == nil {
		t.Fatal("resume ignored item error")
	}

	report.Extensions[0].Error = ""
	report.Extensions[0].Result.Resumed = false
	if err := drain.ResumeLegacyHealth(t.Context()); err == nil {
		t.Fatal("resume ignored Result.Resumed=false")
	}
}

type fakeHealthInspectionSource struct {
	t        *testing.T
	snapshot *extwire.ExtensionDataSnapshot
}

func (s fakeHealthInspectionSource) InspectClaimedMigrationTarget(
	context.Context, modapi.ClaimedModuleContract) (db.HealthMigrationInstallation, error) {
	return db.HealthMigrationInstallation{}, nil
}

func (s fakeHealthInspectionSource) ExtensionDataSnapshot(
	_ context.Context, id, stateFile string, readState bool) (*extwire.ExtensionDataSnapshot, error) {
	if id != healthWaterExtensionID || stateFile != healthWaterStateFile {
		s.t.Errorf("unexpected Water request id=%q state=%q", id, stateFile)
	}
	if !readState {
		s.t.Error("Water preflight must read the persisted state")
	}
	return s.snapshot, nil
}

func (s fakeHealthInspectionSource) DisableExtensionData(http.ResponseWriter, *http.Request,
	string, string, string) bool {
	return true
}

const (
	healthWaterExtensionID = "water"
	healthWaterStateFile   = "water.json"
)

func TestHealthMigrationInspectorWiresExtensionDataSource(t *testing.T) {
	snapshot := &extwire.ExtensionDataSnapshot{
		StorageKey: "water-key", Version: "1.2.3", Enabled: true,
		Config: extwire.ExtensionConfigDocument(`{"goal_ml":2000}`), State: extwire.ExtensionStateDocument(`{"pending":true}`),
	}
	inspector := healthMigrationInspector{source: fakeHealthInspectionSource{t: t, snapshot: snapshot}}
	var _ healthhost.ExtensionDataSource = inspector

	water := healthhost.NewWaterExtensions(inspector)
	if water == nil {
		t.Fatal("WaterExtensions was not adapted from the manager data source")
	}
	extension, err := water.WaterExtension(t.Context(), true)
	if err != nil {
		t.Fatalf("WaterExtension: %v", err)
	}
	if extension == nil || extension.StorageKey != "water-key" || !extension.Enabled ||
		string(extension.State) != `{"pending":true}` {
		t.Fatalf("water snapshot = %+v", extension)
	}
}

type fakeMigrationProcess struct {
	calls  int
	err    error
	closed bool
}

func (p *fakeMigrationProcess) ConvertMigrationDomain(
	context.Context, string, json.RawMessage) (db.HealthMigrationDomainResult, error) {
	p.calls++
	if p.err != nil {
		return db.HealthMigrationDomainResult{}, p.err
	}
	return db.HealthMigrationDomainResult{Version: 1}, nil
}

func (p *fakeMigrationProcess) Close() error {
	p.closed = true
	return nil
}

func TestHealthMigrationConverterRebuildsAfterCanceledRequest(t *testing.T) {
	var starts int
	var startCtx context.Context
	first := &fakeMigrationProcess{err: context.Canceled}
	second := &fakeMigrationProcess{}
	converter := &healthMigrationConverter{
		inspect: func(context.Context) (db.HealthMigrationInstallation, error) {
			return db.HealthMigrationInstallation{}, nil
		},
		start: func(ctx context.Context, _ db.HealthMigrationTarget) (healthMigrationProcess, error) {
			starts++
			startCtx = ctx
			if starts == 1 {
				return first, nil
			}
			return second, nil
		},
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := converter.ConvertHealthLegacy(canceled, "archive", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("first conversion error = %v, want canceled", err)
	}
	if !first.closed || converter.process != nil {
		t.Fatalf("dead process retained: closed=%v process=%v", first.closed, converter.process)
	}
	if startCtx.Err() != nil {
		t.Fatalf("process startup inherited request cancellation: %v", startCtx.Err())
	}

	if _, err := converter.ConvertHealthLegacy(t.Context(), "archive", nil); err != nil {
		t.Fatalf("rebuild conversion: %v", err)
	}
	if starts != 2 || second.calls != 1 {
		t.Fatalf("starts=%d second calls=%d", starts, second.calls)
	}

	if _, err := converter.ConvertHealthLegacy(t.Context(), "archive", nil); err != nil {
		t.Fatalf("cached process conversion: %v", err)
	}
	if starts != 2 || second.calls != 2 {
		t.Fatalf("process was restarted unnecessarily: starts=%d calls=%d", starts, second.calls)
	}
	if err := converter.Close(); err != nil || !second.closed || converter.process != nil {
		t.Fatalf("Close did not release process: err=%v closed=%v", err, second.closed)
	}
}
