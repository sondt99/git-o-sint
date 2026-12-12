import { escapeHtml, num } from "./format";
import type { CalendarDay, Report } from "./types";

/**
 * Charts for a report. Each one exists to answer a question a table cannot,
 * and each is drawn in HTML and CSS rather than a scaled SVG so that its
 * labels stay at a readable size on a phone.
 *
 * The colours are not picked by eye. The single chart hue and the four step
 * heat ramp were run through a palette validator against both surfaces: the
 * blue the interface uses for text in the dark theme turned out too light to
 * use as a filled mark, and the first heat ramp's lightest step was too close
 * to the page to tell a cell with one commit from an empty one.
 */

const DAYS = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"] as const;
const DAY_NAMES = ["Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"] as const;
const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"] as const;

/** GitHub opened in 2008. A date before that was never read, whatever it says. */
const FIRST_YEAR = 2008;
/** The most months the star timeline draws: twenty years. */
const MAX_MONTHS = 240;

function tip(value: string, label: string): string {
  return ` data-tip-value="${escapeHtml(value)}" data-tip-label="${escapeHtml(label)}"`;
}

/**
 * Rounds up to 1, 2 or 5 times a power of ten, so axis ticks are clean
 * numbers, and then to an even number, so the line drawn at half height has a
 * whole number to be labelled with. An axis topping at 5 used to label its
 * middle line 3, and one topping at 1 labelled it 1.
 */
function niceMax(value: number): number {
  if (value <= 0) return 2;
  const power = 10 ** Math.floor(Math.log10(value));
  const lead = value / power;
  const step = lead <= 1 ? 1 : lead <= 2 ? 2 : lead <= 5 ? 5 : 10;
  const top = step * power;
  return top % 2 === 0 ? top : top + 1;
}

function compact(value: number): string {
  if (value >= 1_000_000) return `${+(value / 1_000_000).toFixed(1)}M`;
  if (value >= 10_000) return `${+(value / 1000).toFixed(value >= 100_000 ? 0 : 1)}K`;
  return num(value);
}

function figure(title: string, note: string, body: string, legend = ""): string {
  return `<figure class="chart mb-9">
    <figcaption class="mb-3">
      <div class="text-base font-semibold">${escapeHtml(title)}</div>
      <p class="mt-1 max-w-[64ch] text-sm leading-relaxed text-ink-soft">${note}</p>
    </figcaption>
    ${legend}
    ${body}
  </figure>`;
}

/* ------------------------------------------------------------ rhythm --- */

/**
 * When the account commits, by weekday and hour.
 *
 * The hours are the author's own. The commit search returns each commit's
 * time with the offset the author's machine recorded, so a commit made at
 * nine in the morning in Hanoi is drawn at nine, not at two. Commits read
 * from the per repository endpoint come back rewritten to UTC with the
 * original offset gone, so they cannot be placed on a local clock and are
 * left out rather than drawn in the wrong hour.
 */
