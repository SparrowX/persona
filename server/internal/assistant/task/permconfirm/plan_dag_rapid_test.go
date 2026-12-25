package permconfirm_test

// Property tests for the plan dependency DAG helpers BlockDependents and
// RewriteSkippedIntraPlanDeps. Pure and deterministic: no clock, database,
// network or goroutines. The oracles below are computed from the invariants and
// never call either function under test.

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func planDAGClonePreviews(in []assistantwire.TaskPermissionPreview) []assistantwire.TaskPermissionPreview {
	if in == nil {
		return nil
	}
	out := make([]assistantwire.TaskPermissionPreview, len(in))
	for i, p := range in {
		out[i] = p
		out[i].AllowedModes = slices.Clone(p.AllowedModes)
	}
	return out
}

func planDAGReadyPreview(revision string) assistantwire.TaskPermissionPreview {
	return assistantwire.TaskPermissionPreview{
		Requested:    "bypass",
		Effective:    "bypass",
		Source:       "launcher",
		Revision:     revision,
		AllowedModes: []string{"default", "bypass"},
		Machine:      "box",
		Workspace:    "/code/app",
		Launcher:     "claude",
		Agent:        "claude",
		Host:         "herdr",
		RoleHandle:   "dev",
		RoleLabel:    "Developer",
	}
}

func planDAGBlockedPreview(revision, reason string, ownerConfirmable bool) assistantwire.TaskPermissionPreview {
	p := planDAGReadyPreview(revision)
	p.Reason = reason
	p.OwnerConfirmable = ownerConfirmable
	p.AllowedModes = []string{}
	return p
}

// --- BlockDependents ---------------------------------------------------------

type planDAGBlockCase struct {
	previews []assistantwire.TaskPermissionPreview
	afters   [][]string
	partOfs  []string
	reserved []string
	reuse    []string
}

// planDAGOracleBlockDependents computes the expected counts and previews from
// the reverse dependency graph. Active rows are rows with a revision or a
// reason. Initially blocked rows are active rows with a reason; only initially
// ready rows register their after/part_of references as reverse edges. A
// blocked row propagates through its reserved and reuse IDs unless it is
// unverified or owner-confirmable. Every dependent becomes blocked_dependency
// once, so cycles and duplicate references terminate and cannot double count.
func planDAGOracleBlockDependents(c planDAGBlockCase) (int, int, []assistantwire.TaskPermissionPreview) {
	n := len(c.previews)
	want := planDAGClonePreviews(c.previews)
	ready := make([]bool, n)
	blocked := make([]bool, n)
	propagates := make([]bool, n)
	var queue []int
	activeCount := 0
	for i := 0; i < n; i++ {
		p := c.previews[i]
		if p.Revision == "" && p.Reason == "" {
			continue
		}
		activeCount++
		// OwnerConfirmable(preview) is true only for an unverified row, so the
		// effective stop condition is the unverified reason or the flag itself.
		propagates[i] = p.Reason != "unverified" && !p.OwnerConfirmable
		if p.Reason != "" {
			blocked[i] = true
			queue = append(queue, i)
			continue
		}
		ready[i] = true
	}
	dependents := make(map[string][]int)
	for i := 0; i < n; i++ {
		if !ready[i] {
			continue
		}
		for _, id := range c.afters[i] {
			if trimmed := strings.TrimSpace(id); trimmed != "" {
				dependents[trimmed] = append(dependents[trimmed], i)
			}
		}
		if parent := strings.TrimSpace(c.partOfs[i]); parent != "" {
			dependents[parent] = append(dependents[parent], i)
		}
	}
	for len(queue) > 0 {
		idx := queue[0]
		queue = queue[1:]
		if !propagates[idx] {
			continue
		}
		for _, id := range []string{c.reserved[idx], c.reuse[idx]} {
			if id == "" {
				continue
			}
			for _, dep := range dependents[id] {
				if blocked[dep] {
					continue
				}
				blocked[dep] = true
				want[dep].Reason = "blocked_dependency"
				queue = append(queue, dep)
			}
		}
	}
	blockedCount := 0
	for i := 0; i < n; i++ {
		if blocked[i] {
			blockedCount++
		}
	}
	return activeCount - blockedCount, blockedCount, want
}

func planDAGRunBlockDependents(c planDAGBlockCase) (int, int, []assistantwire.TaskPermissionPreview) {
	previews := planDAGClonePreviews(c.previews)
	ready, blocked := permconfirm.BlockDependents(previews, c.afters, c.partOfs, c.reserved, c.reuse)
	return ready, blocked, previews
}

func planDAGSetBlockRow(c *planDAGBlockCase, i int, p assistantwire.TaskPermissionPreview, reserved, reuse string, after []string, partOf string) {
	c.previews[i] = p
	c.reserved[i] = reserved
	c.reuse[i] = reuse
	c.afters[i] = after
	c.partOfs[i] = partOf
}

// planDAGApplyBlockPattern overlays fixed shapes on the random fixture: a
// diamond, a multi-hop cascade, an unverified stopper, an owner-confirmable
// stopper, duplicate and external references, a self-loop, a part_of edge, an
// inactive row, a reuse-only blocked row, a cascaded confirmable stopper, a
// reason-only blocked seed and a cycle.
func planDAGApplyBlockPattern(c *planDAGBlockCase) {
	n := len(c.previews)
	if n >= 4 {
		planDAGSetBlockRow(c, 0, planDAGBlockedPreview("rev_0", "unsupported", false), "todo_0", "", nil, "")
		planDAGSetBlockRow(c, 1, planDAGReadyPreview("rev_1"), "todo_1", "", []string{"todo_0"}, "")
		planDAGSetBlockRow(c, 2, planDAGReadyPreview("rev_2"), "todo_2", "", []string{" todo_0 "}, "todo_0")
		planDAGSetBlockRow(c, 3, planDAGReadyPreview("rev_3"), "todo_3", "", []string{"todo_1", "todo_2"}, "")
	}
	if n >= 6 {
		unverified := planDAGBlockedPreview("rev_4", "unverified", false)
		unverified.UnverifiedCause = assistantwire.PlanUnverifiedCauseComputerOffline
		planDAGSetBlockRow(c, 4, unverified, "todo_4", "", nil, "")
		planDAGSetBlockRow(c, 5, planDAGReadyPreview("rev_5"), "todo_5", "", []string{"todo_4"}, "")
	}
	if n >= 8 {
		planDAGSetBlockRow(c, 6, planDAGBlockedPreview("rev_6", "unsupported", true), "todo_6", "", nil, "")
		planDAGSetBlockRow(c, 7, planDAGReadyPreview("rev_7"), "todo_7", "", []string{"todo_6"}, "")
	}
	if n >= 10 {
		planDAGSetBlockRow(c, 8, planDAGReadyPreview("rev_8"), "todo_8", "", []string{"todo_0", "todo_0", " todo_0 ", "todo_ext_a", "todo_8"}, "")
		planDAGSetBlockRow(c, 9, planDAGReadyPreview("rev_9"), "todo_9", "", []string{"todo_8", "todo_ext_b"}, "")
	}
	if n >= 12 {
		planDAGSetBlockRow(c, 10, planDAGReadyPreview("rev_10"), "todo_10", "", []string{"todo_ext_a"}, "todo_1")
		inactive := assistantwire.TaskPermissionPreview{AllowedModes: []string{}}
		planDAGSetBlockRow(c, 11, inactive, "todo_11", "", []string{"todo_0"}, "todo_0")
	}
	if n >= 14 {
		planDAGSetBlockRow(c, 12, planDAGReadyPreview("rev_12"), "todo_12", "", []string{"todo_11"}, "")
		planDAGSetBlockRow(c, 13, planDAGBlockedPreview("rev_13", "readonly", false), "", "todo_reuse_13", nil, "")
	}
	if n >= 16 {
		planDAGSetBlockRow(c, 14, planDAGReadyPreview("rev_14"), "todo_14", "", []string{"todo_reuse_13"}, "")
		cascadedConfirmable := planDAGReadyPreview("rev_15")
		cascadedConfirmable.OwnerConfirmable = true
		planDAGSetBlockRow(c, 15, cascadedConfirmable, "todo_15", "", []string{"todo_0"}, "")
	}
	if n >= 18 {
		planDAGSetBlockRow(c, 16, planDAGReadyPreview("rev_16"), "todo_16", "", []string{"todo_15"}, "")
		planDAGSetBlockRow(c, 17, planDAGBlockedPreview("", "unsupported", false), "todo_17", "", nil, "")
	}
	if n >= 20 {
		planDAGSetBlockRow(c, 18, planDAGReadyPreview("rev_18"), "todo_18", "", []string{"todo_17"}, "")
	}
	if n >= 21 {
		planDAGSetBlockRow(c, 19, planDAGReadyPreview("rev_19"), "todo_19", "", []string{"todo_0", "todo_20"}, "")
		planDAGSetBlockRow(c, 20, planDAGReadyPreview("rev_20"), "todo_20", "", []string{"todo_19"}, "")
	}
}

