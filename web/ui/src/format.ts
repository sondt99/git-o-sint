import type { Confidence, Provenance } from "./types";

const ZERO_DATE = "0001-01-01";

export function day(value: string | undefined): string {
  if (!value || value.startsWith(ZERO_DATE)) return "";
  return value.slice(0, 10);
}

export function num(value: number | undefined): string {
  return (value ?? 0).toLocaleString("en-US");
}

export function escapeHtml(value: unknown): string {
  return String(value ?? "").replace(
    /[&<>"']/g,
    (c) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c] ?? c,
  );
}

/**
 * Returns a URL only if it is plain http or https, otherwise null.
 *
 * Every link in a report is built from text the scanned account controls: its
 * website field, its social links, its repository names. Escaping that text
 * for HTML is not enough, because `javascript:...` contains nothing that
 * needs escaping and still runs when clicked. A profile is adversarial input
 * to this tool, so a link is rendered only when its scheme is known to be
 * inert, and everything else is shown as plain text.
 */
export function safeUrl(raw: string | undefined): string | null {
  const value = (raw ?? "").trim();
  if (!value) return null;
  const candidate = /^[a-z][a-z0-9+.-]*:/i.test(value) ? value : `https://${value}`;
  try {
    const url = new URL(candidate);
    if (url.protocol !== "http:" && url.protocol !== "https:") return null;
    if (!url.hostname.includes(".")) return null;
    return url.href;
  } catch {
    return null;
  }
}

export function confidenceOf(prov: Provenance | undefined): Confidence {
  return prov?.confidence === "inferred" ? "inferred" : "verified";
}

export function repoPath(url: string | undefined): string {
  return (url ?? "").replace(/^https?:\/\/github\.com\//, "");
}

export function subject(message: string | undefined): string {
  return (message ?? "").split("\n", 1)[0]?.trim() ?? "";
}

export function duration(from: string, to: string): string {
  const ms = new Date(to).getTime() - new Date(from).getTime();
  if (!Number.isFinite(ms) || ms <= 0) return "";
  if (ms < 1000) return "under a second";
  const s = ms / 1000;
  if (s < 60) return `${Math.round(s)} seconds`;
  const minutes = Math.floor(s / 60);
  const rest = Math.round(s % 60);
  return rest ? `${minutes} min ${rest} s` : `${minutes} min`;
}

export function clock(seconds: number): string {
  const m = Math.floor(seconds / 60);
  const s = seconds % 60;
  return `${m}:${String(s).padStart(2, "0")}`;
}

export function uniq(values: string[]): string[] {
  return [...new Set(values)];
}
