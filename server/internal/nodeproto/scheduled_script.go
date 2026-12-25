package nodeproto

// ScheduledScript promises bounded scheduled.script execution with separated
// stdout/stderr, a minimal environment without hub credentials, canonical
// working directory verification and strict exit_only / json_v1 output
// envelopes. Older and Windows nodes omit it and are refused before dispatch.
const ScheduledScript = "scheduled_script_v1"