export function rhythm(report: Report): string {
  const local = (report.commits ?? []).filter((c) => c._prov?.source?.includes("/search/commits"));
  if (local.length < 5) return "";

  const grid: number[][] = Array.from({ length: 7 }, () => new Array<number>(24).fill(0));
  const zones = new Map<string, number>();
  let placed = 0;
  for (const c of local) {
    const at = wallClock(c.authored_at);
    if (!at) continue;
    const row = grid[at.weekday];
    if (!row) continue;
    row[at.hour] = (row[at.hour] ?? 0) + 1;
    zones.set(at.zone, (zones.get(at.zone) ?? 0) + 1);
    placed++;
  }
  // Decided on the commits that could be placed. Decided on the commits that
  // were read, a batch with no usable dates still drew a chart, and the chart
  // named a busiest hour found in no data.
  if (placed < 5) return "";

  const peak = Math.max(1, ...grid.flat());
  // Four steps by share of the busiest cell. Zero is its own, quieter state.
  const level = (n: number) => (n === 0 ? 0 : Math.min(4, Math.ceil((n / peak) * 4)));

  let busiest = { day: 0, hour: 0, n: 0 };
  const dayTotals = grid.map((row) => row.reduce((a, b) => a + b, 0));
  grid.forEach((row, d) =>
    row.forEach((n, h) => {
      if (n > busiest.n) busiest = { day: d, hour: h, n };
    }),
  );
  const topDay = dayTotals.indexOf(Math.max(...dayTotals));
  const weekend = (dayTotals[5] ?? 0) + (dayTotals[6] ?? 0);
  const total = dayTotals.reduce((a, b) => a + b, 0);

  const hourLabel = (h: number) => `${String(h).padStart(2, "0")}:00`;
  const cells = grid
    .map(
      (row, d) =>
        `<div class="heat-day" aria-hidden="true">${DAYS[d]}</div>` +
        row
          .map(
            (n, h) =>
              // One cell can be tabbed to, the busiest, and the arrow keys
              // reach the rest from there: see wireCharts.
              `<div class="heat-cell" data-l="${level(n)}" tabindex="${
                d === busiest.day && h === busiest.hour ? 0 : -1
              }"${tip(
                `${num(n)} ${n === 1 ? "commit" : "commits"}`,
                `${DAY_NAMES[d]}, ${hourLabel(h)} to ${hourLabel((h + 1) % 24)}`,
              )}></div>`,
          )
          .join(""),
    )
    .join("");
  const axis =
    `<div></div>` +
    Array.from({ length: 24 }, (_, h) =>
      h % 6 === 0 ? `<div class="heat-hour" aria-hidden="true">${String(h).padStart(2, "0")}</div>` : `<div></div>`,
    ).join("");

  // The same numbers as a real table, for a screen reader.
  // The table sits inside a clipped wrapper, not clipped itself: a table will
  // not shrink below the width of its content, so a visually hidden table
  // still stretched the page sideways to three times a phone's width.
  const table = `<div class="sr-only"><table><caption>Commits by weekday and hour, author's local time</caption>
    <thead><tr><th>Day</th>${Array.from({ length: 24 }, (_, h) => `<th>${hourLabel(h)}</th>`).join("")}</tr></thead>
    <tbody>${grid.map((row, d) => `<tr><th>${DAY_NAMES[d]}</th>${row.map((n) => `<td>${n}</td>`).join("")}</tr>`).join("")}</tbody></table></div>`;

  const zoneList = [...zones.entries()].sort((a, b) => b[1] - a[1]);
  const zoneText = zoneList
    .slice(0, 3)
    .map(([name, n]) => `${escapeHtml(name)} on ${num(n)}`)
    .join(", ");

  const legend = `<div class="mt-3 flex flex-wrap items-center gap-x-5 gap-y-1 text-xs text-ink-soft">
      <span class="flex items-center gap-1.5">Fewer
        <span class="heat-key" data-l="0"></span><span class="heat-key" data-l="1"></span><span class="heat-key" data-l="2"></span><span class="heat-key" data-l="3"></span><span class="heat-key" data-l="4"></span>
      more</span>
      <span>Busiest hour: ${DAY_NAMES[busiest.day]} ${hourLabel(busiest.hour)}</span>
      <span>Busiest day: ${DAY_NAMES[topDay]}</span>
      <span>${Math.round((weekend / Math.max(1, total)) * 100)}% at weekends</span>
    </div>`;

  return figure(
    "When this account commits",
    `Each commit is placed at the hour on its author's own clock, read from the offset the commit itself records: ${zoneText}. Based on the ${num(total)} newest commits found by search.`,
    // A group and not an image: what is inside an image is hidden from a
    // screen reader, and these cells can take focus.
    `<div class="heat" role="group" aria-label="Commits by weekday and hour in the author's local time. Busiest hour ${DAY_NAMES[busiest.day]} ${hourLabel(busiest.hour)}, busiest day ${DAY_NAMES[topDay]}. The arrow keys move between hours.">${axis}${cells}</div>${legend}${table}`,
  );
}

