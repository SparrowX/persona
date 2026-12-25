// A launcher that is the computer's own CLI (docs/integrations/launchers.md "This computer's CLI"): the program signs in
// and reaches its gateway by itself, so the form holds no gateway, key or proxy. The form, its checks (the hub's,
// assistant/models/models_launchers_local.go, said earlier) and the POST / PUT body. Pure: views/settings/ProviderLocal.tsx
// renders it.
import { displayNameProblem, launcherNameProblem } from "./launcher-presets";
import { newScope, scopeBody, scopeProblem, type Share } from "./provider-scope";
import { envProblem, type ProviderView } from "./providers";
import type { Machine } from "./types";
import { t } from "../i18n";

export interface LocalForm {
  name: string;
  display_name: string;
  /** The file it runs; "" is claude. */
  program: string;
  args: string;
  /** NAME=value a line; only sent when touched (a stored one is never shown). */
  env: string;
  env_touched: boolean;
  model: string;
  /** "" until the owner chooses: there is no default, a guess would run the program on the wrong computer. */
  share: "" | Share;
  machines: string[];
}

export function newLocalForm(): LocalForm {
  return { name: "", display_name: "", program: "", args: "", env: "", env_touched: false, model: "", share: "", machines: [] };
}

export function localFormFromView(v: ProviderView): LocalForm {
  return {
    ...newLocalForm(),
    name: v.name,
    display_name: v.display_name ?? "",
    program: v.program ?? "",
    args: (v.args ?? []).join(" "),
    model: v.model ?? "",
    share: v.share ?? "",
    machines: v.share === "selected" ? [...(v.scope_machines ?? [])] : [],
  };
}

/** A launcher found on the computers, as the list has it. */
export interface FoundLauncher {
  name: string;
  source: string;
  agent?: string;
  hidden?: boolean;
  machines?: string[];
}

/** What registering a found launcher starts from: its name, which it keeps, and the computers that have it. */
export interface RegisterFrom {
  name: string;
  machines: string[];
  /** Found in a shell rc file: likely a function or alias, which is not a file the program field can name. */
  shell: boolean;
}

/** The program starts as the name: left empty it would run plain claude in the launcher's place. */
export const localFormFromLauncher = (from: RegisterFrom): LocalForm => ({ ...newLocalForm(), name: from.name, program: from.name, share: "selected", machines: [...from.machines] });

/** A found launcher that can be registered under its own name: a shell rc file's or a PATH script's Claude Code one.
 *  A hidden one is restored first, and a name the hub would refuse cannot be kept. */
export function registrable(l: FoundLauncher): boolean {
  return (l.source === "zshrc" || l.source === "path") && !l.hidden && (!l.agent || l.agent === "claude") && !!l.machines?.length && !launcherNameProblem(l.name);
}

/** One program, not a command line: a name on PATH, an absolute path (a Windows one too) or a "~/" path. */
export function programProblem(raw: string): string {
  const p = raw.trim();
  const ok = !/[\n\r\0]/.test(p) && (!p || p.startsWith("/") || p.startsWith("~/") || /^.:[\\/]./.test(p) || !/[\\/]/.test(p));
  return ok ? "" : t("lib-local-launcher.program_invalid");
}

export type LocalField = "name" | "display_name" | "program" | "args" | "env" | "share";

/** The arguments as typed; untouched ones are the stored list, where one may hold a space. */
function argsOf(f: LocalForm, old: ProviderView | null): string[] {
  const stored = old?.args ?? [];
  return f.args === stored.join(" ") ? stored : f.args.split(/\s+/).filter(Boolean);
}

/** What is wrong with each field ("" when fine). */
export function localProblems(f: LocalForm, old: ProviderView | null = null): Record<LocalField, string> {
  const dash = argsOf(f, old).some((a) => !a.startsWith("-"));
  return {
    name: f.name.trim() ? launcherNameProblem(f.name) : t("lib-local-launcher.name_required"),
    display_name: displayNameProblem(f.display_name),
    program: programProblem(f.program),
    args: dash ? t("lib-providers.args_dash") : "",
    env: f.env_touched ? envProblem(f.env) : "",
    share: !f.share ? t("lib-local-launcher.pick_scope") : scopeProblem({ ...newScope(), share: f.share, machines: f.machines }),
  };
}

export const localProblem = (f: LocalForm, old: ProviderView | null = null): string => Object.values(localProblems(f, old)).find(Boolean) ?? "";

/** The model fields a PUT replaces that this form does not show: sent back so an edit keeps what is stored. */
const KEPT = ["small_model", "subagent_model", "custom_model", "custom_model_name", "custom_model_description"] as const;

/** POST / PUT /api/v1/launchers' body for a local launcher: only its own fields, never a gateway's. A new one always
 *  names its computers; a PUT sends the scope only when it changed. */
export function localBody(f: LocalForm, old: ProviderView | null): Record<string, unknown> {
  const body: Record<string, unknown> = {
    name: f.name.trim(),
    kind: "launcher",
    local: true,
    display_name: f.display_name.trim(),
    program: f.program.trim(),
    model: f.model.trim(),
    args: argsOf(f, old),
  };
  if (f.env_touched && (old || f.env.trim())) body.env = f.env.replace(/\s+$/, "");
  const scope = { ...newScope(), share: f.share || "selected", machines: f.machines };
  if (!old) {
    body.share = scope.share;
    if (scope.share === "selected") body.scope_machines = f.machines;
    return body;
  }
  for (const k of KEPT) if (old[k]) body[k] = old[k];
  const none: Machine[] = [];
  return { ...body, ...scopeBody({ ...scope, delivery: old.delivery ?? "on_demand", own_service: old.own_service ?? "skip" }, old, none) };
}

/** The computers a registered one runs on, for a test: the online ones in its scope. */
export function localMachines(v: ProviderView, machines: Pick<Machine, "id" | "online" | "trust">[]): string[] {
  if (v.share === "none") return [];
  return machines.filter((m) => m.online && (v.share === "selected" ? v.scope_machines?.includes(m.id) : m.trust !== "pending")).map((m) => m.id);
}
