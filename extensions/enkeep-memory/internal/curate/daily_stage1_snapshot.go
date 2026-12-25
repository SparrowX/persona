package curate

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

const (
	dailyStage1SnapshotFile    = "stage1-snapshot.json.gz"
	dailyStage1SnapshotVersion = 1
	// The compressed snapshot is small; this bound keeps a damaged or malicious
	// checkpoint from turning a resume into an unbounded allocation.
	maxDailyStage1SnapshotBytes = 256 << 20
)

// dailyStage1Snapshot is the frozen Stage 1 input for one day. It deliberately
// contains only units admitted to Stage 2, plus the compact side data needed to
// rebuild the same requests without another knowledge-base read.
type dailyStage1Snapshot struct {
	SchemaVersion   int                                  `json:"schema_version"`
	Day             string                               `json:"day"`
	PromptVersion   string                               `json:"prompt_version"`
	Ruleset         string                               `json:"ruleset"`
	Owner           []string                             `json:"owner,omitempty"`
	Language        string                               `json:"language,omitempty"`
	UnitsTotal      int                                  `json:"units_total"`
	AdmittedTotal   int                                  `json:"admitted_total"`
	RefusedSkipped  int                                  `json:"refused_skipped,omitempty"`
	Units           []dailyFrozenUnit                    `json:"units"`
	Decisions       []triage.Decision                    `json:"decisions"`
	Known           *dailyKnownSnapshot                  `json:"known,omitempty"`
	RecordingByKind map[string]*store.RecordingKindStats `json:"recording_by_kind,omitempty"`
	DroppedRefs     []string                             `json:"dropped_refs,omitempty"`
	RecordingRes    []dailyRecordingResolutionSnapshot   `json:"recording_resolutions,omitempty"`
	Funnel          store.Funnel                         `json:"funnel,omitempty"`
	TriageCounts    map[string]int                       `json:"triage_counts,omitempty"`
	Collector       json.RawMessage                      `json:"collector,omitempty"`
}

// collectorCheckpoint is implemented by source collectors whose pending cursors
// and session metadata must survive a skipped Stage 1 scan.
type collectorCheckpoint interface {
	ExportDailyReadState() ([]byte, error)
	ImportDailyReadState([]byte) error
}

func (c *Curator) exportCollectorCheckpoint() json.RawMessage {
	if c == nil || c.Collect == nil {
		return nil
	}
	cp, ok := c.Collect.(collectorCheckpoint)
	if !ok {
		return nil
	}
	raw, err := cp.ExportDailyReadState()
	if err != nil {
		return nil
	}
	return json.RawMessage(raw)
}

func (c *Curator) importCollectorCheckpoint(raw json.RawMessage) {
	if c == nil || c.Collect == nil || len(raw) == 0 {
		return
	}
	cp, ok := c.Collect.(collectorCheckpoint)
	if !ok {
		return
	}
	if err := cp.ImportDailyReadState(raw); err != nil {
		// The digest can still resume; a source cursor that cannot be restored is
		// safer to reread later than to advance incorrectly. Never log the payload.
		c.logf("daily source-read checkpoint could not be restored")
	}
}

var memguardSample = memguard.Sample

type dailyFrozenUnit struct {
	Unit
	Kind     string `json:"kind"`
	Revision string `json:"revision,omitempty"`
}

func freezeDailyUnit(u Unit) dailyFrozenUnit {
	kind := u.Meta.Kind
	if kind == "" {
		kind = u.Entity
	}
	return dailyFrozenUnit{Unit: u, Kind: kind, Revision: u.CurrRev}
}

func (u dailyFrozenUnit) unfreeze() Unit {
	out := u.Unit
	if out.Meta.Kind == "" {
		out.Meta.Kind = u.Kind
	}
	if out.CurrRev == "" {
		out.CurrRev = u.Revision
	}
	return out
}

type dailyRecordingResolutionSnapshot struct {
	ID         string `json:"id"`
	Reason     string `json:"reason"`
	Cursor     string `json:"cursor,omitempty"`
	ClearDirty bool   `json:"clear_dirty,omitempty"`
}

type dailyKnownSnapshot struct {
	People   map[string]string   `json:"people,omitempty"`
	Projects map[string]string   `json:"projects,omitempty"`
	ByName   map[string][]string `json:"by_name,omitempty"`
	Topics   []string            `json:"topics,omitempty"`
	Weak     bool                `json:"weak,omitempty"`
	K7       bool                `json:"k7,omitempty"`
	K7Group  bool                `json:"k7_group,omitempty"`
	Contacts []string            `json:"contacts,omitempty"`
}

type dailyStage1SnapshotEnvelope struct {
	Version int             `json:"version"`
	SHA256  string          `json:"sha256"`
	Payload json.RawMessage `json:"payload"`
}

