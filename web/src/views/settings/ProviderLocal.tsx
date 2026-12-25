// Settings › Model providers › "This computer's CLI" (docs/integrations/launchers.md "This computer's CLI"): a program on
// the computer that signs in by itself. No gateway, key or proxy. The logic is lib/local-launcher.ts; ProviderWizard
// holds the form and sends it.
import { useState } from "react";
import { localProblems, type LocalForm, type RegisterFrom } from "../../lib/local-launcher";
import { choosable, type Share } from "../../lib/provider-scope";
import type { ProviderView } from "../../lib/providers";
import { useStore } from "../../lib/store";
import { ChoiceRows, Disclosure, Labelled, MachineChecks, SecretField, TextField } from "./ProviderFields";
import { t } from "../../i18n";

export function ProviderLocal({ form, setForm, old, from }: {
  form: LocalForm;
  setForm: React.Dispatch<React.SetStateAction<LocalForm>>;
  /** The registration being edited; null for a new one. */
  old: ProviderView | null;
  /** The launcher found on a computer that is being registered, which keeps its name. */
  from: RegisterFrom | null;
}) {
  const machines = useStore((s) => s.machines);
  const [notes, setNotes] = useState(false);
  const problems = localProblems(form, old);
  const set = <K extends keyof LocalForm>(k: K) => (v: LocalForm[K]) => setForm((x) => ({ ...x, [k]: v }));
  const name = (id: string) => machines.find((m) => m.id === id)?.name || id;
  const toggle = (id: string) => setForm((x) => ({ ...x, machines: x.machines.includes(id) ? x.machines.filter((y) => y !== id) : [...x.machines, id] }));
  const chosen = choosable(machines, form.machines);
  // a stored "no computers" (set through the API) stays choosable, so an edit does not move it
  const shares: Share[] = old?.share === "none" ? ["all", "selected", "none"] : ["all", "selected"];
  const shareText: Record<Share, { label: string; hint: string }> = {
    all: { label: t("settings-providerscope.share_all"), hint: t("settings-providerscope.share_all_hint") },
    selected: { label: t("settings-providerscope.share_selected"), hint: t("settings-providerscope.share_selected_hint") },
    none: { label: t("settings-providerscope.share_none"), hint: t("settings-providerlocal.share_none_hint") },
  };
  const hadEnv = !!old?.has_env;
  const fixedName = !!old || !!from;
  // a shell's launcher is likely no file: what the program must be is said by the field, not folded away
  const fromShell = !!from?.shell;
  return (
    <div className="flex flex-col gap-3">
      <p className="text-meta leading-relaxed text-ink-2">{t("settings-providerlocal.intro")}</p>
      <TextField label={t("settings-providerlocal.name")} value={form.name} onChange={set("name")} mono disabled={fixedName} placeholder="mycc"
        error={form.name ? problems.name || undefined : undefined} hint={fixedName ? t("settings-providerlocal.name_fixed") : t("settings-providerlocal.name_hint")} />
      <TextField label={t("settings-providerlocal.display_name")} value={form.display_name} onChange={set("display_name")} placeholder={form.name.trim()} error={problems.display_name || undefined} />
      <div className="flex flex-col gap-1">
        <TextField label={t("settings-providerlocal.program")} value={form.program} onChange={set("program")} mono placeholder="claude" error={problems.program || undefined} hint={t("settings-providerlocal.program_hint")} />
        {fromShell && <p className="text-submeta leading-relaxed text-ink-2">{t("settings-providerlocal.note_file")}</p>}
      </div>
      <Disclosure title={t("settings-providerlocal.notes")} open={notes} onToggle={() => setNotes((o) => !o)}>
        {!fromShell && <p className="text-submeta leading-relaxed text-ink-2">{t("settings-providerlocal.note_file")}</p>}
        <p className="text-submeta leading-relaxed text-ink-2">{t("settings-providerlocal.note_settings")}</p>
      </Disclosure>
      <TextField label={t("settings-providerlocal.args")} value={form.args} onChange={set("args")} mono placeholder={t("settings-providerlocal.args_placeholder")} error={problems.args || undefined} hint={t("settings-providerlocal.args_hint")} />
      <SecretField
        label={t("settings-providerlocal.env")}
        multiline
        value={form.env}
        onChange={(v) => setForm((x) => ({ ...x, env: v, env_touched: true }))}
        placeholder={hadEnv && !form.env_touched ? t("settings-providerwizard.env_set") : "NAME=value"}
        error={problems.env || undefined}
        hint={
          hadEnv && !form.env_touched ? (
            <button type="button" onClick={() => setForm((x) => ({ ...x, env: "", env_touched: true }))} className="touch-hit text-red hover:underline">
              {t("settings-providerwizard.env_clear")}
            </button>
          ) : hadEnv && !form.env.trim() ? (
            t("settings-providerwizard.env_cleared")
          ) : (
            t("settings-providerlocal.env_hint")
          )
        }
      />
      <TextField label={t("settings-providerlocal.model")} value={form.model} onChange={set("model")} mono hint={t("settings-providerlocal.model_hint")} />
      <Labelled label={t("settings-providerlocal.computers")} hint={t("settings-providerlocal.computers_hint")}>
        <ChoiceRows label={t("settings-providerlocal.computers")} options={shares.map((v) => shareText[v])} at={shares.indexOf(form.share as Share)} onPick={(i) => set("share")(shares[i]!)} />
      </Labelled>
      {form.share === "selected" && (chosen.length
        ? <MachineChecks ids={chosen} label={t("settings-providerscope.machines")} checked={form.machines} name={name} onToggle={toggle} />
        : <p className="rounded-card bg-inset px-3 py-4 text-center text-submeta text-ink-3 shadow-hairline">{t("settings-providerscope.no_machines")}</p>)}
      {problems.share && <p role="alert" className="text-submeta text-red">{problems.share}</p>}
    </div>
  );
}
