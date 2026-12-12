// What the deployment has left, said before a scan starts and not during it.
//
// A hosted scan with no token of the visitor's own spends the deployment's
// GitHub allowance, and that is one allowance for everybody using the page.
// Measured on the live deployment: 60 requests an hour, about 28 of them
// spent by one full scan, so about two scans an hour for the whole site. The
// server measures what is left and says it on the meta route, in whole scans.
//
// Three things are built on that answer here: the line on the cover that says
// it, the watch that keeps it from going an hour stale, and the sentence a
// report's header gets when the scan it shows ran out part way.
//
// It is apart from the page for the reason scan.ts is: main.ts reads the
// document the moment it is imported, so nothing in it can be loaded by a
// test. What this module needs from the page it is handed.

import { escapeHtml, instant, num, timeOfDay } from "./format";
import { stoppedAt } from "./scan";
import { kindOf } from "./views";
import type { Allowance, Meta, Report } from "./types";

/* ------------------------------------------------------ reading the answer --- */

/** A count as the server writes one, and 0 for anything that is not a count. */
function count(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : 0;
}

/**
 * Reads the allowance off a meta answer. Null when the server said nothing
 * about it, and null when what it said is not a count.
 *
 * The page prints this number to a visitor who is deciding whether to start,
 * and a number nobody measured is worse than no number. So anything that is
 * not a whole count of scans, zero or more, is no answer at all. Handed text
 * where the count belongs, `num` would print 0, and the cover would announce
 * that the deployment had run out on the strength of a malformed field.
 */
export function allowanceOf(raw: unknown): Allowance | null {
  if (raw === null || typeof raw !== "object") return null;
  const field = raw as Record<string, unknown>;
  const scans = field["scans"];
  if (typeof scans !== "number" || !Number.isSafeInteger(scans) || scans < 0) return null;
  const reset = field["reset_at"];
  return {
    scans,
    requests: count(field["requests"]),
    limit: count(field["limit"]),
    reset_at: typeof reset === "string" ? reset : "",
    // Only an outright yes. "Everybody shares this" is a claim about other
    // people, and it is not made on the strength of a field that is missing.
    shared: field["shared"] === true,
  };
}

/* ------------------------------------------------------ when it comes back --- */

const MINUTE = 60_000;

/**
 * How far from now a reset can be and still be said as a time of day. An
 * hourly allowance comes back within the hour, so a reset a day off means a
 * clock is set wrong, here or on the server, and the hour and minute read off
 * it would belong to another day.
 */
const A_DAY = 24 * 60 * MINUTE;

/** When an allowance comes back, in the two forms the page says it. */
export interface Reset {
  /**
   * "ahead" while it is still to come, "due" once the moment has passed, and
   * "unknown" when there is no moment to speak of.
   */
  state: "ahead" | "due" | "unknown";
  /** The time on the reader's own clock, such as 14:32. Empty when unknown. */
  clock: string;
  /** How long from now, such as "in 28 minutes". Empty unless it is ahead. */
  wait: string;
}

const NO_RESET: Reset = { state: "unknown", clock: "", wait: "" };

/**
 * Reads when an allowance comes back, against the reader's clock.
 *
 * A reset that is missing, is not a date, or is the year 1 Go writes for a
 * moment nobody recorded is unknown, and the page then names no time. Saying
 * "it was due back in the year 1" would be reading a blank as a fact.
 */
export function resetOf(resetAt: unknown, now: number): Reset {
  const at = instant(resetAt);
  if (at === null || !Number.isFinite(now) || Math.abs(at - now) > A_DAY) return NO_RESET;
  const clock = timeOfDay(at);
  if (!clock) return NO_RESET;
  if (at <= now) return { state: "due", clock, wait: "" };
  // Rounded up. Told "in 28 minutes", a reader who comes back then should
  // find the allowance there, and rounding down would bring them back early.
  const minutes = Math.ceil((at - now) / MINUTE);
  const wait =
    minutes === 1
      ? "in 1 minute"
      : minutes <= 90
        ? `in ${num(minutes)} minutes`
        : `in about ${num(Math.round(minutes / 60))} hours`;
  return { state: "ahead", clock, wait };
}

/* ------------------------------------------------------- the cover's line --- */

/**
 * What GitHub gives a caller with a token, an hour. It is the number the page
 * offers in place of the deployment's own, and the one internal/limiter was
 * measured at.
 */
const OWN_REQUESTS = 5000;

/**
 * The words that point at the token field. They are a button and not a link:
 * the page that draws this moves the keyboard to the field when it is
 * pressed, and an address with a fragment in it would be read as a section of
 * a report later on.
 */
