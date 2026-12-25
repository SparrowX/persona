package collab_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/collab"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

func doRawMessagingRequest(t *testing.T, srv *httptest.Server, method, path string, reqBody any) (int, []byte) {
	t.Helper()
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			t.Fatalf("marshal %s %s: %v", method, path, err)
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, srv.URL+path, bodyReader)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, path, err)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return resp.StatusCode, data
}

func TestPhase1E2ELinearRoundtableGuardrailsOrgAndMessagingHTTP(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	snapPath := filepath.Join(t.TempDir(), "phase1_e2e.json")

	store, err := collab.NewFileStore(snapPath)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	eng, g, _ := setupStandardGroup(t, store, clock, collabwire.RunPolicy{
		Mode:                collabwire.RunPolicyModeLinear,
		MaxAutoHandoffs:     4,
		MaxPingPongPerPair:  2,
		MaxRounds:           3,
		MaxNoEvidenceRounds: 2,
	})
	if _, err := eng.AddMember(ctx, collabwire.AddMemberRequest{
		GroupID:       g.ID,
		ParticipantID: "p_chair",
		DisplayName:   "Chair",
		Kind:          collabwire.ParticipantKindLeaderAgent,
		Role:          collabwire.GroupMemberRoleChair,
	}); err != nil {
		t.Fatalf("AddMember(p_chair): %v", err)
	}

	// Dimension 2: build formal OrgNode hierarchy, verify DAG invariant, link to Group and OKR.
	const cycle collabwire.OrgCycleID = "2026-Q4"
	for _, node := range []collabwire.CreateOrgNodeRequest{
		{ID: "org_vp", Name: "Engineering", Kind: collabwire.OrgNodeKindOrganization, OwnerParticipantID: "p_vp"},
		{ID: "org_plat", Name: "Platform", Kind: collabwire.OrgNodeKindDepartment, OwnerParticipantID: "p_chair", LeaderID: "ldr_plat"},
		{ID: "org_wal", Name: "WAL Team", Kind: collabwire.OrgNodeKindTeam, OwnerParticipantID: "p_coder"},
	} {
		if _, err := eng.CreateOrgNode(ctx, node); err != nil {
			t.Fatalf("CreateOrgNode(%s): %v", node.ID, err)
		}
	}
	if _, err := eng.AddReportingEdge(ctx, collabwire.AddReportingEdgeRequest{
		ChildNodeID: "org_plat", ParentNodeID: "org_vp", Kind: collabwire.OrgEdgeKindReporting, CycleID: cycle,
	}); err != nil {
		t.Fatalf("AddReportingEdge(plat->vp): %v", err)
	}
	if _, err := eng.AddReportingEdge(ctx, collabwire.AddReportingEdgeRequest{
		ChildNodeID: "org_wal", ParentNodeID: "org_plat", Kind: collabwire.OrgEdgeKindReporting, CycleID: cycle,
	}); err != nil {
		t.Fatalf("AddReportingEdge(wal->plat): %v", err)
	}
	if _, err := eng.AddReportingEdge(ctx, collabwire.AddReportingEdgeRequest{
		ChildNodeID: "org_vp", ParentNodeID: "org_wal", Kind: collabwire.OrgEdgeKindReporting, CycleID: cycle,
	}); !errors.Is(err, collab.ErrCycleDetected) {
		t.Fatalf("expected ErrCycleDetected on 3-node cycle, got %v", err)
	}
	if _, err := eng.LinkGroupOrg(ctx, collabwire.LinkGroupOrgRequest{
		GroupID: g.ID, OrgNodeID: "org_vp", Relation: collabwire.GroupOrgRelationEscalatesTo,
	}); err != nil {
		t.Fatalf("LinkGroupOrg: %v", err)
	}
	obj, err := eng.CreateObjective(ctx, collabwire.CreateObjectiveRequest{
		ID: "obj_e2e", OrgNodeID: "org_wal", CycleID: cycle, Title: "Keep compaction p99 under 5ms",
	})
	if err != nil {
		t.Fatalf("CreateObjective: %v", err)
	}
	kr, err := eng.UpsertKeyResult(ctx, collabwire.UpsertKeyResultRequest{
		ID: "kr_e2e", ObjectiveID: obj.ID, Title: "p99 latency", Unit: "ms",
	})
	if err != nil || kr.ValueState != collabwire.KRValueStateUnknown {
		t.Fatalf("expected initial unknown KR, got %+v (%v)", kr, err)
	}
	if _, _, err := eng.LinkTodo(ctx, collabwire.LinkTodoRequest{
		TodoID: "todo_e2e_1", GroupID: g.ID, OrgNodeID: "org_wal", KeyResultID: kr.ID, LeaderID: "ldr_plat",
	}); err != nil {
		t.Fatalf("LinkTodo: %v", err)
	}

	// Mount HTTP adapters for owner (member) and VP (non-member owning parent org_vp).
	ownerAdapter := collab.NewMessagingAdapter(eng, collab.WithOwnerParticipant("p_owner", "Owner"))
	ownerMux := http.NewServeMux()
	ownerMux.Handle("/api/v1/messaging/collab/", ownerAdapter.Handler())
	ownerSrv := httptest.NewServer(ownerMux)
	defer ownerSrv.Close()

	vpAdapter := collab.NewMessagingAdapter(eng, collab.WithOwnerParticipant("p_vp", "VP"))
	vpMux := http.NewServeMux()
	vpMux.Handle("/api/v1/messaging/collab/", vpAdapter.Handler())
	vpSrv := httptest.NewServer(vpMux)
	defer vpSrv.Close()

	// 1. Linear handoff chain via HTTP send -> p_coder -> p_reviewer -> converges.
	clock.Advance(time.Second)
	var sendReceipt wire.MessagingSendReceipt
	doValidatedMessagingRequest(t, ownerSrv, http.MethodPost, "/api/v1/messaging/collab/conversations/grp_core/messages", wire.MessagingOutgoing{
		ClientID:   "01937d10-e2e0-7000-8000-000000000001",
		ExpectUser: "p_owner",
		Text:       "@p_coder please verify WAL compaction",
		Mentions:   []wire.MessagingMention{{UserID: "p_coder", Name: "Coder"}},
	}, "MessagingSendReceipt", &sendReceipt)

	// Mismatched ExpectUser returns 409 account_changed.
	status, conflictBody := doRawMessagingRequest(t, ownerSrv, http.MethodPost, "/api/v1/messaging/collab/conversations/grp_core/messages", wire.MessagingOutgoing{
		ExpectUser: "p_someone_else",
		Text:       "should conflict",
	})
	if status != http.StatusConflict || !strings.Contains(string(conflictBody), "account_changed") {
		t.Fatalf("expected 409 account_changed, got %d: %s", status, conflictBody)
	}

	grpNow, _ := eng.GetGroup(ctx, g.ID)
	runNow, _ := eng.GetRun(ctx, grpNow.ActiveRunID)
	clock.Advance(time.Second)
	coderTurn, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit:       *runNow.ActiveTurn,
		Text:         "@p_reviewer p99 is 4.1ms, please double check recovery",
		Mentions:     []collabwire.ParticipantID{"p_reviewer"},
		ReplyTo:      collabwire.GroupMessageID(sendReceipt.MessageID),
		EvidenceRefs: []string{"bench://e2e/1"},
	})
	if err != nil {
		t.Fatalf("SubmitTurn(p_coder): %v", err)
	}
	if coderTurn.Run.ActiveTurn == nil || coderTurn.Run.ActiveTurn.SpeakerID != "p_reviewer" {
		t.Fatalf("expected handoff to p_reviewer, got %+v", coderTurn.Run.ActiveTurn)
	}
	clock.Advance(time.Second)
	reviewerTurn, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit:  *coderTurn.Run.ActiveTurn,
		Text:    "Recovery verified; LGTM.",
		ReplyTo: coderTurn.Message.ID,
	})
	if err != nil {
		t.Fatalf("SubmitTurn(p_reviewer): %v", err)
	}
	if reviewerTurn.Run.Status != collabwire.GroupRunStatusConverged {
		t.Fatalf("expected linear run converged, got %+v", reviewerTurn.Run)
	}

	// Verify HTTP reporting isolation: VP owns parent org_vp linked to grp_core, yet cannot read anything over HTTP.
	var vpConvs wire.MessagingConversationPage
	doValidatedMessagingRequest(t, vpSrv, http.MethodGet, "/api/v1/messaging/collab/conversations", nil, "MessagingConversationPage", &vpConvs)
	if len(vpConvs.Conversations) != 0 {
		t.Fatalf("VP must not see private grp_core in conversations, got %+v", vpConvs.Conversations)
	}
	for _, probe := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/v1/messaging/collab/conversations/grp_core/messages", nil},
		{http.MethodGet, "/api/v1/messaging/collab/conversations/grp_core/members", nil},
		{http.MethodGet, "/api/v1/messaging/collab/messages/" + string(coderTurn.Message.ID), nil},
		{http.MethodPost, "/api/v1/messaging/collab/messages/" + string(coderTurn.Message.ID) + "/reactions", map[string]any{"key": "agree"}},
		{http.MethodPost, "/api/v1/messaging/collab/conversations/grp_core/read", wire.MessagingReadReport{Position: "1"}},
	} {
		code, body := doRawMessagingRequest(t, vpSrv, probe.method, probe.path, probe.body)
		if code != http.StatusNotFound {
			t.Fatalf("VP isolation failed on %s %s: expected 404, got %d (%s)", probe.method, probe.path, code, body)
		}
	}

	// 2. Roundtable multi-round convergence + revision-pinned reaction invalidation + HTTP decorations & preview.
	clock.Advance(time.Second)
	rtRun, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
		GroupID:     g.ID,
		Topic:       "WAL durability mode",
		Agenda:      []string{"fsync cadence"},
		AutoConfirm: true,
		Policy: collabwire.RunPolicy{
			ChairID:          "p_chair",
			ParticipantOrder: []collabwire.ParticipantID{"p_coder", "p_reviewer"},
		},
	})
	if err != nil {
		t.Fatalf("StartRoundtable: %v", err)
	}
	rt1, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit:       *rtRun.ActiveTurn,
		Text:         "Proposal v1: fdatasync per batch",
		EvidenceRefs: []string{"bench://wal/fsync"},
	})
	if err != nil {
		t.Fatalf("rt1: %v", err)
	}
	// Pin reaction via HTTP on revision 1, then substantively edit -> reaction must disappear from HTTP message view.
	doValidatedMessagingRequest(t, ownerSrv, http.MethodPost, "/api/v1/messaging/collab/messages/"+string(rt1.Message.ID)+"/reactions",
		map[string]any{"key": "agree", "remove": false}, "", nil)
	clock.Advance(time.Second)
	if _, err := eng.EditMessage(ctx, collabwire.EditMessageRequest{
		GroupID:   g.ID,
		MessageID: rt1.Message.ID,
		ActorID:   "p_coder",
		NewText:   "Proposal v2: skip fsync on standby",
	}); err != nil {
		t.Fatalf("EditMessage: %v", err)
	}
	var editedAns wire.MessagingMessageAnswer
	doValidatedMessagingRequest(t, ownerSrv, http.MethodGet, "/api/v1/messaging/collab/messages/"+string(rt1.Message.ID), nil, "MessagingMessageAnswer", &editedAns)
	if !editedAns.Message.Edited || len(editedAns.Message.EditHistory) != 1 || len(editedAns.Message.Reactions) != 0 {
		t.Fatalf("expected edited message with 1 edit history and 0 migrated reactions, got %+v", editedAns.Message)
	}

	rt2, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit: *rt1.Run.ActiveTurn,
		Text:   "Objection: skipping fsync risks committed write loss.",
	})
	if err != nil {
		t.Fatalf("rt2: %v", err)
	}
	if _, err := eng.AddAnnotation(ctx, collabwire.AddAnnotationRequest{
		GroupID: g.ID, MessageID: rt1.Message.ID, ActorID: "p_reviewer",
		Kind: collabwire.AnnotationKindObjection, Text: "Durability regression on standby",
	}); err != nil {
		t.Fatalf("AddAnnotation: %v", err)
	}
	clock.Advance(time.Second)
	waitingRun, err := eng.ChairEvaluate(ctx, collabwire.ChairDecisionRequest{
		GroupID:               g.ID,
		RunID:                 rt2.Run.ID,
		ChairID:               "p_chair",
		Converged:             true,
		Summary:               "Keep fdatasync enabled; awaiting owner sign-off.",
		RequiresOwnerDecision: true,
		ProposedTodoIDs:       []wireids.TodoID{"todo_e2e_1"},
		ProposedCardRef:       "card_e2e_1",
	})
	if err != nil || waitingRun.Status != collabwire.GroupRunStatusWaitingDecision {
		t.Fatalf("ChairEvaluate waiting_decision: %+v (%v)", waitingRun, err)
	}
	var waitingConvs wire.MessagingConversationPage
	doValidatedMessagingRequest(t, ownerSrv, http.MethodGet, "/api/v1/messaging/collab/conversations", nil, "MessagingConversationPage", &waitingConvs)
	if len(waitingConvs.Conversations) != 1 || !strings.HasPrefix(waitingConvs.Conversations[0].Preview, "[Waiting decision] ") {
		t.Fatalf("expected [Waiting decision] preview badge, got %+v", waitingConvs.Conversations)
	}

	// 3. Takeover + late reply quarantine verified over HTTP messaging view.
	clock.Advance(time.Second)
	takeoverPost, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "@p_coder check follow-up",
	})
	if err != nil || takeoverPost.Run == nil || takeoverPost.Run.ActiveTurn == nil {
		t.Fatalf("PostMessage before takeover: %+v (%v)", takeoverPost, err)
	}
	stalePermit := *takeoverPost.Run.ActiveTurn
	clock.Advance(time.Second)
	if _, _, err := eng.Takeover(ctx, g.ID, "p_owner", "pausing agents"); err != nil {
		t.Fatalf("Takeover: %v", err)
	}
	clock.Advance(time.Second)
	lateTurn, err := eng.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit: stalePermit,
		Text:   "Late reply from previous epoch",
	})
	if err != nil || !lateTurn.Quarantined {
		t.Fatalf("expected quarantined late reply, got %+v (%v)", lateTurn, err)
	}
	var lateMsgAns wire.MessagingMessageAnswer
	doValidatedMessagingRequest(t, ownerSrv, http.MethodGet, "/api/v1/messaging/collab/messages/"+string(lateTurn.Message.ID), nil, "MessagingMessageAnswer", &lateMsgAns)
	hasQuarantineBadge := slices.ContainsFunc(lateMsgAns.Message.Decorations, func(d wire.MessagingDecoration) bool {
		return d.Text == "Returned after takeover" && d.Tone == "caution"
	})
	if !hasQuarantineBadge || lateMsgAns.Message.CanReply || lateMsgAns.Message.CanReact {
		t.Fatalf("expected Returned after takeover decoration with can_reply=false, can_react=false, got %+v", lateMsgAns.Message)
	}

	// Verify Ensemble personal agent relay_draft decoration over HTTP schema validation as well.
	if _, err := eng.AddMember(ctx, collabwire.AddMemberRequest{
		GroupID:       g.ID,
		ParticipantID: "p_relay",
		DisplayName:   "RelayAgent",
		Kind:          collabwire.ParticipantKindPersonalAgent,
		Role:          collabwire.GroupMemberRoleMember,
		Binding: collabwire.ParticipantBinding{
			EndpointKind: collabwire.BindingEndpointKindEnsembleRelay,
			Capabilities: []collabwire.BindingCapability{collabwire.BindingCapabilityDraftRelayOnly},
		},
	}); err != nil {
		t.Fatalf("AddMember(p_relay): %v", err)
	}
	clock.Advance(time.Second)
	relayPost, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "@p_relay prepare external summary",
	})
	if err != nil || len(relayPost.RelayDrafts) != 1 {
		t.Fatalf("expected 1 relay draft, got %+v (%v)", relayPost, err)
	}
	var relayAns wire.MessagingMessageAnswer
	doValidatedMessagingRequest(t, ownerSrv, http.MethodGet, "/api/v1/messaging/collab/messages/"+string(relayPost.RelayDrafts[0].ID), nil, "MessagingMessageAnswer", &relayAns)
	hasRelayBadge := slices.ContainsFunc(relayAns.Message.Decorations, func(d wire.MessagingDecoration) bool {
		return d.Text == "Owner relay draft" && d.Tone == "neutral"
	})
	if !hasRelayBadge {
		t.Fatalf("expected Owner relay draft decoration, got %+v", relayAns.Message.Decorations)
	}

	// 4. Cursor pagination (before / after) over HTTP messages endpoint.
	var pageTail wire.MessagingMessagePage
	doValidatedMessagingRequest(t, ownerSrv, http.MethodGet, "/api/v1/messaging/collab/conversations/grp_core/messages?limit=3", nil, "MessagingMessagePage", &pageTail)
	if len(pageTail.Messages) != 3 || !pageTail.HasOlder || pageTail.OlderCursor == "" || pageTail.HasNewer {
		t.Fatalf("unexpected tail page: len=%d hasOlder=%v older=%q hasNewer=%v",
			len(pageTail.Messages), pageTail.HasOlder, pageTail.OlderCursor, pageTail.HasNewer)
	}
	var pagePrev wire.MessagingMessagePage
	doValidatedMessagingRequest(t, ownerSrv, http.MethodGet, "/api/v1/messaging/collab/conversations/grp_core/messages?limit=3&before="+pageTail.OlderCursor, nil, "MessagingMessagePage", &pagePrev)
	if len(pagePrev.Messages) != 3 || !pagePrev.HasNewer || pagePrev.NewerCursor == "" {
		t.Fatalf("unexpected older page: len=%d hasNewer=%v newer=%q", len(pagePrev.Messages), pagePrev.HasNewer, pagePrev.NewerCursor)
	}
	var pageForward wire.MessagingMessagePage
	doValidatedMessagingRequest(t, ownerSrv, http.MethodGet, "/api/v1/messaging/collab/conversations/grp_core/messages?limit=3&after="+pagePrev.NewerCursor, nil, "MessagingMessagePage", &pageForward)
	if len(pageForward.Messages) != 3 || pageForward.Messages[0].ID != pageTail.Messages[0].ID {
		t.Fatalf("expected forward cursor page to match tail page, got %+v vs %+v", pageForward.Messages, pageTail.Messages)
	}

	// 5. Reload from file snapshot and verify full state survives restart.
	reloadedStore, err := collab.NewFileStore(snapPath)
	if err != nil {
		t.Fatalf("reload NewFileStore: %v", err)
	}
	reloadedEng := collab.NewEngine(reloadedStore, collab.WithClock(clock.Now))
	reloadedAnc, err := reloadedEng.OrgAncestors(ctx, "org_wal", cycle)
	if err != nil || len(reloadedAnc) != 2 || reloadedAnc[0].ID != "org_plat" || reloadedAnc[1].ID != "org_vp" {
		t.Fatalf("reloaded org ancestors mismatch: %+v (%v)", reloadedAnc, err)
	}
	reloadedAdapter := collab.NewMessagingAdapter(reloadedEng, collab.WithOwnerParticipant("p_owner", "Owner"))
	reloadedMux := http.NewServeMux()
	reloadedMux.Handle("/api/v1/messaging/collab/", reloadedAdapter.Handler())
	reloadedSrv := httptest.NewServer(reloadedMux)
	defer reloadedSrv.Close()

	var reloadedMsgs wire.MessagingMessagePage
	doValidatedMessagingRequest(t, reloadedSrv, http.MethodGet, "/api/v1/messaging/collab/conversations/grp_core/messages?limit=50", nil, "MessagingMessagePage", &reloadedMsgs)
	if len(reloadedMsgs.Messages) < 8 {
		t.Fatalf("expected full persisted transcript after reload, got %d messages", len(reloadedMsgs.Messages))
	}
	hasChairSummary := slices.ContainsFunc(reloadedMsgs.Messages, func(m wire.MessagingMessage) bool {
		return slices.ContainsFunc(m.Decorations, func(d wire.MessagingDecoration) bool {
			return d.Text == "Chair summary" && d.Tone == "positive"
		})
	})
	if !hasChairSummary {
		t.Fatal("expected Chair summary decoration preserved across restart")
	}
}

