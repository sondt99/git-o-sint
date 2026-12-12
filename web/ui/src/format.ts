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
 *
 * The address also has to lead somewhere public. A scanned account chooses
 * this text, and it must not be able to choose where a reader's click lands
 * on the reader's own machine or network: an address that is an IP in any
 * spelling ("127.1" and "2130706433" are both 127.0.0.1), a bare machine
 * name, or a name under a suffix reserved for local use is shown as text.
 */
export function safeUrl(raw: string | undefined): string | null {
  const value = (raw ?? "").trim();
  if (!value) return null;
  // "example.com:8080" starts like a scheme and is a host with a port. It is
  // told apart by what follows the colon, and by the dot no real scheme has
  // before it.
  const scheme = /^([a-z][a-z0-9+.-]*):(.*)$/is.exec(value);
  const hostWithPort = scheme && scheme[1]?.includes(".") && /^\d{1,5}(?:[/?#]|$)/.test(scheme[2] ?? "");
  const candidate = scheme && !hostWithPort ? value : `https://${value}`;
  try {
    const url = new URL(candidate);
    if (url.protocol !== "http:" && url.protocol !== "https:") return null;
    // Credentials in an address serve no reader, and "github.com@evil.example"
    // is how one host is dressed up as another.
    if (url.username || url.password) return null;
    if (!publicHost(url.hostname)) return null;
    return url.href;
  } catch {
    return null;
  }
}

/** Suffixes set aside for names that only mean something on a local network. */
const LOCAL_SUFFIXES = ["localhost", "local", "internal", "lan", "home", "corp", "arpa"];

/**
 * Whether a host name, as the URL parser normalised it, can be a public one:
 * at least two labels, ending in something that looks like a top level
 * domain, and not an IP address. The parser has already turned every numeric
 * spelling of an IPv4 address into four dotted numbers by this point, which
 * is what makes the check sound.
 */
function publicHost(hostname: string): boolean {
  const host = hostname.replace(/\.$/, "").toLowerCase();
  if (host.startsWith("[") || /^\d+(?:\.\d+){3}$/.test(host)) return false;
  const labels = host.split(".");
  const last = labels.at(-1) ?? "";
  if (labels.length < 2 || labels.some((label) => label === "")) return false;
  // A top level domain is letters, or punycode for letters. Never a number.
  if (!/^(?:[a-z]{2,}|xn--[a-z0-9-]+)$/.test(last)) return false;
  return !LOCAL_SUFFIXES.includes(last);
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
  // A moment that was never recorded arrives as year 1, and the span from
  // there to now is not a duration of anything.
  if (!isMoment(from) || !isMoment(to)) return "";
  const ms = new Date(to).getTime() - new Date(from).getTime();
  if (!Number.isFinite(ms) || ms <= 0) return "";
  if (ms < 1000) return "under a second";
  // Rounded to whole seconds once, before it is split into minutes. Rounding
  // the leftover seconds on their own produced "60 seconds" and "1 min 60 s".
  const total = Math.round(ms / 1000);
  if (total < 60) return total === 1 ? "1 second" : `${total} seconds`;
  const minutes = Math.floor(total / 60);
  const rest = total % 60;
  if (minutes < 60) return rest ? `${minutes} min ${rest} s` : `${minutes} min`;
  // Past an hour the seconds stop mattering, and "1440 min" is not how
  // anyone reads a day.
  const hours = Math.floor(minutes / 60);
  const left = minutes % 60;
  return left ? `${hours} h ${left} min` : `${hours} h`;
}

/** A timestamp as the server writes one, and not the year 1 that means "never". */
function isMoment(value: string | undefined): boolean {
  return !!value && /^\d{4}-\d{2}-\d{2}T/.test(value) && !value.startsWith(ZERO_DATE);
}

/**
 * A timestamp as the server writes one, in milliseconds. Null when it is
 * missing, is not a date, or is the year 1 that means "never": whoever counts
 * from a moment has to be told there is none, and not handed the year 1 to
 * count from. It takes anything, because some of what it is asked about is an
 * answer the page has not checked yet.
 */
export function instant(value: unknown): number | null {
  // Only a real timestamp. Date reads far more than that: handed "x 1" it
  // answers with the first of January 2001.
  if (typeof value !== "string" || !isMoment(value)) return null;
  const ms = new Date(value).getTime();
  return Number.isNaN(ms) ? null : ms;
}

/**
 * A moment as a date and time on the reader's own clock, for listing scans.
 * Empty when the value is missing or is not a date.
 */
export function when(value: string | undefined): string {
  const ms = instant(value);
  if (ms === null) return "";
  return new Date(ms).toLocaleString("en-GB", { dateStyle: "medium", timeStyle: "short" });
}

/**
 * The hour and minute of a moment on the reader's own clock, written the way
 * `when` writes them. For a moment near enough that its date goes without
 * saying. Empty for a number that is not a moment.
 */
export function timeOfDay(ms: number): string {
  if (!Number.isFinite(ms)) return "";
  const at = new Date(ms);
  if (Number.isNaN(at.getTime())) return "";
  // The hour cycle is named outright, so that midnight reading 00:05 and not
  // 24:05 or 12:05 does not rest on what an engine picks for the locale.
  return at.toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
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