func snapshotPath(dir string) string {
	return filepath.Join(dir, dailyStage1SnapshotFile)
}

func (cp *dailyCheckpoint) writeStage1Snapshot(s dailyStage1Snapshot) error {
	if cp == nil || cp.closed {
		return nil
	}
	s.SchemaVersion = dailyStage1SnapshotVersion
	s.Day = cp.day
	body, err := json.Marshal(&s)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	env, err := json.Marshal(dailyStage1SnapshotEnvelope{
		Version: dailyStage1SnapshotVersion,
		SHA256:  hex.EncodeToString(sum[:]),
		Payload: body,
	})
	if err != nil {
		return err
	}
	path := snapshotPath(cp.dir)
	if err := os.MkdirAll(cp.dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(cp.dir, 0o700); err != nil {
		return fmt.Errorf("checkpoint directory permissions cannot be tightened")
	}
	tmp, err := os.CreateTemp(cp.dir, ".stage1-snapshot-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	_ = tmp.Chmod(0o600)
	gz := gzip.NewWriter(tmp)
	if _, err := gz.Write(env); err != nil {
		_ = gz.Close()
		_ = tmp.Close()
		return err
	}
	if err := gz.Close(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	return syncDir(cp.dir)
}

func (cp *dailyCheckpoint) readStage1Snapshot(promptVersion, ruleset string) (*dailyStage1Snapshot, error) {
	if cp == nil {
		return nil, os.ErrNotExist
	}
	path := snapshotPath(cp.dir)
	if di, err := os.Lstat(cp.dir); err != nil {
		return nil, err
	} else if !di.IsDir() {
		return nil, fmt.Errorf("checkpoint directory is not a real directory")
	} else if di.Mode().Perm() != 0o700 {
		if err := os.Chmod(cp.dir, 0o700); err != nil {
			return nil, fmt.Errorf("checkpoint directory permissions cannot be tightened")
		}
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular snapshot file")
	}
	if fi.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			return nil, fmt.Errorf("snapshot permissions cannot be tightened")
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	openedInfo, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !openedInfo.Mode().IsRegular() || openedInfo.Mode().Perm() != 0o600 || !os.SameFile(fi, openedInfo) {
		return nil, fmt.Errorf("snapshot changed while it was being opened")
	}
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	raw, err := io.ReadAll(io.LimitReader(gz, maxDailyStage1SnapshotBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxDailyStage1SnapshotBytes {
		return nil, fmt.Errorf("snapshot too large")
	}
	var env dailyStage1SnapshotEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	if env.Version != dailyStage1SnapshotVersion {
		return nil, fmt.Errorf("snapshot version mismatch")
	}
	sum := sha256.Sum256(env.Payload)
	if !strings.EqualFold(env.SHA256, hex.EncodeToString(sum[:])) {
		return nil, fmt.Errorf("snapshot checksum mismatch")
	}
	var s dailyStage1Snapshot
	if err := json.Unmarshal(env.Payload, &s); err != nil {
		return nil, err
	}
	if s.SchemaVersion != dailyStage1SnapshotVersion || s.Day != cp.day ||
		s.PromptVersion != promptVersion || s.Ruleset != ruleset ||
		len(s.Units) != len(s.Decisions) || s.AdmittedTotal != len(s.Units) {
		return nil, fmt.Errorf("snapshot metadata mismatch")
	}
	for i := range s.Units {
		if s.Units[i].Ref == "" || s.Decisions[i].Chat != s.Units[i].Ref {
			return nil, fmt.Errorf("snapshot unit alignment mismatch")
		}
	}
	return &s, nil
}

func (s *dailyStage1Snapshot) admittedUnits() []Unit {
	if s == nil {
		return nil
	}
	out := make([]Unit, len(s.Units))
	for i := range s.Units {
		out[i] = s.Units[i].unfreeze()
	}
	return out
}

func (cp *dailyCheckpoint) removeStage1Snapshot() {
	if cp == nil {
		return
	}
	if err := os.Remove(snapshotPath(cp.dir)); err != nil && !os.IsNotExist(err) {
		// Do not include the path or the underlying error: both can reveal the
		// installation, and the snapshot's contents must never reach logs.
		cp.logf("daily %s frozen stage-1 snapshot removal failed", cp.day)
	}
}

func snapshotKnownFrom(k *known) *dailyKnownSnapshot {
	if k == nil {
		return nil
	}
	out := &dailyKnownSnapshot{
		People:   cloneStringMap(k.people),
		Projects: cloneStringMap(k.projects),
		ByName:   make(map[string][]string, len(k.byName)),
		Topics:   append([]string(nil), k.topics...),
		Weak:     k.weak,
		K7:       k.k7,
		K7Group:  k.k7group,
		Contacts: append([]string(nil), k.contacts...),
	}
	for name, refs := range k.byName {
		out.ByName[name] = append([]string(nil), refs...)
	}
	return out
}

func (s *dailyKnownSnapshot) restore() *known {
	k := &known{
		people:   map[string]string{},
		projects: map[string]string{},
		byName:   map[string][]string{},
	}
	if s == nil {
		return k
	}
	k.people = cloneStringMap(s.People)
	k.projects = cloneStringMap(s.Projects)
	for name, refs := range s.ByName {
		k.byName[name] = append([]string(nil), refs...)
	}
	k.topics = append([]string(nil), s.Topics...)
	k.weak = s.Weak
	k.k7 = s.K7
	k.k7group = s.K7Group
	k.contacts = append([]string(nil), s.Contacts...)
	return k
}

func droppedTriageRefs(decisions []triage.Decision) []string {
	var refs []string
	for _, d := range decisions {
		if d.Action == triage.Drop && d.Chat != "" {
			refs = append(refs, d.Chat)
		}
	}
	sort.Strings(refs)
	return refs
}

func droppedDecisionRefs(refs []string) []triage.Decision {
	out := make([]triage.Decision, 0, len(refs))
	for _, ref := range refs {
		out = append(out, triage.Decision{Chat: ref, Action: triage.Drop})
	}
	return out
}

func snapshotTriageCounts(counts map[string]int) map[string]int {
	out := map[string]int{}
	for k, v := range counts {
		if strings.HasPrefix(k, "triage_") || strings.HasPrefix(k, "recording_scanned:") ||
			strings.HasPrefix(k, "recording_admitted:") || k == "focus_first" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func snapshotRecordingResolutions(in []recordingDirtyResolution) []dailyRecordingResolutionSnapshot {
	if len(in) == 0 {
		return nil
	}
	out := make([]dailyRecordingResolutionSnapshot, len(in))
	for i, r := range in {
		out[i] = dailyRecordingResolutionSnapshot{ID: r.id, Reason: r.reason, Cursor: r.cursor, ClearDirty: r.clearDirty}
	}
	return out
}

func restoreRecordingResolutions(in []dailyRecordingResolutionSnapshot) []recordingDirtyResolution {
	if len(in) == 0 {
		return nil
	}
	out := make([]recordingDirtyResolution, len(in))
	for i, r := range in {
		out[i] = recordingDirtyResolution{id: r.ID, reason: r.Reason, cursor: r.Cursor, clearDirty: r.ClearDirty}
	}
	return out
}

// dailyResumeRecheck counts what the current deletion and privacy settings
// removed from a frozen admitted set. Counts never include refs, names or text.
type dailyResumeRecheck struct {
	ForgottenUnits int
	BlockedChats   int
	BlockedSenders int
	PrivateLines   int
	EmptyUnits     int
}

// recheckFrozenDailyAdmission applies the user's current deletion, block and
// privacy settings to every frozen unit before any of them can reach Stage 2.
// The caller holds the store lock. The returned decisions stay aligned with the
// returned units and preserve the original ordering.
func (c *Curator) recheckFrozenDailyAdmission(day string, units []Unit, decisions []triage.Decision, cfg triage.Config) ([]Unit, []triage.Decision, dailyResumeRecheck) {
	var rep dailyResumeRecheck
	// effectiveForgottenSourcesLocked takes forgetMu itself; reading the
	// in-memory epoch map directly here would race a concurrent forget batch.
	forgotten := c.effectiveForgottenSourcesLocked()
	keptUnits := make([]Unit, 0, len(units))
	keptDecisions := make([]triage.Decision, 0, len(decisions))
	var droppedRefs []string
	for i := range units {
		u := units[i]
		d := decisions[i]
		if frozenUnitForgotten(u.Ref, u.Meta.Source, forgotten) {
			rep.ForgottenUnits++
			droppedRefs = append(droppedRefs, u.Ref)
			continue
		}
		if triage.BlockedChat(cfg.BlockChats, u.Meta.ID, u.Meta.Name) {
			rep.BlockedChats++
			droppedRefs = append(droppedRefs, u.Ref)
			continue
		}
		lines := make([]norm.Line, 0, len(u.Lines))
		for _, l := range u.Lines {
			if triage.BlockedSender(l.Speaker, cfg.BlockSenders) {
				rep.BlockedSenders++
				continue
			}
			if triage.PrivateLine(l.Body, cfg.Private) {
				rep.PrivateLines++
				continue
			}
			lines = append(lines, l)
		}
		u.Lines = lines
		if len(lines) == 0 {
			rep.EmptyUnits++
			droppedRefs = append(droppedRefs, u.Ref)
			continue
		}
		if len(d.Shown) > 0 {
			shown := make(map[int]bool, len(d.Shown))
			for _, l := range lines {
				if d.Shown[l.N] {
					shown[l.N] = true
				}
			}
			if len(shown) == 0 {
				rep.EmptyUnits++
				droppedRefs = append(droppedRefs, u.Ref)
				continue
			}
			d.Shown = shown
		}
		pruneUnitLineMaps(&u)
		d.Tokens = frozenDecisionTokens(u.Lines, d.Shown)
		keptUnits = append(keptUnits, u)
		keptDecisions = append(keptDecisions, d)
	}
	if len(droppedRefs) > 0 && c != nil && c.St != nil && c.St.S != nil {
		// A unit removed by a current block or deletion must not remain on the
		// day's coverage list when this transaction commits.
		if c.St.S.Admitted == nil {
			c.St.S.Admitted = map[string][]string{}
		}
		c.St.S.Admitted[day] = slicesDeleteStrings(c.St.S.Admitted[day], droppedRefs)
	}
	return keptUnits, keptDecisions, rep
}

func frozenUnitForgotten(ref, source string, forgotten map[string]uint64) bool {
	if len(forgotten) == 0 || ref == "" {
		return false
	}
	_, id, _ := strings.Cut(ref, "/")
	for src := range forgotten {
		src = strings.TrimSpace(src)
		if src == "" {
			continue
		}
		if src == ref || src == id || strings.EqualFold(source, src) || strings.HasPrefix(id, src+"-") {
			return true
		}
	}
	return false
}

func pruneUnitLineMaps(u *Unit) {
	if u == nil {
		return
	}
	keep := make(map[int]bool, len(u.Lines))
	for _, l := range u.Lines {
		keep[l.N] = true
	}
	for n := range u.Who {
		if !keep[n] {
			delete(u.Who, n)
		}
	}
	for n := range u.WhoWhy {
		if !keep[n] {
			delete(u.WhoWhy, n)
		}
	}
	for n := range u.WhoAuthority {
		if !keep[n] {
			delete(u.WhoAuthority, n)
		}
	}
	for n := range u.WhoReportedBy {
		if !keep[n] {
			delete(u.WhoReportedBy, n)
		}
	}
}

func frozenDecisionTokens(lines []norm.Line, shown map[int]bool) int {
	if len(shown) == 0 {
		return 0
	}
	total := 0
	for _, l := range lines {
		if shown[l.N] {
			total += norm.Tokens(l.Speaker + ": " + l.Body)
			total += 4
		}
	}
	return total
}

func slicesDeleteStrings(in, dropped []string) []string {
	if len(in) == 0 || len(dropped) == 0 {
		return in
	}
	out := in[:0:0]
	for _, s := range in {
		if !containsString(dropped, s) {
			out = append(out, s)
		}
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func (c *Curator) logPostStageMemory(day, stage string) {
	if c == nil {
		return
	}
	s := memguardSample()
	c.logf("daily %s post-%s mem: vm_rss_mib=%d vm_hwm_mib=%d live_heap_mib=%d heap_inuse_mib=%d gomemlimit_mib=%d gogc=%d",
		day, stage, s.VmRSSBytes/miB, s.VmHWMBytes/miB, s.HeapAllocBytes/miB, s.HeapInuseBytes/miB, s.LimitBytes/miB, s.GOGC)
}

const miB = 1 << 20

// readerContainsAny reports whether any needle occurs in r. It keeps only the
// small overlap needed to match across read boundaries.
func readerContainsAny(r io.Reader, needles [][]byte, maxBytes int64) (bool, error) {
	maxNeedle := 0
	for _, n := range needles {
		if len(n) > maxNeedle {
			maxNeedle = len(n)
		}
	}
	if maxNeedle == 0 {
		return false, nil
	}
	carry := make([]byte, 0, maxNeedle-1)
	buf := make([]byte, 32*1024)
	var total int64
	for {
		n, err := r.Read(buf)
		if n > 0 {
			total += int64(n)
			if maxBytes > 0 && total > maxBytes {
				return false, fmt.Errorf("snapshot scan exceeds the byte limit")
			}
			chunk := make([]byte, 0, len(carry)+n)
			chunk = append(chunk, carry...)
			chunk = append(chunk, buf[:n]...)
			for _, needle := range needles {
				if len(needle) > 0 && bytes.Contains(chunk, needle) {
					return true, nil
				}
			}
			if keep := maxNeedle - 1; len(chunk) > keep {
				carry = append(carry[:0], chunk[len(chunk)-keep:]...)
			} else {
				carry = append(carry[:0], chunk...)
			}
		}
		if err == io.EOF {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
}
