import { truncateToWidth, visibleWidth, wrapTextWithAnsi } from "@earendil-works/pi-tui";

export type Tone = "normal" | "muted" | "heading" | "accent" | "success" | "warning" | "error";
export type DetailLine = { text: string; tone?: Tone };
export type ListRow = { title: string; status?: string };

export const PANES = ["Alerts", "Investigations", "Change Requests"];

/** Data from alerts, plans, and remote output is never allowed to control the terminal. */
export { singleLine as plain } from "../shared/text";
import { singleLine as plain, terminalText } from "../shared/text";

export function statusTone(status: string): Tone {
  switch (status.toLowerCase()) {
    case "critical": case "error": case "failed": case "denied": case "rollback_failed": case "aborted": return "error";
    case "warning": case "warn": case "rollback_partial": case "pending": case "pending_approval": case "interrupted": case "uncertain": return "warning";
    case "approved": case "active": case "concluded": case "complete": case "completed": case "verified": return "success";
    case "running": case "drafted": return "accent";
    default: return "muted";
  }
}

type Frame = {
  width: number; height: number; pane: number; selection: number; scroll: number;
  proxy?: string; cluster?: string; activity: string; items: ListRow[]; details: DetailLine[];
  actions: Array<{ key: string; label: string }>;
  message?: string; prompt?: { label: string; value: string }; showLog: boolean; color: boolean;
};

/** Render a frame without changing state; each line stays within the terminal width. */
export function renderFrame(frame: Frame): { lines: string[]; scroll: number } {
  const { width, height } = frame;
  if (width < 60 || height < 12) return { lines: [truncateToWidth("oncall · enlarge the terminal (60 columns × 12 rows); q quits", width)], scroll: 0 };
  const codes: Record<Tone, string> = { normal: "", muted: "2", heading: "1;36", accent: "36", success: "32", warning: "33", error: "31" };
  const paint = (text: string, tone: Tone) => frame.color && codes[tone] ? `\x1b[${codes[tone]}m${text}\x1b[0m` : text;
  const bold = (text: string) => `\x1b[1m${text}\x1b[0m`;
  const pad = (text: string, size: number) => {
    const clipped = truncateToWidth(text, size);
    return clipped + " ".repeat(Math.max(0, size - visibleWidth(clipped)));
  };
  const tabs = PANES.map((name, index) => {
    const label = ` ${index + 1} ${width < 76 && index === 2 ? "Changes" : name} `;
    return index === frame.pane ? bold(paint(label, "accent")) : paint(label, "muted");
  }).join(" ");
  const leftWidth = Math.min(48, Math.floor(width * 0.35));
  const rightWidth = width - leftWidth - 3;
  const bodyHeight = height - 8;
  const top = Math.max(0, frame.selection - bodyHeight + 1);
  const right = frame.details.flatMap(({ text, tone = "normal" }) =>
    terminalText(text).replaceAll("\t", "\\t").split(/\r?\n/).flatMap((line) => (line ? wrapTextWithAnsi(line, rightWidth) : [""]).map((part) => paint(part, tone))),
  );
  const scroll = Math.max(0, Math.min(frame.scroll, Math.max(0, right.length - bodyHeight)));
  const position = right.length > bodyHeight ? ` ${scroll + 1}–${Math.min(scroll + bodyHeight, right.length)}/${right.length}` : "";
  const heading = `${pad(paint(` ${PANES[frame.pane]} · ${frame.items.length}`, "heading"), leftWidth)} ${paint("│", "muted")} ${pad(paint(`${frame.showLog ? "Operation log" : "Details"}${position}`, "heading"), rightWidth)}`;
  const context = [plain(frame.activity), plain(frame.proxy || "No proxy"), ...(frame.cluster ? [`cluster ${plain(frame.cluster)}`] : [])].join("  ·  ");
  const rule = paint("─".repeat(width), "muted");
  const lines = [truncateToWidth(` ${bold("oncall")}  ${tabs}`, width), truncateToWidth(` ${paint(context, "muted")}`, width), rule, heading];
  for (let row = 0; row < bodyHeight; row++) {
    const index = top + row;
    const item = frame.items[index];
    let left: string;
    if (!item) left = row === 0 ? paint("  No items", "muted") : "";
    else {
      const active = index === frame.selection;
      const marker = active ? paint("› ", "accent") : "  ";
      const badge = item.status ? paint(`[${plain(item.status)}]`, statusTone(item.status)) + " " : "";
      left = marker + badge + (active ? bold(plain(item.title)) : plain(item.title));
    }
    lines.push(`${pad(left, leftWidth)} ${paint("│", "muted")} ${pad(right[scroll + row] || "", rightWidth)}`);
  }
  lines.push(rule);
  const message = frame.prompt
    ? `${paint(plain(frame.prompt.label), "warning")}: ${plain(frame.prompt.value)}▏  ${paint("[Enter / Esc]", "muted")}`
    : paint(plain(frame.message || ""), frame.message?.startsWith("Error:") ? "error" : "muted");
  lines.push(truncateToWidth(` ${message}`, width));
  lines.push(truncateToWidth(" " + frame.actions.map(({ key, label }) => `${paint(plain(key), "accent")} ${plain(label)}`).join(paint("  ·  ", "muted")), width));
  const help = width < 82
    ? "1–3 tabs · ↑↓ · [] scroll · L logs · R refresh · S setup · q"
    : " Tab/1–3 panes · ↑↓/jk select · [ ] scroll · L logs · R refresh · S setup · q quit";
  lines.push(truncateToWidth(paint(help, "muted"), width));
  return { lines, scroll };
}