/**
 * Reads a commit's moment off its author's own clock: the weekday, the hour
 * and the offset as the timestamp states them.
 *
 * The wall clock is read straight out of the text. Going through Date would
 * convert it to the viewer's time zone, the one clock that has nothing to do
 * with the author. Only the weekday needs a date calculation, and it is done
 * in UTC on the calendar date as written.
 *
 * Null for anything that is not a real moment: hour 24, February 30, or the
 * year 1 that stands for a date that was never read. Each of those used to
 * be counted, in a column that does not exist or on the wrong weekday.
 */
function wallClock(stamp: string | undefined): { weekday: number; hour: number; zone: string } | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(Z|[+-]\d{2}:\d{2})$/.exec(stamp ?? "");
  if (!m) return null;
  const [y, mo, d, h, mi, s] = m.slice(1, 7).map(Number) as [number, number, number, number, number, number];
  if (y < FIRST_YEAR || h > 23 || mi > 59 || s > 60) return null;
  const date = new Date(Date.UTC(y, mo - 1, d));
  // A date that does not exist rolls over into one that does.
  if (date.getUTCFullYear() !== y || date.getUTCMonth() !== mo - 1 || date.getUTCDate() !== d) return null;
  const zone = m[7] === "Z" ? "UTC+00:00" : `UTC${m[7]}`;
  return { weekday: (date.getUTCDay() + 6) % 7, hour: h, zone };
}

/* ----------------------------------------------------------- columns --- */

interface Column {
  label: string;
  /** Shown under the column. Empty for a column with no tick label. */
  tick: string;
  /** One value per series, bottom of the stack first. */
  values: number[];
}

interface Series {
  name: string;
  /** CSS class that paints the segment. */
  paint: string;
}

/** What a column counts, for one of them and for any other number. */
interface Unit {
  one: string;
  many: string;
}

function columns(cols: Column[], series: Series[], unit: Unit, focusable: boolean): string {
  const totals = cols.map((c) => c.values.reduce((a, b) => a + b, 0));
  const top = niceMax(Math.max(1, ...totals));
  const peakAt = totals.indexOf(Math.max(...totals));

  const bars = cols
    .map((c, i) => {
      const total = totals[i] ?? 0;
      // Segments are listed top down for the layout, so the last series is
      // first, and only the topmost one that has a value gets the rounded end.
      let rounded = false;
      const segs = [...c.values.keys()]
        .reverse()
        .map((s) => {
          const v = c.values[s] ?? 0;
          if (v <= 0) return "";
          const cap = rounded ? "" : " seg-cap";
          rounded = true;
          return `<span class="seg ${series[s]?.paint ?? ""}${cap}" style="height:${(v / top) * 100}%"></span>`;
        })
        .join("");
      const detail =
        series.length > 1
          ? series.map((s, k) => `${s.name} ${num(c.values[k] ?? 0)}`).join(", ")
          : c.label;
      // The one direct label: the tallest column says its value.
      const direct = i === peakAt && total > 0 ? `<span class="col-value">${compact(total)}</span>` : "";
      return `<div class="col"${focusable ? ' tabindex="0"' : ""}${tip(
        `${num(total)} ${total === 1 ? unit.one : unit.many}`,
        series.length > 1 ? `${c.label}: ${detail}` : c.label,
      )}>${direct}${segs}</div>`;
    })
    .join("");

  const ticks = cols.map((c) => `<div class="col-tick">${escapeHtml(c.tick)}</div>`).join("");
  const lines = [1, 0.5, 0]
    .map(
      (f) =>
        `<div class="grid-line" style="bottom:${f * 100}%"><span>${compact(Math.round(top * f))}</span></div>`,
    )
    .join("");

  return `<div class="cols" style="--n:${cols.length}">
      <div class="cols-plot">${lines}<div class="cols-bars">${bars}</div></div>
      <div class="cols-ticks" aria-hidden="true">${ticks}</div>
    </div>`;
}