func planDAGDrawBlockPreview(rt *rapid.T, tag string) assistantwire.TaskPermissionPreview {
	kind := rapid.SampledFrom([]string{
		"ready", "ready", "ready",
		"ready_confirmable",
		"hard_blocked", "hard_blocked", "hard_blocked",
		"unverified",
		"inactive",
		"inactive_blocked",
		"blocked_confirmable",
	}).Draw(rt, tag+"_kind")
	p := assistantwire.TaskPermissionPreview{
		Requested:       rapid.SampledFrom([]string{"", "default", "bypass"}).Draw(rt, tag+"_requested"),
		Effective:       rapid.SampledFrom([]string{"", "default", "bypass"}).Draw(rt, tag+"_effective"),
		Source:          rapid.SampledFrom([]string{"", "launcher", "explicit"}).Draw(rt, tag+"_source"),
		Machine:         rapid.SampledFrom([]string{"", "box", "mac"}).Draw(rt, tag+"_machine"),
		Workspace:       rapid.SampledFrom([]string{"", "/code/app", "/Users/me"}).Draw(rt, tag+"_workspace"),
		Launcher:        rapid.SampledFrom([]string{"", "claude"}).Draw(rt, tag+"_launcher"),
		Agent:           rapid.SampledFrom([]string{"", "claude"}).Draw(rt, tag+"_agent"),
		Host:            rapid.SampledFrom([]string{"", "herdr"}).Draw(rt, tag+"_host"),
		RoleHandle:      rapid.SampledFrom([]string{"", "dev"}).Draw(rt, tag+"_role"),
		RoleLabel:       rapid.SampledFrom([]string{"", "Developer"}).Draw(rt, tag+"_label"),
		Model:           rapid.SampledFrom([]string{"", "opus"}).Draw(rt, tag+"_model"),
		AllowedModes:    rapid.SliceOfN(rapid.SampledFrom([]string{"default", "bypass"}), 0, 2).Draw(rt, tag+"_modes"),
		UnverifiedCause: rapid.SampledFrom([]assistantwire.PlanUnverifiedCause{"", assistantwire.PlanUnverifiedCauseAgentUnknown, assistantwire.PlanUnverifiedCauseComputerOffline}).Draw(rt, tag+"_cause"),
	}
	revision := "rev_" + tag
	switch kind {
	case "ready":
		p.Revision, p.Reason, p.OwnerConfirmable = revision, "", false
	case "ready_confirmable":
		p.Revision, p.Reason, p.OwnerConfirmable = revision, "", true
	case "hard_blocked":
		p.Revision = revision
		p.Reason = rapid.SampledFrom([]string{"unsupported", "readonly", "scope_changed", "blocked_dependency"}).Draw(rt, tag+"_reason")
		p.OwnerConfirmable = false
		if rapid.IntRange(0, 9).Draw(rt, tag+"_no_revision") == 0 {
			p.Revision = ""
		}
	case "unverified":
		p.Revision, p.Reason = revision, "unverified"
		p.OwnerConfirmable = rapid.Bool().Draw(rt, tag+"_flag")
		if rapid.IntRange(0, 9).Draw(rt, tag+"_no_revision") == 0 {
			p.Revision = ""
		}
	case "inactive":
		p.Revision, p.Reason, p.OwnerConfirmable = "", "", false
	case "inactive_blocked":
		p.Revision = ""
		p.Reason = rapid.SampledFrom([]string{"unsupported", "unverified", "readonly"}).Draw(rt, tag+"_reason")
		p.OwnerConfirmable = rapid.Bool().Draw(rt, tag+"_flag")
	case "blocked_confirmable":
		p.Revision = revision
		p.Reason = rapid.SampledFrom([]string{"unsupported", "readonly", "blocked_dependency"}).Draw(rt, tag+"_reason")
		p.OwnerConfirmable = true
	}
	return p
}

func planDAGDrawBlockDepID(rt *rapid.T, tag string, i, n int, c *planDAGBlockCase, previous []string) string {
	switch rapid.IntRange(0, 9).Draw(rt, tag+"_kind") {
	case 0, 1, 2, 3:
		if n > 0 {
			j := rapid.IntRange(0, n-1).Draw(rt, tag+"_node")
			id := c.reserved[j]
			if id == "" {
				id = c.reuse[j]
			}
			if id != "" {
				if rapid.Bool().Draw(rt, tag+"_space") {
					return " " + id + " "
				}
				return id
			}
		}
		return "todo_ext_a"
	case 4:
		return rapid.SampledFrom([]string{"todo_ext_a", "todo_ext_b", "todo_external"}).Draw(rt, tag+"_ext")
	case 5:
		id := c.reserved[i]
		if id == "" {
			id = c.reuse[i]
		}
		if id != "" {
			return id
		}
		return "todo_ext_b"
	case 6:
		if len(previous) > 0 {
			return previous[rapid.IntRange(0, len(previous)-1).Draw(rt, tag+"_previous")]
		}
		return "todo_ext_a"
	case 7:
		return rapid.SampledFrom([]string{"", "   "}).Draw(rt, tag+"_blank")
	case 8:
		if n > 0 {
			j := rapid.IntRange(0, n-1).Draw(rt, tag+"_node")
			if c.reuse[j] != "" {
				return c.reuse[j]
			}
		}
		return "todo_ext_a"
	default:
		if n > 0 {
			j := rapid.IntRange(0, n-1).Draw(rt, tag+"_node")
			if c.reserved[j] != "" {
				return " " + c.reserved[j] + " "
			}
		}
		return "todo_ext_b"
	}
}

func planDAGDrawBlockCase(rt *rapid.T) planDAGBlockCase {
	size := rapid.SampledFrom([]string{
		"empty", "empty",
		"tiny", "tiny",
		"small", "small", "small",
		"medium", "medium", "medium", "medium",
		"midlarge", "midlarge", "midlarge",
		"large", "large", "large", "large", "large", "large", "large",
	}).Draw(rt, "size")
	var n int
	switch size {
	case "empty":
		n = 0
	case "tiny":
		n = rapid.IntRange(1, 3).Draw(rt, "n")
	case "small":
		n = rapid.IntRange(4, 8).Draw(rt, "n")
	case "medium":
		n = rapid.IntRange(9, 15).Draw(rt, "n")
	case "midlarge":
		n = rapid.IntRange(16, 20).Draw(rt, "n")
	default:
		n = rapid.IntRange(21, 26).Draw(rt, "n")
	}
	if n == 0 {
		return planDAGBlockCase{}
	}
	c := planDAGBlockCase{
		previews: make([]assistantwire.TaskPermissionPreview, n),
		afters:   make([][]string, n),
		partOfs:  make([]string, n),
		reserved: make([]string, n),
		reuse:    make([]string, n),
	}
	for i := 0; i < n; i++ {
		if rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("reserved_present_%d", i)) < 8 {
			c.reserved[i] = fmt.Sprintf("todo_%d", i)
		}
		switch rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("reuse_kind_%d", i)) {
		case 0, 1:
			c.reuse[i] = fmt.Sprintf("todo_reuse_%d", i)
		case 2:
			if c.reserved[i] != "" {
				c.reuse[i] = c.reserved[i]
			} else {
				c.reuse[i] = fmt.Sprintf("todo_reuse_%d", i)
			}
		default:
			c.reuse[i] = ""
		}
	}
	for i := 0; i < n; i++ {
		c.previews[i] = planDAGDrawBlockPreview(rt, fmt.Sprintf("p%d", i))
	}
	for i := 0; i < n; i++ {
		count := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("after_count_%d", i))
		deps := make([]string, 0, count)
		for j := 0; j < count; j++ {
			deps = append(deps, planDAGDrawBlockDepID(rt, fmt.Sprintf("dep_%d_%d", i, j), i, n, &c, deps))
		}
		c.afters[i] = deps
		if rapid.Bool().Draw(rt, fmt.Sprintf("has_partof_%d", i)) {
			c.partOfs[i] = planDAGDrawBlockDepID(rt, fmt.Sprintf("partof_%d", i), i, n, &c, nil)
		}
	}
	planDAGApplyBlockPattern(&c)
	return c
}