const TOKEN_OF_YOUR_OWN = `<button type="button" class="link" data-token-field>A token of your own</button>`;

/**
 * Which of four things the cover has to say:
 *   unknown  nothing was measured, so nothing is said
 *   left     the deployment can still run scans this hour
 *   out      it cannot, until the reset
 *   own      the visitor typed a token, so the deployment's allowance is not theirs to worry about
 */
export type AllowanceState = "unknown" | "left" | "out" | "own";

export interface AllowanceView {
  state: AllowanceState;
  /** The line, as markup. Empty when there is nothing to say. */
  html: string;
}

function line(mark: string, html: string): string {
  return `<p class="mark ${mark} py-0.5 text-[0.9375rem] leading-relaxed text-ink-soft">${html}</p>`;
}

/**
 * The line on the cover that says what the deployment has left.
 *
 * It is counted in whole scans, because a request count means nothing to
 * somebody deciding whether to press the button. With nothing measured it
 * says nothing at all: the page never fills the gap with a number of its own.
 *
 * A visitor who typed a token is not in the queue this line describes. Their
 * scan spends their own allowance, so they are told that, and are not shown
 * the deployment's count as if it limited them.
 */
export function allowanceView(allowance: Allowance | null, opts: { token: boolean; now: number }): AllowanceView {
  if (!allowance) return { state: "unknown", html: "" };
  const own = num(OWN_REQUESTS);

  if (opts.token) {
    return {
      state: "own",
      html: line(
        "",
        `With the token below, a scan spends your own GitHub allowance of ${own} requests an hour and none of this deployment's.`,
      ),
    };
  }

  if (allowance.scans > 0) {
    const n = allowance.scans;
    return {
      state: "left",
      html: line(
        "mark-verified",
        `<span class="font-medium text-ink">${num(n)} ${n === 1 ? "scan" : "scans"} left this hour</span>
         on this deployment's own GitHub allowance${allowance.shared ? ", which everybody using this page shares" : ""}.
         ${TOKEN_OF_YOUR_OWN} skips the queue: a scan then spends your own ${own} requests an hour instead.`,
      ),
    };
  }

  const reset = resetOf(allowance.reset_at, opts.now);
  const back =
    reset.state === "ahead"
      ? `Its GitHub allowance comes back at ${escapeHtml(reset.clock)}, ${escapeHtml(reset.wait)}.`
      : reset.state === "due"
        ? `Its GitHub allowance was due back at ${escapeHtml(reset.clock)}, and this page asks again every minute.`
        : "GitHub refills its allowance within the hour.";
  return {
    state: "out",
    html: line(
      "mark-blocked",
      `<span class="font-medium text-ink">This deployment has run out of scans for this hour.</span>
       ${back} ${TOKEN_OF_YOUR_OWN} works right now.`,
    ),
  };
}

/* ------------------------------------------------------ keeping it fresh --- */

/**
 * How often the number is read again while the tab can be seen. The cover's
 * own words say "every minute", so the two change together.
 */
export const WATCH_EVERY = MINUTE;

/** The part of the document the watch needs: whether the tab can be seen, and word of when that changes. */
export interface PageVisibility {
  readonly visibilityState: string;
  addEventListener(type: "visibilitychange", listener: () => void): void;
  removeEventListener(type: "visibilitychange", listener: () => void): void;
}

export interface WatchOptions {
  /** The first answer of the meta route, which the page fetched to start at all. */
  first: Meta;
  /** Reads the meta route again. */
  read(): Promise<Meta>;
  /**
   * Draws what shows the allowance again. Called after every reading, answered
   * or not: the wording counts down to the reset, so it moves on even when
   * the number does not.
   */
  redraw(): void;
  page: PageVisibility;
}

export interface AllowanceWatch {
  /**
   * What the deployment had left at the last reading that answered. Null when
   * it has not said, and null while a reading the page asked for by name is
   * on its way: see start and readNow.
   */
  current(): Allowance | null;
  /**
   * Keeps the number fresh from here on, because something on screen shows
   * it. When the last reading is already a minute old, a new one starts now.
   */
  start(): void;
  /** Stops asking: nothing on screen shows the number. */
  stop(): void;
  /**
   * Reads now, minute or not. For the one event known to have moved the
   * number: a scan the visitor just ran.
   */
  readNow(): void;
}