/**
 * Public and private activity by year, as two charts.
 *
 * They were first drawn as one stacked column per year. On a real account one
 * year held 6,688 private contributions against a few hundred public ones, so
 * that single column set the scale and every other year, along with the whole
 * public trend, was flattened against the baseline. Two measures on very
 * different scales do not share an axis, so each gets its own chart. The
 * private one is hatched, the same mark the rest of the report uses for
 * "could not be read", because that is exactly what it is: GitHub gives the
 * count and never what or where.
 */
export function yearly(report: Report): string {
  const years = [...(report.contributions ?? [])].sort((a, b) => a.year - b.year);
  if (years.length < 2) return "";
  const tick = (y: number) => (years.length > 9 ? `'${String(y).slice(2)}` : String(y));

  const open: Column[] = years.map((y) => ({
    label: String(y.year),
    tick: tick(y.year),
    values: [y.commits + y.prs + y.reviews + y.issues],
  }));
  const closed: Column[] = years.map((y) => ({
    label: String(y.year),
    tick: tick(y.year),
    values: [y.private_contributions],
  }));
  const hidden = years.reduce((a, y) => a + y.private_contributions, 0);

  const publicChart = figure(
    "Public activity by year",
    "Commits, pull requests, reviews and issues together. This is the part anyone can inspect.",
    columns(
      open,
      [{ name: "Public contributions", paint: "paint-a" }],
      { one: "public contribution", many: "public contributions" },
      true,
    ),
  );
  if (!hidden) return publicChart;
  const privateChart = figure(
    "Private activity by year",
    "A count and nothing more. GitHub never says which repositories these belong to, so the chart has its own scale and is drawn hatched.",
    columns(
      closed,
      [{ name: "Private contributions", paint: "paint-hidden" }],
      { one: "private contribution", many: "private contributions" },
      true,
    ),
  );
  return `<div class="grid gap-x-10 xl:grid-cols-2">${publicChart}${privateChart}</div>`;
}

/** Stars given per month, across the span that was read. */
export function starTimeline(report: Report): string {
  const stars = report.starred ?? [];
  if (stars.length < 8) return "";
  const counts = new Map<string, number>();
  for (const s of stars) {
    // A real month of a real year. A star whose date was never read arrives
    // as year 1, and taken as the start of the span it made the chart two
    // hundred and forty empty columns that never reached a real star.
    const m = /^(\d{4})-(0[1-9]|1[0-2])/.exec(s.starred_at ?? "");
    if (!m || Number(m[1]) < FIRST_YEAR) continue;
    const key = `${m[1]}-${m[2]}`;
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  const keys = [...counts.keys()].sort();
  const first = keys[0];
  const last = keys.at(-1);
  if (!first || !last) return "";

  let cols: Column[] = [];
  let [y, m] = first.split("-").map(Number) as [number, number];
  const [ly, lm] = last.split("-").map(Number) as [number, number];
  // Every month in the span gets a column, so a quiet stretch reads as a gap
  // and not as two busy months sitting next to each other.
  while (y < ly || (y === ly && m <= lm)) {
    const key = `${y}-${String(m).padStart(2, "0")}`;
    cols.push({ label: `${MONTHS[m - 1]} ${y}`, tick: m === 1 ? String(y) : "", values: [counts.get(key) ?? 0] });
    m++;
    if (m > 12) {
      m = 1;
      y++;
    }
  }
  // More months than can be drawn: the newest are kept, since recent
  // interest is what the chart is read for, and the caption says so. It used
  // to keep the oldest and drop the newest without a word.
  const cut = cols.length > MAX_MONTHS;
  if (cut) cols = cols.slice(-MAX_MONTHS);
  const opening = cols[0];
  if (opening && !opening.tick) opening.tick = opening.label.slice(-4);
  if (cols.length < 3) return "";

  // The caption counts the stars that are drawn, not the stars that were
  // read: the two differ when a star has no date or falls before the cut.
  const drawn = cols.reduce((sum, c) => sum + (c.values[0] ?? 0), 0);
  const undrawn = stars.length - drawn;
  const left =
    undrawn > 0
      ? ` ${num(undrawn)} more ${undrawn === 1 ? "is" : "are"} not drawn, ${
          cut ? `being older than the ${MAX_MONTHS} months shown or undated` : "having no date"
        }.`
      : "";
  return figure(
    "Stars given, month by month",
    `The ${num(drawn)} ${drawn === 1 ? "star" : "stars"} that were read, by the month each was given. A burst usually means the account was exploring something new.${left}`,
    columns(cols, [{ name: "Stars", paint: "paint-a" }], { one: "star", many: "stars" }, false),
  );
}

/* ---------------------------------------------------- the calendar --- */

/** One day of the contribution calendar, read and checked. */
export interface CalendarPoint {
  year: number;
  /** 1 to 12. */
  month: number;
  day: number;
  /** Never negative, never a fraction, never anything but a number. */
  count: number;
}

/**
 * One day of the calendar as a date that exists, or null.
 *
 * GitHub writes the day as YYYY-MM-DD and the count as a whole number. A
 * report that did not come through the server can carry anything there, and
 * anything is what this refuses: a thirteenth month, the thirty first of
 * February, the year 1 that means "never", a count that is text. Every reader
 * of the calendar goes through here, so the chart and the table beside it
 * cannot disagree about which days are real.
 */
export function calendarPoint(entry: CalendarDay | undefined): CalendarPoint | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(typeof entry?.date === "string" ? entry.date : "");
  if (!m) return null;
  const [y, mo, d] = m.slice(1, 4).map(Number) as [number, number, number];
  if (y < FIRST_YEAR) return null;
  const at = new Date(Date.UTC(y, mo - 1, d));
  // A date that does not exist rolls over into one that does.
  if (at.getUTCFullYear() !== y || at.getUTCMonth() !== mo - 1 || at.getUTCDate() !== d) return null;
  const n = Number(entry?.count ?? 0);
  return { year: y, month: mo, day: d, count: Number.isFinite(n) && n > 0 ? Math.floor(n) : 0 };
}