func seqSuffix(t *testing.T, id string) uint64 {
	t.Helper()
	idx := strings.LastIndexByte(id, '_')
	if idx < 0 || idx+1 >= len(id) {
		t.Fatalf("expected numeric suffix in ID %q", id)
	}
	n, err := strconv.ParseUint(id[idx+1:], 10, 64)
	if err != nil {
		t.Fatalf("parse numeric suffix in ID %q: %v", id, err)
	}
	return n
}

func TestFileStoreRestartSeedsSequenceAndRejectsDuplicateMessageID(t *testing.T) {
	ctx := context.Background()
	clock := newFakeClock()
	snapPath := filepath.Join(t.TempDir(), "seq_restart.json")

	store1, err := collab.NewFileStore(snapPath)
	if err != nil {
		t.Fatalf("NewFileStore(1): %v", err)
	}
	eng1 := collab.NewEngine(store1, collab.WithClock(clock.Now))

	// Create entities using auto-generated IDs across groups, messages, runs, turns, org nodes, edges, objectives, KRs, and todo links.
	g, err := eng1.CreateGroup(ctx, collabwire.CreateGroupRequest{
		Name:          "Restart Durability",
		Visibility:    collabwire.GroupVisibilityPrivate,
		DefaultPolicy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeLinear},
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	for _, m := range []collabwire.AddMemberRequest{
		{GroupID: g.ID, ParticipantID: "p_owner", DisplayName: "Owner", Kind: collabwire.ParticipantKindHuman, Role: collabwire.GroupMemberRoleOwner},
		{GroupID: g.ID, ParticipantID: "p_coder", DisplayName: "Coder", Kind: collabwire.ParticipantKindCodingAgent, Role: collabwire.GroupMemberRoleMember},
	} {
		if _, err := eng1.AddMember(ctx, m); err != nil {
			t.Fatalf("AddMember(%s): %v", m.ParticipantID, err)
		}
	}

	post1, err := eng1.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "@p_coder first run before restart",
	})
	if err != nil || post1.Run == nil || post1.Run.ActiveTurn == nil {
		t.Fatalf("post1: %+v (%v)", post1, err)
	}
	turn1, err := eng1.SubmitTurn(ctx, collabwire.SubmitTurnRequest{
		Permit: *post1.Run.ActiveTurn,
		Text:   "done before restart",
	})
	if err != nil {
		t.Fatalf("turn1: %v", err)
	}

	orgRoot, err := eng1.CreateOrgNode(ctx, collabwire.CreateOrgNodeRequest{Name: "Root Org", Kind: collabwire.OrgNodeKindOrganization})
	if err != nil {
		t.Fatalf("CreateOrgNode(root): %v", err)
	}
	orgTeam, err := eng1.CreateOrgNode(ctx, collabwire.CreateOrgNodeRequest{Name: "Team A", Kind: collabwire.OrgNodeKindTeam})
	if err != nil {
		t.Fatalf("CreateOrgNode(team): %v", err)
	}
	edge1, err := eng1.AddReportingEdge(ctx, collabwire.AddReportingEdgeRequest{
		ChildNodeID: orgTeam.ID, ParentNodeID: orgRoot.ID, Kind: collabwire.OrgEdgeKindReporting, CycleID: "2026-Q4",
	})
	if err != nil {
		t.Fatalf("AddReportingEdge(1): %v", err)
	}
	obj1, err := eng1.CreateObjective(ctx, collabwire.CreateObjectiveRequest{
		OrgNodeID: orgTeam.ID, CycleID: "2026-Q4", Title: "Ship Phase 1",
	})
	if err != nil {
		t.Fatalf("CreateObjective(1): %v", err)
	}
	kr1, err := eng1.UpsertKeyResult(ctx, collabwire.UpsertKeyResultRequest{
		ObjectiveID: obj1.ID, Title: "Zero duplicate IDs", Unit: "count",
	})
	if err != nil {
		t.Fatalf("UpsertKeyResult(1): %v", err)
	}
	wlink1, _, err := eng1.LinkTodo(ctx, collabwire.LinkTodoRequest{
		TodoID: "todo_restart_1", GroupID: g.ID, OrgNodeID: orgTeam.ID, KeyResultID: kr1.ID,
	})
	if err != nil {
		t.Fatalf("LinkTodo(1): %v", err)
	}

	beforeIDs := []string{
		string(g.ID), string(post1.Message.ID), string(post1.Run.ID), string(post1.Run.ActiveTurn.TurnID),
		string(turn1.Message.ID), string(orgRoot.ID), string(orgTeam.ID), string(edge1.ID),
		string(obj1.ID), string(kr1.ID), string(wlink1.ID),
	}
	var maxBefore uint64
	for _, id := range beforeIDs {
		if n := seqSuffix(t, id); n > maxBefore {
			maxBefore = n
		}
	}

	// First restart: directly reload persisted snapshot (carrying seq_high_water).
	store2, err := collab.NewFileStore(snapPath)
	if err != nil {
		t.Fatalf("NewFileStore(2): %v", err)
	}
	if store2.SeqHighWater() < maxBefore {
		t.Fatalf("expected SeqHighWater >= %d, got %d", maxBefore, store2.SeqHighWater())
	}
	eng2 := collab.NewEngine(store2, collab.WithClock(clock.Now))

	clock.Advance(time.Second)
	post2, err := eng2.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "@p_coder second run after restart",
	})
	if err != nil || post2.Run == nil || post2.Run.ActiveTurn == nil {
		t.Fatalf("post2: %+v (%v)", post2, err)
	}
	orgTeam2, err := eng2.CreateOrgNode(ctx, collabwire.CreateOrgNodeRequest{Name: "Team B", Kind: collabwire.OrgNodeKindTeam})
	if err != nil {
		t.Fatalf("CreateOrgNode(team2): %v", err)
	}
	edge2, err := eng2.AddReportingEdge(ctx, collabwire.AddReportingEdgeRequest{
		ChildNodeID: orgTeam2.ID, ParentNodeID: orgRoot.ID, Kind: collabwire.OrgEdgeKindReporting, CycleID: "2026-Q4",
	})
	if err != nil {
		t.Fatalf("AddReportingEdge(2): %v", err)
	}

	// Verify every newly generated ID is strictly greater than maxBefore and nothing was overwritten.
	afterIDs := []string{
		string(post2.Message.ID), string(post2.Run.ID), string(post2.Run.ActiveTurn.TurnID),
		string(orgTeam2.ID), string(edge2.ID),
	}
	var maxAfter uint64
	for _, id := range afterIDs {
		n := seqSuffix(t, id)
		if n <= maxBefore {
			t.Fatalf("post-restart ID %q (seq=%d) collided with or fell below pre-restart high water %d", id, n, maxBefore)
		}
		if n > maxAfter {
			maxAfter = n
		}
	}
	if oldRun, err := eng2.GetRun(ctx, post1.Run.ID); err != nil || oldRun.Status != collabwire.GroupRunStatusConverged {
		t.Fatalf("expected pre-restart run %s preserved, got %+v (%v)", post1.Run.ID, oldRun, err)
	}
	if nodes, err := eng2.ListOrgNodes(ctx); err != nil || len(nodes) != 3 {
		t.Fatalf("expected all 3 org nodes preserved without overwrite, got %d (%v)", len(nodes), err)
	}
	if edges, err := eng2.ListReportingHistory(ctx, "2026-Q4", false); err != nil || len(edges) != 2 {
		t.Fatalf("expected both reporting edges preserved, got %d (%v)", len(edges), err)
	}
	msgs, _, _, err := eng2.ListGroupMessages(ctx, g.ID, 0, 0, 50)
	if err != nil || len(msgs) != 3 {
		t.Fatalf("expected 3 messages preserved, got %d (%v)", len(msgs), err)
	}
	seenMsgIDs := map[collabwire.GroupMessageID]bool{}
	for _, m := range msgs {
		if seenMsgIDs[m.ID] {
			t.Fatalf("duplicate message ID %s found in group log", m.ID)
		}
		seenMsgIDs[m.ID] = true
	}

	// Second restart: strip seq_high_water from JSON on disk to verify fallback scanning of existing entity IDs.
	rawSnap, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var snapObj map[string]any
	if err := json.Unmarshal(rawSnap, &snapObj); err != nil {
		t.Fatalf("decode raw snapshot: %v", err)
	}
	delete(snapObj, "seq_high_water")
	stripped, err := json.Marshal(snapObj)
	if err != nil {
		t.Fatalf("marshal stripped snapshot: %v", err)
	}
	if err := os.WriteFile(snapPath, stripped, 0o600); err != nil {
		t.Fatalf("write stripped snapshot: %v", err)
	}

	store3, err := collab.NewFileStore(snapPath)
	if err != nil {
		t.Fatalf("NewFileStore(3): %v", err)
	}
	if store3.SeqHighWater() < maxAfter {
		t.Fatalf("expected legacy snapshot scan to seed SeqHighWater >= %d, got %d", maxAfter, store3.SeqHighWater())
	}
	eng3 := collab.NewEngine(store3, collab.WithClock(clock.Now))
	clock.Advance(time.Second)
	post3, err := eng3.PostMessage(ctx, collabwire.PostMessageRequest{
		GroupID:  g.ID,
		SenderID: "p_owner",
		Text:     "plain note after legacy-format reload",
	})
	if err != nil {
		t.Fatalf("post3: %v", err)
	}
	if n := seqSuffix(t, string(post3.Message.ID)); n <= maxAfter {
		t.Fatalf("expected post3 message ID %q > %d", post3.Message.ID, maxAfter)
	}

	// AppendMessage must reject duplicate message IDs explicitly.
	if _, _, err := store3.AppendMessage(ctx, collabwire.GroupMessage{
		ID:         post1.Message.ID,
		GroupID:    g.ID,
		SenderID:   "p_owner",
		SenderName: "Owner",
		SenderKind: collabwire.ParticipantKindHuman,
		Kind:       collabwire.GroupMessageKindStatement,
		Text:       "forged duplicate message id",
		CreatedAt:  clock.Now(),
	}); !errors.Is(err, collab.ErrDuplicateEntity) {
		t.Fatalf("expected ErrDuplicateEntity for duplicate message ID %s, got %v", post1.Message.ID, err)
	}
}