func planDAGDependsOn(c planDAGBlockCase, i int, id string) bool {
	if id == "" {
		return false
	}
	for _, raw := range c.afters[i] {
		if strings.TrimSpace(raw) == id {
			return true
		}
	}
	return strings.TrimSpace(c.partOfs[i]) == id
}

func planDAGRecordBlockHits(hits map[string]int, c planDAGBlockCase, want []assistantwire.TaskPermissionPreview) {
	n := len(c.previews)
	if n == 0 {
		hits["empty"]++
		return
	}
	active := make([]bool, n)
	initialReady := make([]bool, n)
	initialBlocked := make([]bool, n)
	finalBlocked := make([]bool, n)
	for i := 0; i < n; i++ {
		p := c.previews[i]
		if p.Revision != "" || p.Reason != "" {
			active[i] = true
			if p.Reason == "" {
				initialReady[i] = true
			} else {
				initialBlocked[i] = true
			}
		}
		if want[i].Reason != "" {
			finalBlocked[i] = true
		}
	}
	hasBlocked := false
	for i := 0; i < n; i++ {
		if finalBlocked[i] {
			hasBlocked = true
			break
		}
	}
	for i := 0; i < n; i++ {
		if !active[i] {
			hits["inactive"]++
			break
		}
	}
	for i := 0; i < n; i++ {
		if initialReady[i] && finalBlocked[i] {
			hits["cascade"]++
			break
		}
	}
	if hasBlocked {
		for i := 0; i < n; i++ {
			if initialReady[i] && !finalBlocked[i] {
				hits["unrelated_ready"]++
				break
			}
		}
	}
	for u := 0; u < n; u++ {
		if !initialBlocked[u] || c.previews[u].Reason != "unverified" {
			continue
		}
		for v := 0; v < n; v++ {
			if initialReady[v] && !finalBlocked[v] && (planDAGDependsOn(c, v, c.reserved[u]) || planDAGDependsOn(c, v, c.reuse[u])) {
				hits["unverified_stop"]++
			}
		}
	}
	for u := 0; u < n; u++ {
		if !finalBlocked[u] || !c.previews[u].OwnerConfirmable {
			continue
		}
		for v := 0; v < n; v++ {
			if initialReady[v] && !finalBlocked[v] && (planDAGDependsOn(c, v, c.reserved[u]) || planDAGDependsOn(c, v, c.reuse[u])) {
				hits["confirmable_stop"]++
			}
		}
	}
	for i := 0; i < n; i++ {
		seen := map[string]bool{}
		for _, raw := range c.afters[i] {
			id := strings.TrimSpace(raw)
			if id == "" {
				continue
			}
			if seen[id] {
				hits["duplicate"]++
				break
			}
			seen[id] = true
		}
	}
	for i := 0; i < n; i++ {
		if planDAGDependsOn(c, i, c.reserved[i]) || planDAGDependsOn(c, i, c.reuse[i]) {
			hits["self_loop"]++
		}
	}
	known := map[string]bool{}
	for i := 0; i < n; i++ {
		if c.reserved[i] != "" {
			known[c.reserved[i]] = true
		}
		if c.reuse[i] != "" {
			known[c.reuse[i]] = true
		}
	}
	for i := 0; i < n; i++ {
		refs := append(slices.Clone(c.afters[i]), c.partOfs[i])
		for _, raw := range refs {
			id := strings.TrimSpace(raw)
			if id != "" && !known[id] {
				hits["external"]++
				break
			}
		}
	}
	for u := 0; u < n; u++ {
		if !finalBlocked[u] || c.reuse[u] == "" {
			continue
		}
		for v := 0; v < n; v++ {
			if initialReady[v] && finalBlocked[v] && planDAGDependsOn(c, v, c.reuse[u]) {
				hits["reuse_cascade"]++
			}
		}
	}
	for v := 0; v < n; v++ {
		if !initialReady[v] || !finalBlocked[v] {
			continue
		}
		parent := strings.TrimSpace(c.partOfs[v])
		if parent == "" {
			continue
		}
		for u := 0; u < n; u++ {
			if finalBlocked[u] && (c.reserved[u] == parent || c.reuse[u] == parent) {
				hits["part_of_cascade"]++
			}
		}
	}
	adj := make([][]int, n)
	for i := 0; i < n; i++ {
		if !initialReady[i] {
			continue
		}
		refs := append(slices.Clone(c.afters[i]), c.partOfs[i])
		for _, raw := range refs {
			id := strings.TrimSpace(raw)
			if id == "" {
				continue
			}
			for j := 0; j < n; j++ {
				if !initialReady[j] {
					continue
				}
				if (c.reserved[j] != "" && c.reserved[j] == id) || (c.reuse[j] != "" && c.reuse[j] == id) {
					adj[i] = append(adj[i], j)
				}
			}
		}
	}
	color := make([]int, n)
	var visit func(int) bool
	visit = func(u int) bool {
		color[u] = 1
		for _, v := range adj[u] {
			if color[v] == 1 {
				return true
			}
			if color[v] == 0 && visit(v) {
				return true
			}
		}
		color[u] = 2
		return false
	}
	for i := 0; i < n; i++ {
		if initialReady[i] && color[i] == 0 && visit(i) {
			hits["cycle"]++
			break
		}
	}
	for v := 0; v < n; v++ {
		if !initialReady[v] || !finalBlocked[v] {
			continue
		}
		matched := map[int]bool{}
		refs := append(slices.Clone(c.afters[v]), c.partOfs[v])
		for _, raw := range refs {
			id := strings.TrimSpace(raw)
			if id == "" {
				continue
			}
			for u := 0; u < n; u++ {
				if !finalBlocked[u] || u == v {
					continue
				}
				if (c.reserved[u] != "" && c.reserved[u] == id) || (c.reuse[u] != "" && c.reuse[u] == id) {
					matched[u] = true
				}
			}
		}
		if len(matched) >= 2 {
			hits["diamond"]++
			break
		}
	}
}

var planDAGRequiredBlockHits = []string{
	"empty",
	"cascade",
	"unverified_stop",
	"confirmable_stop",
	"duplicate",
	"self_loop",
	"cycle",
	"diamond",
	"external",
	"reuse_cascade",
	"part_of_cascade",
	"inactive",
	"unrelated_ready",
}