/** The day as GitHub writes it, rebuilt from the numbers that were checked. */
export function calendarDay(at: CalendarPoint): string {
  return `${at.year}-${String(at.month).padStart(2, "0")}-${String(at.day).padStart(2, "0")}`;
}

/**
 * The contribution calendar, added up by month.
 *
 * It is a day by day count, and a day by day drawing of it is a grid of seven
 * rows and one column per week. At the width of a phone that is a column
 * every six pixels, which is why GitHub's own page scrolls sideways to show
 * it, and this page does not scroll sideways. So the days are added up by
 * month, the shape the star timeline already uses, and the day by day facts a
 * month loses are listed beside the chart instead: how many days had anything
 * at all, and the busiest single day of each year.
 */
export function calendar(report: Report): string {
  const points: CalendarPoint[] = [];
  const counts = new Map<string, number>();
  for (const entry of report.calendar ?? []) {
    const at = calendarPoint(entry);
    if (!at) continue;
    points.push(at);
    const key = `${at.year}-${String(at.month).padStart(2, "0")}`;
    counts.set(key, (counts.get(key) ?? 0) + at.count);
  }
  const keys = [...counts.keys()].sort();
  const from = keys[0];
  const to = keys.at(-1);
  if (!from || !to) return "";

  let cols: Column[] = [];
  let [y, m] = from.split("-").map(Number) as [number, number];
  const [ly, lm] = to.split("-").map(Number) as [number, number];
  // Every month in the span gets a column, so a quiet stretch reads as a gap
  // and not as two busy months sitting next to each other.
  while (y < ly || (y === ly && m <= lm)) {
    const key = `${y}-${String(m).padStart(2, "0")}`;
    cols.push({ label: `${MONTHS[m - 1]} ${y}`, tick: m === 1 ? String(y) : "", values: [counts.get(key) ?? 0] });
    m++;
    if (m > 12) {
      m = 1;
      y++;
    }
  }
  // More months than can be drawn: the newest are kept, and the caption says
  // how many days fell outside them.
  const cut = cols.length > MAX_MONTHS;
  if (cut) cols = cols.slice(-MAX_MONTHS);
  // One month is not a timeline. The section lists the year's figures anyway.
  if (cols.length < 2) return "";
  const opening = cols[0];
  if (opening && !opening.tick) opening.tick = opening.label.slice(-4);

  // The caption counts the days that are drawn and not the days that were
  // read: the two differ when a day falls before the months the chart keeps.
  const kept = new Set(cols.map((c) => c.label));
  const shown = points.filter((at) => kept.has(`${MONTHS[at.month - 1]} ${at.year}`)).map(calendarDay).sort();
  const total = points
    .filter((at) => kept.has(`${MONTHS[at.month - 1]} ${at.year}`))
    .reduce((sum, at) => sum + at.count, 0);
  const drawn = shown.length;
  const undrawn = points.length - drawn;
  const left =
    undrawn > 0
      ? ` ${num(undrawn)} more ${undrawn === 1 ? "day is" : "days are"} not drawn, falling before the ${MAX_MONTHS} months shown.`
      : "";

  return figure(
    "Contributions, month by month",
    `The ${num(drawn)} ${drawn === 1 ? "day" : "days"} GitHub records for this account, from ${shown[0] ?? ""} to ${shown.at(-1) ?? ""}, added up by the month each falls in: ${num(total)} in all. A day's count is GitHub's own and includes private contributions where the account shows them, so it is a day's activity and not a number of public commits.${left}`,
    columns(cols, [{ name: "Contributions", paint: "paint-a" }], { one: "contribution", many: "contributions" }, false),
  );
}

