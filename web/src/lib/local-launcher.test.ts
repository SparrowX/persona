// The checks and the body of a launcher that is the computer's own CLI (#4406), as the hub judges them.
import { describe, expect, it } from "vitest";
import { localBody, localMachines, localProblems, newLocalForm, programProblem, registrable } from "./local-launcher";
import type { ProviderView } from "./providers";

describe("local launcher", () => {
  it("takes a file as the program, not a command line with a path", () => {
    for (const ok of ["", "claude", "/usr/local/bin/mycc", "~/bin/mycc", "C:\\tools\\mycc.exe"]) expect(programProblem(ok), ok).toBe("");
    for (const bad of ["bin/mycc", "./mycc", "mycc --settings /tmp/a.json", "a\nb"]) expect(programProblem(bad), bad).not.toBe("");
  });

  it("needs a name, computers and dashed arguments", () => {
    const p = localProblems({ ...newLocalForm(), args: "run" });
    expect([!!p.name, !!p.share, !!p.args]).toEqual([true, true, true]);
    expect(Object.values(localProblems({ ...newLocalForm(), name: "mycc", share: "all" })).join("")).toBe("");
  });

  it("registers only a Claude Code launcher found in an rc file or on PATH, under a name the hub takes", () => {
    const found = { name: "mycc", source: "zshrc", machines: ["desk"] };
    expect(registrable(found)).toBe(true);
    expect(registrable({ ...found, source: "path", agent: "claude" })).toBe(true);
    for (const no of [{ agent: "codex" }, { source: "persona" }, { source: "builtin" }, { hidden: true }, { name: "my.cc" }, { name: "claude" }, { machines: [] }]) {
      expect(registrable({ ...found, ...no }), JSON.stringify(no)).toBe(false);
    }
  });

  it("sends the scope on an edit only when it changed", () => {
    const old: ProviderView = { name: "mycc", local: true, share: "selected", scope_machines: ["desk"] };
    const form = { ...newLocalForm(), name: "mycc", share: "selected" as const, machines: ["desk"] };
    expect(localBody(form, old)).not.toHaveProperty("scope_machines");
    expect(localBody({ ...form, machines: ["desk", "box"] }, old)).toMatchObject({ scope_machines: ["desk", "box"] });
    expect(localBody({ ...form, share: "all" }, old)).toMatchObject({ share: "all", scope_machines: [] });
    expect(localBody({ ...form, env_touched: true }, old)).toMatchObject({ env: "" });
  });

  it("tests on the online computers in its scope", () => {
    const machines = [{ id: "desk", online: true }, { id: "box", online: false }, { id: "new", online: true, trust: "pending" as const }];
    expect(localMachines({ name: "mycc", share: "all" }, machines)).toEqual(["desk"]);
    expect(localMachines({ name: "mycc", share: "selected", scope_machines: ["box", "new"] }, machines)).toEqual(["new"]);
    expect(localMachines({ name: "mycc", share: "none" }, machines)).toEqual([]);
  });
});
