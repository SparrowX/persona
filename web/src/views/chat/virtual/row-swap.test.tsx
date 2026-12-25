// @vitest-environment jsdom
import { act, Suspense, use } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it } from "vitest";
import { useRowSwap, type RowSwap } from "./row-swap";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root, scroller: HTMLElement, swap: RowSwap;

function Rows({ kind, wait }: { kind: string; wait?: Promise<void> }) {
  if (wait) use(wait);
  useRowSwap(scroller, swap);
  return <div data-kind={kind}>rows</div>;
}
const draw = (rows: React.ReactNode) => act(async () => root.render(rows));
const kinds = () => [...scroller.querySelectorAll<HTMLElement>("[data-kind]")].map((el) => el.dataset.kind);

beforeEach(() => {
  swap = {};
  scroller = document.createElement("div");
  // Safari's engine: rows taken out are laid out at once, and with none left there is nothing to scroll.
  const take = scroller.removeChild.bind(scroller);
  scroller.removeChild = (row) => {
    const out = take(row);
    if (!scroller.childElementCount) scroller.scrollTop = 0;
    return out;
  };
  root = createRoot(scroller);
});
afterEach(() => act(async () => root.unmount()));

it("keeps the scroll while whole rows give way to a window", async () => {
  await draw(<Rows key="whole" kind="whole" />);
  scroller.scrollTop = 900;
  await draw(<Rows key="window" kind="window" />);
  expect(kinds()).toEqual(["window"]);
  expect(scroller.scrollTop).toBe(900);
});

it("keeps it over the fallback drawn while the window's code loads", async () => {
  await draw(<Rows key="whole" kind="whole" />);
  scroller.scrollTop = 900;
  let loaded = () => {};
  const wait = new Promise<void>((resolve) => { loaded = resolve; });
  await draw(<Suspense key="window" fallback={<Rows kind="fallback" />}><Rows kind="window" wait={wait} /></Suspense>);
  expect(kinds()).toEqual(["fallback"]);
  expect(scroller.scrollTop).toBe(900);
  await act(async () => loaded());
  expect(kinds()).toEqual(["window"]);
  expect(scroller.scrollTop).toBe(900);
});

it("leaves rows drawn later alone", async () => {
  await draw(<Rows key="whole" kind="whole" />);
  scroller.scrollTop = 900;
  await draw(null);
  await draw(<Rows key="window" kind="window" />);
  expect(scroller.scrollTop).toBe(0);
});