/* -------------------------------------------------------- ranked bars --- */

/** Primary language across the repositories the account owns, largest first. */
export function languages(report: Report): string {
  const prefix = `${report.target.toLowerCase()}/`;
  const counts = new Map<string, number>();
  for (const r of report.repos ?? []) {
    if (!r.language || r.fork || !r.full_name.toLowerCase().startsWith(prefix)) continue;
    counts.set(r.language, (counts.get(r.language) ?? 0) + 1);
  }
  const ranked = [...counts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]));
  if (ranked.length < 2) return "";

  // Past eight the tail is folded together rather than given more rows.
  // A tail of one is shown as itself: folding a single language into a row
  // called "1 others" saves no room and hides its name.
  const fold = ranked.length > 9;
  const shown = fold ? ranked.slice(0, 8) : ranked;
  const rest = fold ? ranked.slice(8) : [];
  if (rest.length) shown.push([`${rest.length} others`, rest.reduce((a, [, n]) => a + n, 0)]);
  const top = Math.max(...shown.map(([, n]) => n));
  const total = ranked.reduce((a, [, n]) => a + n, 0);

  const rows = shown
    .map(
      ([name, n]) => `<div class="rank-name">${escapeHtml(name)}</div>
        <div class="rank-track" tabindex="0"${tip(`${num(n)} ${n === 1 ? "repository" : "repositories"}`, `${name}, ${Math.round((n / total) * 100)}% of those with a language`)}>
          <span class="rank-bar paint-a" style="width:${Math.max(1.5, (n / top) * 100)}%"></span>
        </div>
        <div class="rank-value">${num(n)}</div>`,
    )
    .join("");
  return figure(
    "What it writes in",
    "The main language of each repository the account owns, forks left out. One repository counts once, however large it is.",
    `<div class="rank">${rows}</div>`,
  );
}

/* ------------------------------------------------------ grid movement --- */

/** Hours across the rhythm grid: one row of cells per weekday. */
const GRID_WIDTH = 24;

/**
 * Where a key moves focus in a grid of cells laid out row by row. Returns the
 * index to move to, or null when the grid does not answer that key and the
 * browser should do what it normally does with it.
 *
 * Movement stops at an edge. Wrapping would carry the reader from Sunday
 * night to Monday morning, or from the end of one day to the start of the
 * next, without their asking: a jump across the chart that looks like a bug.
 */