func TestPlanDAGBlockDependentsTable(t *testing.T) {
	hard := planDAGBlockedPreview("rev_0", "unsupported", false)
	readonly := planDAGBlockedPreview("rev_1", "readonly", false)
	unverified := planDAGBlockedPreview("rev_0", "unverified", false)
	unverified.UnverifiedCause = assistantwire.PlanUnverifiedCauseComputerOffline
	confirmable := planDAGBlockedPreview("rev_0", "unsupported", true)
	cascadedConfirmable := planDAGReadyPreview("rev_1")
	cascadedConfirmable.OwnerConfirmable = true
	inactive := assistantwire.TaskPermissionPreview{AllowedModes: []string{}}
	reasonOnly := assistantwire.TaskPermissionPreview{Reason: "readonly", AllowedModes: []string{}}

	cases := []struct {
		name        string
		fixture     planDAGBlockCase
		wantReady   int
		wantBlocked int
		wantReasons []string
	}{
		{
			name:        "empty plan",
			fixture:     planDAGBlockCase{},
			wantReady:   0,
			wantBlocked: 0,
			wantReasons: nil,
		},
		{
			name: "single ready row",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{planDAGReadyPreview("rev_0")},
				afters:   [][]string{{}},
				partOfs:  []string{""},
				reserved: []string{"todo_0"},
				reuse:    []string{""},
			},
			wantReady:   1,
			wantBlocked: 0,
			wantReasons: []string{""},
		},
		{
			name: "single hard blocked row",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{hard},
				afters:   [][]string{{}},
				partOfs:  []string{""},
				reserved: []string{"todo_0"},
				reuse:    []string{""},
			},
			wantReady:   0,
			wantBlocked: 1,
			wantReasons: []string{"unsupported"},
		},
		{
			name: "diamond cascade",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					hard,
					planDAGReadyPreview("rev_1"),
					planDAGReadyPreview("rev_2"),
					planDAGReadyPreview("rev_3"),
				},
				afters:   [][]string{{}, {"todo_0"}, {" todo_0 "}, {"todo_1", "todo_2"}},
				partOfs:  []string{"", "", "", ""},
				reserved: []string{"todo_0", "todo_1", "todo_2", "todo_3"},
				reuse:    []string{"", "", "", ""},
			},
			wantReady:   0,
			wantBlocked: 4,
			wantReasons: []string{"unsupported", "blocked_dependency", "blocked_dependency", "blocked_dependency"},
		},
		{
			name: "multi-hop chain cascade",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					hard,
					planDAGReadyPreview("rev_1"),
					planDAGReadyPreview("rev_2"),
					planDAGReadyPreview("rev_3"),
				},
				afters:   [][]string{{}, {"todo_0"}, {"todo_1"}, {"todo_2"}},
				partOfs:  []string{"", "", "", ""},
				reserved: []string{"todo_0", "todo_1", "todo_2", "todo_3"},
				reuse:    []string{"", "", "", ""},
			},
			wantReady:   0,
			wantBlocked: 4,
			wantReasons: []string{"unsupported", "blocked_dependency", "blocked_dependency", "blocked_dependency"},
		},
		{
			name: "cycle and self-loop terminate",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					hard,
					planDAGReadyPreview("rev_1"),
					planDAGReadyPreview("rev_2"),
					planDAGReadyPreview("rev_3"),
					planDAGReadyPreview("rev_4"),
				},
				afters:   [][]string{{}, {"todo_0", "todo_2"}, {"todo_1"}, {"todo_0", "todo_3"}, {"todo_4"}},
				partOfs:  []string{"", "", "", "", ""},
				reserved: []string{"todo_0", "todo_1", "todo_2", "todo_3", "todo_4"},
				reuse:    []string{"", "", "", "", ""},
			},
			wantReady:   1,
			wantBlocked: 4,
			wantReasons: []string{"unsupported", "blocked_dependency", "blocked_dependency", "blocked_dependency", ""},
		},
		{
			name: "duplicate dependency IDs count once",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					hard,
					planDAGReadyPreview("rev_1"),
					planDAGReadyPreview("rev_2"),
				},
				afters:   [][]string{{}, {"todo_0", " todo_0 ", "todo_0"}, {"todo_1", "todo_0"}},
				partOfs:  []string{"", "", ""},
				reserved: []string{"todo_0", "todo_1", "todo_2"},
				reuse:    []string{"", "", ""},
			},
			wantReady:   0,
			wantBlocked: 3,
			wantReasons: []string{"unsupported", "blocked_dependency", "blocked_dependency"},
		},
		{
			name: "external and non-plan dependencies do not block",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					hard,
					planDAGReadyPreview("rev_1"),
					planDAGReadyPreview("rev_2"),
				},
				afters:   [][]string{{}, {"todo_ext_a"}, {"todo_ext_b", "todo_0"}},
				partOfs:  []string{"", "todo_ext_part", ""},
				reserved: []string{"todo_0", "todo_1", "todo_2"},
				reuse:    []string{"", "", ""},
			},
			wantReady:   1,
			wantBlocked: 2,
			wantReasons: []string{"unsupported", "", "blocked_dependency"},
		},
		{
			name: "unverified upstream stops cascade",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					unverified,
					planDAGReadyPreview("rev_1"),
					planDAGReadyPreview("rev_2"),
				},
				afters:   [][]string{{}, {"todo_0"}, {"todo_1"}},
				partOfs:  []string{"", "", ""},
				reserved: []string{"todo_0", "todo_1", "todo_2"},
				reuse:    []string{"", "", ""},
			},
			wantReady:   2,
			wantBlocked: 1,
			wantReasons: []string{"unverified", "", ""},
		},
		{
			name: "owner-confirmable flag stops cascade",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					confirmable,
					planDAGReadyPreview("rev_1"),
					planDAGReadyPreview("rev_2"),
				},
				afters:   [][]string{{}, {"todo_0"}, {"todo_1"}},
				partOfs:  []string{"", "", ""},
				reserved: []string{"todo_0", "todo_1", "todo_2"},
				reuse:    []string{"", "", ""},
			},
			wantReady:   2,
			wantBlocked: 1,
			wantReasons: []string{"unsupported", "", ""},
		},
		{
			name: "cascaded owner-confirmable row stops downstream",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					hard,
					cascadedConfirmable,
					planDAGReadyPreview("rev_2"),
					planDAGReadyPreview("rev_3"),
				},
				afters:   [][]string{{}, {"todo_0"}, {"todo_1"}, {"todo_2"}},
				partOfs:  []string{"", "", "", ""},
				reserved: []string{"todo_0", "todo_1", "todo_2", "todo_3"},
				reuse:    []string{"", "", "", ""},
			},
			wantReady:   2,
			wantBlocked: 2,
			wantReasons: []string{"unsupported", "blocked_dependency", "", ""},
		},
		{
			name: "reuse ID cascades and aliases reserved ID",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					hard,
					planDAGReadyPreview("rev_1"),
					planDAGReadyPreview("rev_2"),
				},
				afters:   [][]string{{}, {"todo_reuse_0"}, {"todo_1_alias"}},
				partOfs:  []string{"", "", ""},
				reserved: []string{"", "todo_1", "todo_2"},
				reuse:    []string{"todo_reuse_0", "todo_1_alias", ""},
			},
			wantReady:   0,
			wantBlocked: 3,
			wantReasons: []string{"unsupported", "blocked_dependency", "blocked_dependency"},
		},
		{
			name: "inactive and placeholder rows stay untouched",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					hard,
					inactive,
					planDAGReadyPreview("rev_2"),
					planDAGReadyPreview("rev_3"),
				},
				afters:   [][]string{{}, {"todo_0"}, {"todo_1"}, {"todo_0"}},
				partOfs:  []string{"", "todo_0", "", ""},
				reserved: []string{"todo_0", "todo_1", "todo_2", "todo_3"},
				reuse:    []string{"", "", "", ""},
			},
			wantReady:   1,
			wantBlocked: 2,
			wantReasons: []string{"unsupported", "", "", "blocked_dependency"},
		},
		{
			name: "reason-only blocked row counts and cascades",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					reasonOnly,
					planDAGReadyPreview("rev_1"),
					inactive,
				},
				afters:   [][]string{{}, {"todo_0"}, {}},
				partOfs:  []string{"", "", ""},
				reserved: []string{"todo_0", "todo_1", "todo_2"},
				reuse:    []string{"", "", ""},
			},
			wantReady:   0,
			wantBlocked: 2,
			wantReasons: []string{"readonly", "blocked_dependency", ""},
		},
		{
			name: "already blocked dependent keeps its own reason",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					hard,
					readonly,
					planDAGReadyPreview("rev_2"),
				},
				afters:   [][]string{{}, {"todo_0"}, {"todo_0"}},
				partOfs:  []string{"", "", ""},
				reserved: []string{"todo_0", "todo_1", "todo_2"},
				reuse:    []string{"", "", ""},
			},
			wantReady:   0,
			wantBlocked: 3,
			wantReasons: []string{"unsupported", "readonly", "blocked_dependency"},
		},
		{
			name: "part_of edges cascade",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					hard,
					planDAGReadyPreview("rev_1"),
					planDAGReadyPreview("rev_2"),
				},
				afters:   [][]string{{}, {}, {}},
				partOfs:  []string{"", "todo_0", "todo_1"},
				reserved: []string{"todo_0", "todo_1", "todo_2"},
				reuse:    []string{"", "", ""},
			},
			wantReady:   0,
			wantBlocked: 3,
			wantReasons: []string{"unsupported", "blocked_dependency", "blocked_dependency"},
		},
		{
			name: "empty reserved and reuse IDs do not propagate",
			fixture: planDAGBlockCase{
				previews: []assistantwire.TaskPermissionPreview{
					hard,
					planDAGReadyPreview("rev_1"),
					planDAGReadyPreview("rev_2"),
				},
				afters:   [][]string{{}, {""}, {"todo_ext"}},
				partOfs:  []string{"", "", ""},
				reserved: []string{"", "todo_1", "todo_2"},
				reuse:    []string{"", "", ""},
			},
			wantReady:   2,
			wantBlocked: 1,
			wantReasons: []string{"unsupported", "", ""},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantPreviews := planDAGClonePreviews(tc.fixture.previews)
			for i := range wantPreviews {
				wantPreviews[i].Reason = tc.wantReasons[i]
			}
			gotReady, gotBlocked, gotPreviews := planDAGRunBlockDependents(tc.fixture)
			if gotReady != tc.wantReady || gotBlocked != tc.wantBlocked {
				t.Fatalf("BlockDependents ready=%d blocked=%d, want ready=%d blocked=%d", gotReady, gotBlocked, tc.wantReady, tc.wantBlocked)
			}
			if !reflect.DeepEqual(gotPreviews, wantPreviews) {
				t.Fatalf("BlockDependents previews = %+v, want %+v", gotPreviews, wantPreviews)
			}
			oracleReady, oracleBlocked, oraclePreviews := planDAGOracleBlockDependents(tc.fixture)
			if oracleReady != tc.wantReady || oracleBlocked != tc.wantBlocked || !reflect.DeepEqual(oraclePreviews, wantPreviews) {
				t.Fatalf("oracle ready=%d blocked=%d previews=%+v, want ready=%d blocked=%d previews=%+v",
					oracleReady, oracleBlocked, oraclePreviews, tc.wantReady, tc.wantBlocked, wantPreviews)
			}
			second := tc.fixture
			second.previews = gotPreviews
			againReady, againBlocked, againPreviews := planDAGRunBlockDependents(second)
			if againReady != gotReady || againBlocked != gotBlocked || !reflect.DeepEqual(againPreviews, gotPreviews) {
				t.Fatalf("BlockDependents is not idempotent: ready=%d blocked=%d previews=%+v, want ready=%d blocked=%d previews=%+v",
					againReady, againBlocked, againPreviews, gotReady, gotBlocked, gotPreviews)
			}
		})
	}
}

