package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/hub/machinecards"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

const kindSSH = "ssh"

// machineSSHRoutes is the white-box registration seam; the HTTP mechanics (bearer/source gate, decoding, response)
// live in hub/httpauth behind MachineDeps, while the probe/add core below stays in the root.
func (h *Hub) machineSSHRoutes(api *http.ServeMux) {
	httpauth.RegisterMachineSSHRoutes(api, h.machineDeps())
}

func (h *Hub) testMachineSSH(w http.ResponseWriter, r *http.Request, actor string) {
	var in devicewire.SSHProbeRequest
	if err := decodeJSONBody(w, r, &in, 4<<10); err != nil {
		writeBodyErr(w, err, err)
		return
	}
	if err := h.probeMachineSSH(r.Context(), in, machinecards.Slug(in.Host, ""), actor); err != nil {
		writeAddMachineErr(w, err)
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}

func (h *Hub) addSSHMachine(ctx context.Context, mc *MachineConfig, actor string) error {
	in := devicewire.SSHProbeRequest{Host: mc.SSHHost}
	if !in.ValidHost() {
		return sshProbeError(devicewire.SSHProbeInvalidHost)
	}
	mc.ID = strings.TrimSpace(mc.ID)
	if mc.ID == "" {
		mc.ID = machinecards.Slug(in.Host, "")
	}
	if h.isMachineRevoked(wireids.MachineID(mc.ID), "") {
		return refuseAdd(http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
	}
	if !adminMachineID.MatchString(mc.ID) {
		return refuseAdd(http.StatusBadRequest, "invalid_id", i18n.Err("hub-admin_machines.invalid_id"))
	}
	mc.Name = strings.TrimSpace(mc.Name)
	if mc.Name == "" && len(in.Host) <= maxMachineName {
		mc.Name = in.Host
	}
	if err := checkMachineName(mc.Name); err != nil {
		return err
	}
	// A test is never permission to skip the probe on a later add, including a direct API call.
	if err := h.probeMachineSSH(ctx, in, mc.ID, actor); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.addMachine(mc, actor); err != nil {
		return err
	}
	h.machineAudit(ctx, mc.ID, "ssh_add", actor, nil)
	return nil
}

func (h *Hub) probeMachineSSH(ctx context.Context, in devicewire.SSHProbeRequest, id, actor string) error {
	if !in.ValidHost() {
		return sshProbeError(devicewire.SSHProbeInvalidHost)
	}
	// The built-in manager is on the hub machine and owns a new SSH entry. Use its SSH account and configuration
	// for the probe too. An older or disconnected manager must not turn a failed probe into a saved computer.
	var outcome devicewire.SSHProbeOutcome
	if owner := h.devicesOwner(); h.managerCan(owner, devicewire.SSHProbeCapability) {
		probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		reply, err := buswire.Call(probeCtx, h.managerCaller(owner), devicewire.SSHProbeMethod, in)
		switch {
		case probeCtx.Err() != nil:
			outcome = devicewire.SSHProbeTimeout
		case err == nil:
			outcome = reply.Outcome
		}
		cancel()
	}
	failure := sshProbeError(outcome)
	result := string(devicewire.SSHProbeOK)
	if failure != nil {
		result = failure.code
	}
	detail, _ := json.Marshal(map[string]string{"result": result})
	h.machineAudit(ctx, id, "ssh_test", actor, detail)
	if failure != nil {
		return failure
	}
	return nil
}

func sshProbeError(outcome devicewire.SSHProbeOutcome) *addMachineError {
	status := http.StatusBadGateway
	switch outcome {
	case devicewire.SSHProbeOK:
		return nil
	case devicewire.SSHProbeInvalidHost:
		status = http.StatusBadRequest
	case devicewire.SSHProbeTimeout:
		status = http.StatusGatewayTimeout
	case devicewire.SSHProbeMissing:
		status = http.StatusServiceUnavailable
	case devicewire.SSHProbeHostKey, devicewire.SSHProbeAuthentication, devicewire.SSHProbeResolve,
		devicewire.SSHProbeRefused, devicewire.SSHProbeUnreachable, devicewire.SSHProbeFailed:
	default:
		status, outcome = http.StatusServiceUnavailable, "ssh_unavailable"
	}
	code := string(outcome)
	return refuseAdd(status, code, i18n.Err("hub-machines_ssh."+code))
}