/**
 * Reads the allowance again while it is on screen.
 *
 * The cover can sit open for a long time, and a number from an hour ago is a
 * number about a different hour. So it is read again when the tab comes back
 * into view, and once a minute while it stays there. Never more often than
 * that, however the tab is flicked to and fro: the answer moves slowly, and
 * every reading is a request to a server that has few to spare.
 *
 * A reading that fails changes nothing and shows nothing. The last number
 * that was measured stands until a newer one arrives, because an allowance
 * line that turns into an error message has stopped being about the
 * allowance.
 */
export function watchAllowance(opts: WatchOptions): AllowanceWatch {
  const { read, redraw, page } = opts;
  let value = allowanceOf(opts.first?.allowance);
  // The page read the meta route a moment ago to start at all, so the first
  // reading here is due a minute from now and not at once.
  let readAt = Date.now();
  let running = false;
  let reading = false;
  let awaited = false;
  let timer: ReturnType<typeof setTimeout> | undefined;

  const visible = (): boolean => page.visibilityState === "visible";

  function disarm(): void {
    clearTimeout(timer);
    timer = undefined;
  }

  /** Sets the next reading for the moment the minute is up. */
  function arm(): void {
    disarm();
    if (!running || !visible()) return;
    timer = setTimeout(() => void take(false, false), Math.max(0, readAt + WATCH_EVERY - Date.now()));
  }

  /**
   * One reading, unless one is under way or it is not yet due. `force` reads
   * whatever the clock says. `wait` marks a reading the page is waiting on.
   */
  async function take(force: boolean, wait: boolean): Promise<void> {
    if (reading) return;
    if (!force && (!running || !visible() || Date.now() - readAt < WATCH_EVERY)) {
      arm();
      return;
    }
    reading = true;
    awaited = wait;
    readAt = Date.now();
    disarm();
    try {
      const meta = await read();
      // The server is taken at its word, also when it leaves the allowance
      // out: it could not measure it this time, and the number from before
      // is not one it stands behind now.
      value = allowanceOf(meta?.allowance);
    } catch {
      // Not answered at all. The last measured number stands, and nothing is
      // said about the failure.
    } finally {
      reading = false;
      awaited = false;
      // Armed before the redraw, so a redraw that throws cannot end the watch.
      arm();
      redraw();
    }
  }

  function onVisibility(): void {
    if (visible()) void take(false, false);
    else disarm();
  }

  return {
    current() {
      // A reading started by start or readNow replaces a number the page has
      // reason to think is old: it sat unread for over a minute, or a scan
      // has just spent from it. For the moment that takes, nothing is shown
      // rather than the old number. If the reading fails, the old one is all
      // there is, and it comes back.
      return awaited ? null : value;
    },
    start() {
      if (running) return;
      running = true;
      page.addEventListener("visibilitychange", onVisibility);
      void take(false, true);
    },
    stop() {
      if (!running) return;
      running = false;
      page.removeEventListener("visibilitychange", onVisibility);
      disarm();
    },
    readNow() {
      void take(true, true);
    },
  };
}

/* ------------------------------------------------ a scan that ran out --- */

/**
 * The words internal/limiter ends a request with when a bucket is spent and
 * will not refill in the time it is willing to wait: ErrExhausted. Every
 * collector that passes that error on carries them, whatever it says around
 * them, and the server tells a used up allowance by the same words (explain
 * in hosted/hosted.go).
 *
 * Measured on a hosted scan whose core bucket was at zero after its first
 * step: eleven gaps from seven collectors, worded five different ways, and
 * this was in every one of them.
 */
const EXHAUSTED = "rate limit budget exhausted";

/**
 * The limiter says the same words about two things that are not an hourly
 * allowance running out, and names which in the same breath.
 *
 * A bucket this caller never had: GraphQL without a token. That is a plan,
 * said once by a gap of its own, and waiting does not change it.
 *
 * The search buckets and the one for pages of github.com, which refill every
 * minute. A collector that meets one waits it out or reports a short list,
 * and the scan goes on: it did not stop for it.
 */
const NOT_HOURLY = /has no allowance for this caller|\b(?:search|code_search|html) bucket\b/;

/**
 * The same event in words written elsewhere:
 *   GitHub's own, quoted in a gap when a request met the limit head on;
 *   internal/collect/removed.go, which says it itself;
 *   explain in hosted/hosted.go, the two sentences a step answers with when
 *   it is refused for the allowance, which scan.ts then wraps in a gap.
 */
const SAID_ELSEWHERE: readonly RegExp[] = [
  /rate limit exceeded/i,
  /the request allowance ran out/,
  /allowance for this server is used up/,
  /has used up its GitHub allowance/,
];

/** Whether a gap's own words say an hourly allowance was spent. */
function saysSpent(message: string): boolean {
  if (message.includes(EXHAUSTED)) return !NOT_HOURLY.test(message);
  return SAID_ELSEWHERE.some((words) => words.test(message));
}