func TestRapidPlanDAGBlockDependents(t *testing.T) {
	hits := map[string]int{}
	cases := 0
	rapid.Check(t, func(rt *rapid.T) {
		c := planDAGDrawBlockCase(rt)
		cases++
		wantReady, wantBlocked, wantPreviews := planDAGOracleBlockDependents(c)
		gotReady, gotBlocked, gotPreviews := planDAGRunBlockDependents(c)
		if gotReady != wantReady || gotBlocked != wantBlocked {
			rt.Fatalf("BlockDependents ready=%d blocked=%d, want ready=%d blocked=%d; fixture=%+v",
				gotReady, gotBlocked, wantReady, wantBlocked, c)
		}
		if !reflect.DeepEqual(gotPreviews, wantPreviews) {
			rt.Fatalf("BlockDependents previews mismatch; fixture=%+v\ngot=%+v\nwant=%+v", c, gotPreviews, wantPreviews)
		}
		if gotBlocked < 0 || gotReady < 0 || gotReady+gotBlocked > len(c.previews) {
			rt.Fatalf("BlockDependents counts out of bounds: ready=%d blocked=%d n=%d", gotReady, gotBlocked, len(c.previews))
		}
		second := c
		second.previews = gotPreviews
		againReady, againBlocked, againPreviews := planDAGRunBlockDependents(second)
		if againReady != gotReady || againBlocked != gotBlocked || !reflect.DeepEqual(againPreviews, gotPreviews) {
			rt.Fatalf("BlockDependents is not idempotent: ready=%d blocked=%d previews=%+v, want ready=%d blocked=%d previews=%+v",
				againReady, againBlocked, againPreviews, gotReady, gotBlocked, gotPreviews)
		}
		fixedReady, fixedBlocked, fixedPreviews := planDAGOracleBlockDependents(second)
		if fixedReady != gotReady || fixedBlocked != gotBlocked || !reflect.DeepEqual(fixedPreviews, gotPreviews) {
			rt.Fatalf("oracle fixed point mismatch: ready=%d blocked=%d previews=%+v, want ready=%d blocked=%d previews=%+v",
				fixedReady, fixedBlocked, fixedPreviews, gotReady, gotBlocked, gotPreviews)
		}
		planDAGRecordBlockHits(hits, c, wantPreviews)
	})
	if cases == 0 {
		t.Fatal("rapid ran no BlockDependents examples")
	}
	for _, key := range planDAGRequiredBlockHits {
		if hits[key] == 0 {
			t.Fatalf("rapid generator missed required BlockDependents branch %q (hits=%v)", key, hits)
		}
	}
}

// --- RewriteSkippedIntraPlanDeps --------------------------------------------

type planDAGRewriteTask struct {
	label         string
	skipped       bool
	reservedID    string
	coveredTodoID string
	partOf        string
	after         []string
}

func planDAGRewriteTaskOf(label string, skipped bool, reserved, covered, partOf string, after ...string) planDAGRewriteTask {
	return planDAGRewriteTask{
		label:         label,
		skipped:       skipped,
		reservedID:    reserved,
		coveredTodoID: covered,
		partOf:        partOf,
		after:         after,
	}
}

func planDAGCloneRewriteTasks(in []planDAGRewriteTask) []planDAGRewriteTask {
	if in == nil {
		return nil
	}
	out := make([]planDAGRewriteTask, len(in))
	for i, task := range in {
		out[i] = task
		out[i].after = slices.Clone(task.after)
	}
	return out
}

// planDAGResolveRewriteDependency resolves one reference through the skipped
// node replacement relation. A reference to a skipped task's reserved ID is
// rebound to the covered todo ID or dropped when the skipped task is uncovered.
// The covered todo ID is the direct remaining dependency by contract (the todo
// that covers the skipped task), so the relation resolves to it and stops even
// when that ID also names another skipped task's reserved ID. Multi-hop skip
// chains and replacement cycles therefore terminate at the covered dependency.
func planDAGResolveRewriteDependency(raw string, replacements map[string]string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if rep, ok := replacements[trimmed]; ok {
		if rep == "" {
			return "", false
		}
		return rep, true
	}
	return trimmed, true
}