export function gridStep(at: number, key: string, width: number, count: number): number | null {
  if (at < 0 || at >= count || width <= 0) return null;
  const rowStart = at - (at % width);
  switch (key) {
    case "ArrowRight":
      return at % width < width - 1 && at + 1 < count ? at + 1 : at;
    case "ArrowLeft":
      return at % width > 0 ? at - 1 : at;
    case "ArrowDown":
      return at + width < count ? at + width : at;
    case "ArrowUp":
      return at - width >= 0 ? at - width : at;
    case "Home":
      return rowStart;
    case "End":
      return Math.min(count - 1, rowStart + width - 1);
    default:
      return null;
  }
}

/* ------------------------------------------------------------ tooltip --- */

let bubble: HTMLDivElement | null = null;

/** The cells of the grid a cell belongs to, in reading order. */
function gridCells(cell: HTMLElement): HTMLElement[] {
  return Array.from(cell.parentElement?.querySelectorAll<HTMLElement>(".heat-cell") ?? []);
}

function show(target: HTMLElement, x: number, y: number): void {
  if (!bubble) {
    bubble = document.createElement("div");
    bubble.className = "chart-tip";
    bubble.setAttribute("role", "status");
    bubble.append(document.createElement("strong"), document.createElement("span"));
    document.body.append(bubble);
  }
  const [value, label] = [bubble.children[0], bubble.children[1]];
  // Labels come from the scanned account (a language name, a month), so they
  // are set as text and never parsed as markup.
  if (value) value.textContent = target.dataset["tipValue"] ?? "";
  if (label) label.textContent = target.dataset["tipLabel"] ?? "";
  bubble.hidden = false;
  const box = bubble.getBoundingClientRect();
  const left = Math.min(Math.max(8, x - box.width / 2), window.innerWidth - box.width - 8);
  const top = y - box.height - 12 < 8 ? y + 16 : y - box.height - 12;
  bubble.style.left = `${left}px`;
  bubble.style.top = `${top}px`;
}

function hide(): void {
  if (bubble) bubble.hidden = true;
}

/**
 * One tooltip for every chart on the page, attached once. It answers hover,
 * touch and keyboard focus alike, and it only ever repeats what a label or
 * the table below already says.
 */
export function wireCharts(root: HTMLElement): void {
  const marked = (node: EventTarget | null) =>
    node instanceof HTMLElement ? (node.closest("[data-tip-value]") as HTMLElement | null) : null;

  root.addEventListener("pointermove", (event) => {
    const target = marked(event.target);
    if (target) show(target, event.clientX, event.clientY);
    else hide();
  });
  root.addEventListener("pointerleave", hide);
  root.addEventListener("focusin", (event) => {
    const target = marked(event.target);
    if (!target) return;
    const box = target.getBoundingClientRect();
    show(target, box.left + box.width / 2, box.top);
    // Whichever cell holds focus is the one Tab comes back to, so leaving
    // the grid and returning does not lose the reader's place.
    if (target.classList.contains("heat-cell")) {
      for (const cell of gridCells(target)) cell.tabIndex = cell === target ? 0 : -1;
    }
  });
  root.addEventListener("focusout", hide);

  // The rhythm grid has 168 cells. As 168 tab stops they would sit between
  // the reader and the rest of the page, so the grid is one stop and the
  // arrow keys move inside it, which is how a grid is expected to behave.
  root.addEventListener("keydown", (event) => {
    const cell = event.target;
    if (!(cell instanceof HTMLElement) || !cell.classList.contains("heat-cell")) return;
    if (event.altKey || event.ctrlKey || event.metaKey) return;
    const cells = gridCells(cell);
    const next = gridStep(cells.indexOf(cell), event.key, GRID_WIDTH, cells.length);
    if (next === null) return;
    // Handled even when focus stays put at an edge: otherwise the same key
    // would move the grid at one moment and scroll the page at the next.
    event.preventDefault();
    cells[next]?.focus();
  });
  window.addEventListener("scroll", hide, { passive: true });
}