/** How much of a scan was lost to the allowance. */
export interface RanOut {
  /** How many parts of the scan are missing or cut short for it. */
  parts: number;
  /** How many parts the scan had. 0 when the report does not say. */
  of: number;
  /**
   * True when the server's limit for visitors ended the scan: one visitor's
   * share was spent, which is not the whole allowance running out.
   */
  limited: boolean;
}

/**
 * Reads out of a report how much of its scan the allowance cost. Null when
 * none of it did.
 *
 * It is counted in parts, the collectors a scan runs, and not in gaps, and
 * one part lost is enough. Asking first for most of the gaps to be the
 * allowance sounds safer and would never be met: on a hosted scan whose core
 * bucket was empty from the second step on, which is as starved as a scan
 * can be and still return, 11 of its 26 gaps were the allowance. The other
 * 15 were the caps and the missing GraphQL that every scan without a token
 * carries, so the very scan this is for would have gone unmarked.
 *
 * The sentence says how many parts instead: a claim that carries its own
 * size cannot be larger than what was measured.
 */
export function ranOut(report: Report): RanOut | null {
  const starved = new Set<string>();
  let stop: { done: number; total: number } | null = null;
  for (const w of report?.warnings ?? []) {
    if (!w || kindOf(w) !== "gap") continue;
    const stopped = stoppedAt(w);
    if (stopped) stop ??= stopped;
    else if (typeof w.message === "string" && saysSpent(w.message)) starved.add(String(w.collector ?? ""));
  }
  // The stop is one gap that stands for every part after it. The parts that
  // ran before it and were starved are counted with those.
  const parts = starved.size + (stop ? stop.total - stop.done : 0);
  if (parts === 0) return null;
  const planned = report.plan?.collectors;
  const of = stop ? stop.total : Array.isArray(planned) ? planned.length : 0;
  // A total smaller than the count would read "7 of 5 parts". An older
  // report, or one somebody edited, then gets the count without a total.
  return { parts, of: of >= parts ? of : 0, limited: stop !== null };
}

/**
 * The sentence a report's header gets when its scan ran out of allowance.
 *
 * It answers the first thing a reader asks of a thin report: is there little
 * to find, or was it not looked for? The gaps already say it, collector by
 * collector, which is the wrong height to read it from.
 *
 * One sentence, and the same two ways out the cover gives: wait, or use a
 * token. `here` says the scan was run in this browser, just now, with no
 * token of the visitor's own. Only then is it this deployment's allowance
 * that ran out, and only then is what the meta route says about it, the time
 * it comes back included, about the scan on screen. A report that was kept,
 * or opened again later, ran on an allowance this page knows nothing of.
 */
export function ranOutNote(
  report: Report,
  opts: { allowance: Allowance | null; here: boolean; now: number },
): string {
  const out = ranOut(report);
  if (!out) return "";
  const one = out.parts === 1;
  const lead =
    out.of > 0
      ? `${num(out.parts)} of this scan's ${num(out.of)} parts ${one ? "is" : "are"} missing or cut short`
      : `${num(out.parts)} ${one ? "part" : "parts"} of this scan ${one ? "is" : "are"} missing or cut short`;

  let why: string;
  let wayOut: string;
  if (!opts.here) {
    why = "the GitHub allowance it ran on was used up";
    wayOut = "scan again once it has refilled, which GitHub does every hour, or with a token that has allowance left";
  } else if (out.limited) {
    why = "this address used up its share of this deployment's GitHub allowance";
    wayOut = "the share starts again within the hour, or a token of your own works right now";
  } else {
    why = `this deployment's GitHub allowance${opts.allowance?.shared ? ", which everybody using this page shares," : ""} ran out`;
    // A time is named only while the deployment is measured at nothing left.
    // With scans left again, or nothing measured, there is no wait to time.
    const reset = opts.allowance?.scans === 0 ? resetOf(opts.allowance.reset_at, opts.now) : NO_RESET;
    wayOut =
      reset.state === "ahead"
        ? `it comes back at ${escapeHtml(reset.clock)}, ${escapeHtml(reset.wait)}, or a token of your own works right now`
        : "scan again once it has refilled, which GitHub does every hour, or with a token of your own, which works right now";
  }

  return `<p class="mark mark-blocked mt-3 max-w-[72ch] py-0.5 text-[0.9375rem] leading-relaxed">
    <span class="font-medium">${lead}</span> because ${why}, not for lack of anything to find: ${wayOut}.
  </p>`;
}