// planDAGOracleRewrite computes the expected rewritten tasks and setter call
// counts independently. Skipped tasks are never visited. When there are no
// skipped tasks with a reserved ID, the function returns before normalizing any
// non-skipped dependency list.
func planDAGOracleRewrite(tasks []planDAGRewriteTask) ([]planDAGRewriteTask, []int, []int) {
	n := len(tasks)
	want := planDAGCloneRewriteTasks(tasks)
	partOfCalls := make([]int, n)
	afterCalls := make([]int, n)
	if n == 0 {
		return want, partOfCalls, afterCalls
	}
	replacements := make(map[string]string)
	for i := 0; i < n; i++ {
		if !tasks[i].skipped {
			continue
		}
		res := strings.TrimSpace(tasks[i].reservedID)
		if res == "" {
			continue
		}
		replacements[res] = tasks[i].coveredTodoID
	}
	if len(replacements) == 0 {
		return want, partOfCalls, afterCalls
	}
	for i := 0; i < n; i++ {
		if tasks[i].skipped {
			continue
		}
		if parent := strings.TrimSpace(tasks[i].partOf); parent != "" {
			if rep, ok := replacements[parent]; ok {
				want[i].partOf = rep
				partOfCalls[i]++
			}
		}
		if len(tasks[i].after) == 0 {
			continue
		}
		next := make([]string, 0, len(tasks[i].after))
		seen := make(map[string]bool, len(tasks[i].after))
		for _, raw := range tasks[i].after {
			resolved, ok := planDAGResolveRewriteDependency(raw, replacements)
			if !ok || seen[resolved] {
				continue
			}
			seen[resolved] = true
			next = append(next, resolved)
		}
		want[i].after = next
		afterCalls[i]++
	}
	return want, partOfCalls, afterCalls
}

func planDAGRunRewrite(tasks []planDAGRewriteTask) ([]planDAGRewriteTask, []int, []int, bool) {
	before := planDAGCloneRewriteTasks(tasks)
	var got []planDAGRewriteTask
	if tasks != nil {
		got = make([]planDAGRewriteTask, len(tasks))
		copy(got, tasks)
	}
	partOfCalls := make([]int, len(got))
	afterCalls := make([]int, len(got))
	permconfirm.RewriteSkippedIntraPlanDeps(len(got),
		func(i int) bool { return got[i].skipped },
		func(i int) string { return got[i].reservedID },
		func(i int) string { return got[i].coveredTodoID },
		func(i int) string { return got[i].partOf },
		func(i int, v string) {
			got[i].partOf = v
			partOfCalls[i]++
		},
		func(i int) []string { return got[i].after },
		func(i int, v []string) {
			got[i].after = v
			afterCalls[i]++
		},
	)
	return got, partOfCalls, afterCalls, !reflect.DeepEqual(tasks, before)
}

// planDAGApplyRewritePattern overlays fixed shapes on the random fixture: a
// multi-hop skip chain, an uncovered skipped task, a replacement cycle, a
// self-covered skipped task, duplicate and external references, a part_of
// rewrite, a skipped task whose fields must stay immutable, and empty after
// lists.
func planDAGApplyRewritePattern(tasks []planDAGRewriteTask) {
	n := len(tasks)
	if n >= 4 {
		tasks[0] = planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_1", "", nil...)
		tasks[1] = planDAGRewriteTaskOf("task_1", true, "todo_1", "todo_2", "", nil...)
		tasks[2] = planDAGRewriteTaskOf("task_2", false, "todo_2", "", "", nil...)
		tasks[3] = planDAGRewriteTaskOf("task_3", false, "todo_3", "", "todo_0",
			"todo_0", "todo_ext_a", "todo_0", " todo_2 ", "todo_ext_a", "", "   ", "todo_3")
	}
	if n >= 6 {
		tasks[4] = planDAGRewriteTaskOf("task_4", true, "todo_4", "", "", nil...)
		tasks[5] = planDAGRewriteTaskOf("task_5", false, "todo_5", "", "todo_4", "todo_4", "todo_ext_b")
	}
	if n >= 8 {
		tasks[6] = planDAGRewriteTaskOf("task_6", true, "todo_6", "todo_7", "", nil...)
		tasks[7] = planDAGRewriteTaskOf("task_7", true, "todo_7", "todo_6", "", nil...)
	}
	if n >= 9 {
		tasks[8] = planDAGRewriteTaskOf("task_8", false, "todo_8", "", "todo_6", "todo_6", "todo_7")
	}
	if n >= 10 {
		tasks[9] = planDAGRewriteTaskOf("task_9", false, "todo_9", "", "", nil...)
	}
	if n >= 11 {
		tasks[10] = planDAGRewriteTaskOf("task_10", true, "todo_10", "todo_10", "todo_0", "todo_0", "todo_ext_a")
	}
	if n >= 12 {
		tasks[11] = planDAGRewriteTaskOf("task_11", false, "todo_11", "", "todo_10", "todo_10", "todo_0")
	}
}

func planDAGDrawRewriteTasks(rt *rapid.T) []planDAGRewriteTask {
	size := rapid.SampledFrom([]string{
		"empty", "empty",
		"tiny", "tiny",
		"small", "small", "small",
		"medium", "medium", "medium", "medium",
		"large", "large", "large", "large", "large", "large",
	}).Draw(rt, "size")
	var n int
	switch size {
	case "empty":
		n = 0
	case "tiny":
		n = rapid.IntRange(1, 3).Draw(rt, "n")
	case "small":
		n = rapid.IntRange(4, 8).Draw(rt, "n")
	case "medium":
		n = rapid.IntRange(9, 15).Draw(rt, "n")
	default:
		n = rapid.IntRange(16, 28).Draw(rt, "n")
	}
	if n == 0 {
		return nil
	}
	tasks := make([]planDAGRewriteTask, n)
	for i := 0; i < n; i++ {
		tasks[i] = planDAGRewriteTask{label: fmt.Sprintf("task_%d", i)}
		tasks[i].skipped = rapid.Bool().Draw(rt, fmt.Sprintf("skipped_%d", i))
		switch rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("reserved_kind_%d", i)) {
		case 0, 1, 2, 3, 4, 5, 6, 7:
			tasks[i].reservedID = fmt.Sprintf("todo_%d", i)
		case 8:
			tasks[i].reservedID = ""
		default:
			if rapid.Bool().Draw(rt, fmt.Sprintf("reserved_space_%d", i)) {
				tasks[i].reservedID = fmt.Sprintf(" todo_%d ", i)
			} else {
				tasks[i].reservedID = "   "
			}
		}
	}
	pool := []string{"", "   ", "todo_ext_a", "todo_ext_b"}
	for i := 0; i < n; i++ {
		if id := strings.TrimSpace(tasks[i].reservedID); id != "" {
			pool = append(pool, id)
		}
	}
	for i := 0; i < n; i++ {
		if tasks[i].skipped {
			switch rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("covered_kind_%d", i)) {
			case 0, 1, 2, 3:
				tasks[i].coveredTodoID = rapid.SampledFrom([]string{"todo_ext_a", "todo_ext_b", "todo_cov_x"}).Draw(rt, fmt.Sprintf("covered_ext_%d", i))
			case 4, 5, 6:
				covered := rapid.SampledFrom(pool).Draw(rt, fmt.Sprintf("covered_pool_%d", i))
				if strings.TrimSpace(covered) == "" {
					covered = ""
				}
				tasks[i].coveredTodoID = covered
			case 7, 8:
				tasks[i].coveredTodoID = ""
			default:
				tasks[i].coveredTodoID = strings.TrimSpace(tasks[i].reservedID)
			}
		} else {
			tasks[i].coveredTodoID = rapid.SampledFrom([]string{"", "todo_ignored"}).Draw(rt, fmt.Sprintf("covered_non_skipped_%d", i))
		}
		if rapid.Bool().Draw(rt, fmt.Sprintf("has_partof_%d", i)) {
			tasks[i].partOf = rapid.SampledFrom(pool).Draw(rt, fmt.Sprintf("partof_%d", i))
			if rapid.Bool().Draw(rt, fmt.Sprintf("partof_space_%d", i)) {
				tasks[i].partOf = " " + strings.TrimSpace(tasks[i].partOf) + " "
			}
		}
		count := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("after_count_%d", i))
		if count == 0 {
			if rapid.Bool().Draw(rt, fmt.Sprintf("after_nil_%d", i)) {
				tasks[i].after = nil
			} else {
				tasks[i].after = []string{}
			}
			continue
		}
		after := make([]string, count)
		for j := 0; j < count; j++ {
			after[j] = rapid.SampledFrom(pool).Draw(rt, fmt.Sprintf("after_%d_%d", i, j))
			if rapid.Bool().Draw(rt, fmt.Sprintf("after_space_%d_%d", i, j)) {
				after[j] = " " + strings.TrimSpace(after[j]) + " "
			}
			if j > 0 && rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("after_dup_%d_%d", i, j)) == 0 {
				after[j] = after[rapid.IntRange(0, j-1).Draw(rt, fmt.Sprintf("after_dup_pick_%d_%d", i, j))]
			}
		}
		tasks[i].after = after
	}
	planDAGApplyRewritePattern(tasks)
	if rapid.IntRange(0, 9).Draw(rt, "force_no_skipped") == 0 {
		for i := range tasks {
			tasks[i].skipped = false
		}
	}
	return tasks
}

