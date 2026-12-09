import { stripVTControlCharacters } from "node:util";

// Remove terminal instructions and invisible text-direction/format characters.
export function terminalText(value: unknown): string {
  return stripVTControlCharacters(String(value)).replace(/[\x00-\x08\x0b-\x1f\x7f-\x9f\p{Cf}\u2028\u2029]/gu, "");
}

export function singleLine(value: unknown): string {
  return terminalText(value).replaceAll("\n", "\\n").replaceAll("\t", "\\t");
}

/** Reject hidden controls in reviewed plans instead of silently changing commands. */
export function requireVisibleText(value: unknown): void {
  if (typeof value === "string") {
    if (terminalText(value) !== value) throw new Error("change request contains terminal controls or invisible formatting characters");
  } else if (value && typeof value === "object") {
    for (const [key, item] of Object.entries(value)) { requireVisibleText(key); requireVisibleText(item); }
  }
}
