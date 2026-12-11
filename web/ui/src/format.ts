import type { Confidence, Provenance } from "./types";

const ZERO_DATE = "0001-01-01";

export function day(value: string | undefined): string {
  if (!value || value.startsWith(ZERO_DATE)) return "";
  return value.slice(0, 10);
}

/**
 * A count, grouped in thousands. Its result is written into markup as it is,
 * so it must come out as digits whatever it is handed: a report that did not
 * come through the server could carry text where a number belongs, and that
 * text used to be returned untouched.
 */
export function num(value: number | undefined): string {
  const n = Number(value ?? 0);
  return Number.isFinite(n) ? n.toLocaleString("en-US") : "0";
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

/**
 * How sure the report is of a record. Only a record that says "verified" is
 * shown as stated by GitHub. One that says nothing, or something this page
 * does not know, is shown as inferred: a fact drawn as a guess costs the
 * reader a second look, and a guess drawn as a fact misleads them.
 */
export function confidenceOf(prov: Provenance | undefined): Confidence {
  return prov?.confidence === "verified" ? "verified" : "inferred";
}

export function repoPath(url: string | undefined): string {
  return (url ?? "").replace(/^https?:\/\/github\.com\//, "");
}

/** The first line of a commit message that says something. */
export function subject(message: string | undefined): string {
  for (const line of (message ?? "").split(/\r?\n/)) {
    const text = line.trim();
    if (text) return text;
  }
  return "";
}

export function duration(from: string, to: string): string {
  const ms = new Date(to).getTime() - new Date(from).getTime();
  if (!Number.isFinite(ms) || ms <= 0) return "";
  if (ms < 1000) return "under a second";
  // Rounded to whole seconds once, before it is split into minutes. Rounding
  // the leftover seconds on their own produced "60 seconds" and "1 min 60 s".
  const total = Math.round(ms / 1000);
  if (total < 60) return total === 1 ? "1 second" : `${total} seconds`;
  const minutes = Math.floor(total / 60);
  const rest = total % 60;
  return rest ? `${minutes} min ${rest} s` : `${minutes} min`;
}

/**
 * A moment as a date and time on the reader's own clock, for listing scans.
 * Empty when the value is missing or is not a date.
 */
export function when(value: string | undefined): string {
  if (!value || value.startsWith(ZERO_DATE)) return "";
  const at = new Date(value);
  if (Number.isNaN(at.getTime())) return "";
  return at.toLocaleString("en-GB", { dateStyle: "medium", timeStyle: "short" });
}

/** Elapsed time as minutes and seconds. */
export function clock(seconds: number): string {
  // It is fed differences of the system clock, which can step backwards
  // when the clock is corrected. Elapsed time is never less than nothing.
  const whole = Number.isFinite(seconds) ? Math.max(0, Math.floor(seconds)) : 0;
  return `${Math.floor(whole / 60)}:${String(whole % 60).padStart(2, "0")}`;
}

export function uniq(values: string[]): string[] {
  return [...new Set(values)];
}