func planDAGRecordRewriteHits(hits map[string]int, tasks []planDAGRewriteTask, partOfCalls, afterCalls []int) {
	n := len(tasks)
	if n == 0 {
		hits["empty"]++
		return
	}
	skippedReserved := map[string]bool{}
	replacements := map[string]string{}
	for i := 0; i < n; i++ {
		if !tasks[i].skipped {
			continue
		}
		res := strings.TrimSpace(tasks[i].reservedID)
		if res == "" {
			continue
		}
		skippedReserved[res] = true
		replacements[res] = tasks[i].coveredTodoID
	}
	if len(replacements) == 0 {
		hits["no_replacements"]++
	}
	edges := map[string]string{}
	for i := 0; i < n; i++ {
		if !tasks[i].skipped {
			continue
		}
		res := strings.TrimSpace(tasks[i].reservedID)
		if res == "" {
			continue
		}
		covered := tasks[i].coveredTodoID
		if covered == "" {
			continue
		}
		if covered == res {
			hits["self_covered"]++
		}
		if skippedReserved[covered] {
			edges[res] = covered
			if covered != res {
				hits["chain"]++
			}
		}
	}
	state := map[string]int{}
	var visit func(string) bool
	visit = func(u string) bool {
		state[u] = 1
		if v, ok := edges[u]; ok {
			if state[v] == 1 {
				return true
			}
			if state[v] == 0 && visit(v) {
				return true
			}
		}
		state[u] = 2
		return false
	}
	for u := range edges {
		if state[u] == 0 && visit(u) {
			hits["cycle"]++
			break
		}
	}
	uncovered := map[string]bool{}
	for res, covered := range replacements {
		if covered == "" {
			uncovered[res] = true
		}
	}
	nonSkippedReserved := map[string]bool{}
	for i := 0; i < n; i++ {
		if !tasks[i].skipped {
			if res := strings.TrimSpace(tasks[i].reservedID); res != "" {
				nonSkippedReserved[res] = true
			}
		}
	}
	for i := 0; i < n; i++ {
		if partOfCalls[i] > 0 {
			hits["part_of_rewrite"]++
		}
		if afterCalls[i] > 0 {
			hits["after_rewrite"]++
		}
		if tasks[i].skipped && (tasks[i].partOf != "" || len(tasks[i].after) > 0) {
			hits["skipped_immutable"]++
		}
		if !tasks[i].skipped && len(tasks[i].after) == 0 {
			hits["empty_after"]++
		}
		seen := map[string]bool{}
		for _, raw := range tasks[i].after {
			id := strings.TrimSpace(raw)
			if id == "" {
				continue
			}
			if seen[id] {
				hits["duplicate"]++
				break
			}
			seen[id] = true
		}
	}
	for i := 0; i < n; i++ {
		if tasks[i].skipped {
			continue
		}
		refs := append(slices.Clone(tasks[i].after), tasks[i].partOf)
		hasSkippedRef := false
		hasExternal := false
		hasNonSkipped := false
		for _, raw := range refs {
			id := strings.TrimSpace(raw)
			if id == "" {
				continue
			}
			if _, ok := replacements[id]; ok {
				hasSkippedRef = true
			}
			if uncovered[id] {
				hits["uncovered_drop"]++
			}
			if nonSkippedReserved[id] {
				hasNonSkipped = true
			}
			if !skippedReserved[id] && !nonSkippedReserved[id] {
				hasExternal = true
			}
		}
		if hasExternal {
			hits["external"]++
		}
		if hasNonSkipped {
			hits["non_skipped_dep"]++
		}
		if hasSkippedRef && (hasExternal || hasNonSkipped) {
			hits["mixed"]++
		}
		if parent := strings.TrimSpace(tasks[i].partOf); parent != "" && uncovered[parent] {
			hits["part_of_drop"]++
		}
	}
}

var planDAGRequiredRewriteHits = []string{
	"empty",
	"no_replacements",
	"part_of_rewrite",
	"after_rewrite",
	"uncovered_drop",
	"part_of_drop",
	"chain",
	"cycle",
	"self_covered",
	"duplicate",
	"external",
	"non_skipped_dep",
	"mixed",
	"skipped_immutable",
	"empty_after",
}

