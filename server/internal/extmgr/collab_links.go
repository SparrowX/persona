package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/collabport"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

var errCollabLinkMissing = i18n.Err("hub-collab.link_missing")

// How the manager's interaction records say that a card waits for its answer, or has one.
const (
	interactionPending  = "pending"
	interactionResolved = "resolved"
)

// linkCollabResolution is the owner's confirmation of what a roundtable's result links to (#18605, decision 4): todos
// and one decision card. It replaces the links. A target that is not linked yet must exist; one that is may have been
// deleted since, and stays until the owner takes it off.
func (h *Manager) linkCollabResolution(w http.ResponseWriter, r *http.Request, eng collabport.Engine) {
	var in struct {
		TodoIDs []wireids.TodoID      `json:"todo_ids"`
		CardRef wireids.InteractionID `json:"decision_card_ref"`
	}
	if !decodeCollabBody(w, r, &in) {
		return
	}
	if len(in.TodoIDs) > collabwire.MaxLinkedTodos || len(in.CardRef) > collabwire.MaxCardRefRunes {
		writeErr(w, http.StatusBadRequest, errCollabValue)
		return
	}
	ctx := r.Context()
	groupID, runID := collabwire.GroupID(r.PathValue("id")), collabwire.GroupRunID(r.PathValue("run"))
	run, err := eng.GetRun(ctx, runID)
	if err != nil || run.GroupID != groupID {
		h.writeCollabErr(w, collabport.ErrNotFound)
		return
	}
	if run.Resolution == nil {
		h.writeCollabErr(w, collabport.ErrInvalidTransition)
		return
	}
	for _, id := range in.TodoIDs {
		if slices.Contains(run.Resolution.LinkedTodoIds, id) {
			continue
		}
		if err := h.collabTodoExists(ctx, id); err != nil {
			h.writeCollabLinkErr(w, err)
			return
		}
	}
	if in.CardRef != "" && in.CardRef != run.Resolution.DecisionCardRef {
		if err := h.collabCardExists(ctx, in.CardRef); err != nil {
			h.writeCollabLinkErr(w, err)
			return
		}
	}
	run, err = eng.LinkResolution(ctx, collabwire.LinkResolutionRequest{GroupID: groupID, RunID: runID, ActorID: collabOwnerID,
		TodoIDs: in.TodoIDs, DecisionCardRef: in.CardRef})
	if err != nil {
		h.writeCollabErr(w, err)
		return
	}
	writeJSON(w, collabwire.RoundtableResult{Run: run})
}

// writeCollabLinkErr tells a target that does not exist from one that could not be looked up. Neither links anything.
func (h *Manager) writeCollabLinkErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errCollabLinkMissing) {
		writeErrCode(w, http.StatusBadRequest, "link_missing", errCollabLinkMissing)
		return
	}
	h.logf("collab: looking up a link target: %v", err)
	writeErrCode(w, http.StatusServiceUnavailable, "collab_unavailable", errCollabUnavailable)
}

// collabTodoExists asks the assistant for the todo as the owner. Only its own 404 means there is none.
func (h *Manager) collabTodoExists(ctx context.Context, id wireids.TodoID) error {
	if id == "" {
		return errCollabLinkMissing
	}
	var res assistantwire.HTTPResponse
	if err := h.callAssistant(ctx, assistantwire.MethodHTTP, assistantwire.HTTPRequest{Method: http.MethodGet,
		Path:   "/api/v1/todos/" + url.PathEscape(string(id)),
		Header: map[string][]string{assistantwire.RoleHeader: {roleFull}}}, &res); err != nil {
		return err
	}
	switch res.Status {
	case http.StatusOK:
	case http.StatusNotFound:
		return errCollabLinkMissing
	default:
		return fmt.Errorf("todo lookup answered %d", res.Status)
	}
	var body struct {
		Todo struct {
			ID wireids.TodoID `json:"id"`
		} `json:"todo"`
	}
	if err := json.Unmarshal(res.Body, &body); err != nil {
		return err
	}
	if body.Todo.ID != id {
		return errCollabLinkMissing // a prefix or an alias is not the id that would be saved
	}
	return nil
}

// collabCardExists looks for the question card in the manager's own records, open or answered. Permissions, a group's
// own send approvals, other private cards, and cards that were withdrawn or expired are not decisions to link to.
// An open card past its time is expired, though the sweep that records it may not have run yet.
func (h *Manager) collabCardExists(ctx context.Context, id wireids.InteractionID) error {
	store, ok := h.store.(nodeSentInteractionStore)
	if !ok {
		return errors.New("no interaction records in this store")
	}
	rec, err := store.InteractionRecord(ctx, string(id))
	if err != nil {
		return err
	}
	if rec == nil || rec.Interaction.Kind != proto.IxQuestion || rec.Interaction.Private {
		return errCollabLinkMissing
	}
	switch due := rec.Interaction.ExpiresAt; {
	case rec.Status == interactionResolved:
		return nil
	case rec.Status == interactionPending && (due.IsZero() || time.Now().Before(due)):
		return nil
	default:
		return errCollabLinkMissing
	}
}
