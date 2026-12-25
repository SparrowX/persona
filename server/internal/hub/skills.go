package hub

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// The assistant's skills live on the machine that runs it, in the user's ~/.persona/skills (docs/operations/hub-update.md "Moving
// skills out of the binary"): the hub asks that machine's node (skills.list) to show them and to tell the assistant what it has.

// skill is one skill as the node lists it (assistantskills.Skill). The wire record lives in
// hub/httpauth; this alias keeps the node decoding and the white-box tests on the same type.
type skill = httpauth.Skill

// machineSkills asks m's node for manager id's assistant's skills there: another manager's in its own directory (the
// connectors signed in there), the built-in's as ever (the node picks its directory).
func (h *Hub) machineSkills(ctx context.Context, m *Machine, id string) ([]skill, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var out struct {
		Skills []skill `json:"skills"`
	}
	params := map[string]any{}
	if id != assistantwire.AssistantID {
		if cwd := m.assistantCwdOf(id); cwd != "" {
			params["cwd"] = cwd
		}
	}
	if err := m.call(ctx, "skills.list", params, &out); err != nil {
		return nil, err
	}
	return out.Skills, nil
}

// serveSkills is the thin root forwarder kept for the white-box tests; GET /api/v1/skills is
// registered and answered by httpauth.ServeSkills behind h.skillsDeps.
func (h *Hub) serveSkills(w http.ResponseWriter, r *http.Request) {
	httpauth.ServeSkills(w, r, h.skillsDeps())
}

// skillsDeps binds the skills route to the root's manager resolution, local assistant machine and
// shared node-error mapping.
func (h *Hub) skillsDeps() httpauth.SkillsDeps {
	return httpauth.SkillsDeps{
		Owner: func(w http.ResponseWriter, r *http.Request) (string, bool) {
			return h.owner(w, r, h.byRequest)
		},
		AssistantMachine: func(id string) (httpauth.SkillsMachine, bool) {
			m := h.localMachine(h.assistantProfileOf(id).MachineID)
			if m == nil {
				return httpauth.SkillsMachine{}, false
			}
			return httpauth.SkillsMachine{
				ID:   m.cfg.ID,
				Name: m.name(),
				Skills: func(ctx context.Context, managerID string) ([]httpauth.Skill, error) {
					return h.machineSkills(ctx, m, managerID)
				},
			}, true
		},
		CallErr: callErr,
	}
}
