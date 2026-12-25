// A page opened over plain HTTP, for copy tests: no navigator.clipboard, and execCommand("copy") takes what is selected.
import { vi } from "vitest";

/** Removes the async clipboard and records what execCommand copies; `restore` puts both back. */
export function plainHTTPClipboard(): { copied: string[]; restore: () => void } {
  const copied: string[] = [];
  const clipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  const exec = Object.getOwnPropertyDescriptor(document, "execCommand");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: vi.fn((command: string) => {
      if (command !== "copy") return false;
      const field = document.body.lastElementChild as HTMLTextAreaElement;
      field.focus(); // a browser's select() focuses the field; jsdom's does not
      copied.push(field.value.slice(field.selectionStart, field.selectionEnd));
      return true;
    }),
  });
  const put = (target: object, key: string, was: PropertyDescriptor | undefined) => {
    if (was) Object.defineProperty(target, key, was);
    else Reflect.deleteProperty(target, key);
  };
  return { copied, restore: () => { put(navigator, "clipboard", clipboard); put(document, "execCommand", exec); } };
}