func TestPlanDAGRewriteSkippedDepsTable(t *testing.T) {
	emptyAfter := []string{}
	cases := []struct {
		name            string
		tasks           []planDAGRewriteTask
		want            []planDAGRewriteTask
		wantPartOfCalls []int
		wantAfterCalls  []int
	}{
		{
			name:            "empty plan",
			tasks:           nil,
			want:            nil,
			wantPartOfCalls: nil,
			wantAfterCalls:  nil,
		},
		{
			name: "single non-skipped plan returns early without normalizing",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", false, "todo_0", "", "todo_0", "todo_0", "todo_ext", "todo_0"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", false, "todo_0", "", "todo_0", "todo_0", "todo_ext", "todo_0"),
			},
			wantPartOfCalls: []int{0},
			wantAfterCalls:  []int{0},
		},
		{
			name: "skipped without coverage drops after and part_of",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "", "todo_skip_parent", "todo_skip_after"),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_0", "todo_0", "todo_ext", "todo_0", ""),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "", "todo_skip_parent", "todo_skip_after"),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "", "todo_ext"),
			},
			wantPartOfCalls: []int{0, 1},
			wantAfterCalls:  []int{0, 1},
		},
		{
			name: "skipped covered rebinds part_of and after",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "todo_skip_parent", "todo_skip_after"),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_0", "todo_0", "todo_cov", "todo_0", "todo_ext"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "todo_skip_parent", "todo_skip_after"),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_cov", "todo_cov", "todo_ext"),
			},
			wantPartOfCalls: []int{0, 1},
			wantAfterCalls:  []int{0, 1},
		},
		{
			name: "multi-hop skip chain resolves to covered remaining dependency",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_1", "", nil...),
				planDAGRewriteTaskOf("task_1", true, "todo_1", "todo_2", "", nil...),
				planDAGRewriteTaskOf("task_2", false, "todo_2", "", "", nil...),
				planDAGRewriteTaskOf("task_3", false, "todo_3", "", "todo_0", "todo_0", "todo_1", "todo_2"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_1", "", nil...),
				planDAGRewriteTaskOf("task_1", true, "todo_1", "todo_2", "", nil...),
				planDAGRewriteTaskOf("task_2", false, "todo_2", "", "", nil...),
				planDAGRewriteTaskOf("task_3", false, "todo_3", "", "todo_1", "todo_1", "todo_2"),
			},
			wantPartOfCalls: []int{0, 0, 0, 1},
			wantAfterCalls:  []int{0, 0, 0, 1},
		},
		{
			name: "replacement cycle terminates at covered dependency",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_1", "", nil...),
				planDAGRewriteTaskOf("task_1", true, "todo_1", "todo_0", "", nil...),
				planDAGRewriteTaskOf("task_2", false, "todo_2", "", "todo_0", "todo_0", "todo_1", "todo_0"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_1", "", nil...),
				planDAGRewriteTaskOf("task_1", true, "todo_1", "todo_0", "", nil...),
				planDAGRewriteTaskOf("task_2", false, "todo_2", "", "todo_1", "todo_1", "todo_0"),
			},
			wantPartOfCalls: []int{0, 0, 1},
			wantAfterCalls:  []int{0, 0, 1},
		},
		{
			name: "self-covered skipped task keeps its id",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_0", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_0", "todo_0"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_0", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_0", "todo_0"),
			},
			wantPartOfCalls: []int{0, 1},
			wantAfterCalls:  []int{0, 1},
		},
		{
			name: "duplicate dependency IDs dedupe preserving first occurrence",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "", "todo_ext_a", "todo_0", "todo_ext_a", "todo_0", " todo_ext_b ", "todo_ext_b"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "", "todo_ext_a", "todo_cov", "todo_ext_b"),
			},
			wantPartOfCalls: []int{0, 0},
			wantAfterCalls:  []int{0, 1},
		},
		{
			name: "mixed external and intra-plan dependencies",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "", nil...),
				planDAGRewriteTaskOf("task_2", false, "todo_2", "", "", "todo_0", "todo_1", "todo_ext", "todo_2"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "", nil...),
				planDAGRewriteTaskOf("task_2", false, "todo_2", "", "", "todo_cov", "todo_1", "todo_ext", "todo_2"),
			},
			wantPartOfCalls: []int{0, 0, 0},
			wantAfterCalls:  []int{0, 0, 1},
		},
		{
			name: "skipped task fields stay immutable",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "todo_skip_parent", "todo_skip_after"),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_0", "todo_0"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "todo_skip_parent", "todo_skip_after"),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_cov", "todo_cov"),
			},
			wantPartOfCalls: []int{0, 1},
			wantAfterCalls:  []int{0, 1},
		},
		{
			name: "empty and whitespace-only after normalized when rewrite runs",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "", "", "   ", "todo_0"),
				planDAGRewriteTaskOf("task_2", false, "todo_2", "", "", nil...),
				{label: "task_3", reservedID: "todo_3", after: []string{}},
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "", "todo_cov"),
				planDAGRewriteTaskOf("task_2", false, "todo_2", "", "", nil...),
				{label: "task_3", reservedID: "todo_3", after: []string{}},
			},
			wantPartOfCalls: []int{0, 0, 0, 0},
			wantAfterCalls:  []int{0, 1, 0, 0},
		},
		{
			name: "unrelated non-skipped task normalized when replacements exist",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_other", "todo_ext", " todo_ext ", "todo_1"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_other", "todo_ext", "todo_1"),
			},
			wantPartOfCalls: []int{0, 0},
			wantAfterCalls:  []int{0, 1},
		},
		{
			name: "no skipped task with reserved id returns early",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "   ", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_0", "todo_ext", "todo_ext"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "   ", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_0", "todo_ext", "todo_ext"),
			},
			wantPartOfCalls: []int{0, 0},
			wantAfterCalls:  []int{0, 0},
		},
		{
			name: "whitespace around skipped reserved id and dependency",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, " todo_0 ", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", " todo_0 ", " todo_0 ", "todo_ext"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, " todo_0 ", "todo_cov", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_cov", "todo_cov", "todo_ext"),
			},
			wantPartOfCalls: []int{0, 1},
			wantAfterCalls:  []int{0, 1},
		},
		{
			name: "uncovered skipped part_of becomes empty",
			tasks: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "", "", nil...),
				planDAGRewriteTaskOf("task_1", false, "todo_1", "", "todo_0", "todo_0"),
			},
			want: []planDAGRewriteTask{
				planDAGRewriteTaskOf("task_0", true, "todo_0", "", "", nil...),
				{label: "task_1", reservedID: "todo_1", after: emptyAfter},
			},
			wantPartOfCalls: []int{0, 1},
			wantAfterCalls:  []int{0, 1},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, partOfCalls, afterCalls, mutatedInput := planDAGRunRewrite(tc.tasks)
			if mutatedInput {
				t.Fatal("RewriteSkippedIntraPlanDeps mutated its input after slices")
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("RewriteSkippedIntraPlanDeps tasks = %+v, want %+v", got, tc.want)
			}
			if !slices.Equal(partOfCalls, tc.wantPartOfCalls) || !slices.Equal(afterCalls, tc.wantAfterCalls) {
				t.Fatalf("RewriteSkippedIntraPlanDeps setters partOf=%v after=%v, want partOf=%v after=%v",
					partOfCalls, afterCalls, tc.wantPartOfCalls, tc.wantAfterCalls)
			}
			want, oraclePartOfCalls, oracleAfterCalls := planDAGOracleRewrite(tc.tasks)
			if !reflect.DeepEqual(want, tc.want) || !slices.Equal(oraclePartOfCalls, tc.wantPartOfCalls) || !slices.Equal(oracleAfterCalls, tc.wantAfterCalls) {
				t.Fatalf("oracle tasks=%+v partOf=%v after=%v, want tasks=%+v partOf=%v after=%v",
					want, oraclePartOfCalls, oracleAfterCalls, tc.want, tc.wantPartOfCalls, tc.wantAfterCalls)
			}
			for i, task := range got {
				if tc.tasks[i].skipped && !reflect.DeepEqual(task, tc.tasks[i]) {
					t.Fatalf("skipped task %d changed: %+v -> %+v", i, tc.tasks[i], task)
				}
			}
		})
	}
}

func TestRapidPlanDAGRewriteSkippedDeps(t *testing.T) {
	hits := map[string]int{}
	cases := 0
	rapid.Check(t, func(rt *rapid.T) {
		tasks := planDAGDrawRewriteTasks(rt)
		cases++
		want, wantPartOfCalls, wantAfterCalls := planDAGOracleRewrite(tasks)
		got, partOfCalls, afterCalls, mutatedInput := planDAGRunRewrite(tasks)
		if mutatedInput {
			rt.Fatalf("RewriteSkippedIntraPlanDeps mutated its input after slices; tasks=%+v", tasks)
		}
		if !reflect.DeepEqual(got, want) {
			rt.Fatalf("RewriteSkippedIntraPlanDeps tasks mismatch; input=%+v\ngot=%+v\nwant=%+v", tasks, got, want)
		}
		if !slices.Equal(partOfCalls, wantPartOfCalls) || !slices.Equal(afterCalls, wantAfterCalls) {
			rt.Fatalf("RewriteSkippedIntraPlanDeps setters partOf=%v after=%v, want partOf=%v after=%v; input=%+v",
				partOfCalls, afterCalls, wantPartOfCalls, wantAfterCalls, tasks)
		}
		for i, task := range got {
			if tasks[i].skipped && !reflect.DeepEqual(task, tasks[i]) {
				rt.Fatalf("skipped task %d changed: %+v -> %+v", i, tasks[i], task)
			}
			if task.label != tasks[i].label || task.reservedID != tasks[i].reservedID || task.coveredTodoID != tasks[i].coveredTodoID || task.skipped != tasks[i].skipped {
				rt.Fatalf("unrelated task %d field changed: %+v -> %+v", i, tasks[i], task)
			}
		}
		planDAGRecordRewriteHits(hits, tasks, partOfCalls, afterCalls)
	})
	if cases == 0 {
		t.Fatal("rapid ran no RewriteSkippedIntraPlanDeps examples")
	}
	for _, key := range planDAGRequiredRewriteHits {
		if hits[key] == 0 {
			t.Fatalf("rapid generator missed required RewriteSkippedIntraPlanDeps branch %q (hits=%v)", key, hits)
		}
	}
}
