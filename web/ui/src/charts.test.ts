import { afterEach, describe, expect, it } from "vitest";
import { calendar, languages, rhythm, starTimeline, yearly } from "./charts";
import type { CalendarDay, Commit, ContribYear, Provenance, Repo, Report, Star } from "./types";

// The page's tsconfig asks for no Node types, so the one Node global this
// file needs is described here rather than leaning on types that only reach
// the project through a dependency of a dependency.
declare const process: { env: Record<string, string | undefined> };

/* ----------------------------------------------------------- fixtures --- */

const SEARCH = "GET /search/commits?q=author:target";
const PER_REPO = "GET /repos/{owner}/{repo}/commits";

function prov(source: string): Provenance {
  return { source, fetched_at: "2024-06-01T00:00:00Z", confidence: "verified" };
}

function report(parts: Partial<Report> = {}): Report {
  return {
    target: "target",
    started_at: "2024-06-01T00:00:00Z",
    finished_at: "2024-06-01T00:01:00Z",
    tool: "gosint",
    ...parts,
  };
}

function times<T>(n: number, make: (i: number) => T): T[] {
  return Array.from({ length: n }, (_, i) => make(i));
}

let serial = 0;

function commit(authored_at: string, source = SEARCH): Commit {
  serial++;
  return {
    sha: serial.toString(16).padStart(40, "0"),
    repo: "target/widget",
    message: "Change the widget",
    authored_at,
    gpg_verified: false,
    _prov: prov(source),
  };
}

function year(y: number, counts: Partial<ContribYear> = {}): ContribYear {
  return {
    year: y,
    commits: 0,
    prs: 0,
    reviews: 0,
    issues: 0,
    repos_created: 0,
    private_contributions: 0,
    _prov: prov("POST /graphql contributionsCollection"),
    ...counts,
  };
}

function star(starred_at: string): Star {
  serial++;
  return {
    repo: `acme-corp/project-${serial}`,
    owner: "acme-corp",
    starred_at,
    stargazers_count: 10,
    _prov: prov("GET /users/{login}/starred"),
  };
}

/** n stars inside one month, written as "2024-03". */
function starsIn(month: string, n: number): Star[] {
  return times(n, (i) => star(`${month}-${String((i % 28) + 1).padStart(2, "0")}T12:00:00Z`));
}

function repo(full_name: string, language?: string, extra: Partial<Repo> = {}): Repo {
  const [owner = "", name = ""] = full_name.split("/");
  return {
    full_name,
    owner,
    name,
    private: false,
    fork: false,
    archived: false,
    stargazers_count: 0,
    forks_count: 0,
    language,
    created_at: "2023-01-01T00:00:00Z",
    pushed_at: "2024-01-01T00:00:00Z",
    relation: "owned",
    _prov: prov("GET /users/{login}/repos"),
    ...extra,
  };
}

/* ------------------------------------------------------------ readers --- */

interface Mark {
  value: string;
  label: string;
}

/** The pair every chart mark carries for its tooltip: what it is worth, and what it stands for. */
function marks(html: string): Mark[] {
  return [...html.matchAll(/data-tip-value="([^"]*)" data-tip-label="([^"]*)"/g)].map((m) => ({
    value: m[1] ?? "",
    label: m[2] ?? "",
  }));
}

function leadingCount(value: string): number {
  return Number((/^[\d,]+/.exec(value)?.[0] ?? "x").replaceAll(",", ""));
}

/** The filled cells of the rhythm grid, as "Tuesday 23 x2", read from the cell tooltips. */
function placed(html: string): string[] {
  const out: string[] = [];
  for (const { value, label } of marks(html)) {
    const cell = /^(\w+), (\d+):00 to \d+:00$/.exec(label);
    if (!cell) continue;
    const n = leadingCount(value);
    if (n !== 0) out.push(`${cell[1]} ${cell[2]} x${n}`);
  }
  return out.sort();
}

/** The same grid as the screen reader table tells it: one row of hourly counts per weekday. */
function spokenGrid(html: string): Record<string, number[]> {
  const rows: Record<string, number[]> = {};
  const row = /<tr[^>]*>\s*<th[^>]*>(Monday|Tuesday|Wednesday|Thursday|Friday|Saturday|Sunday)<\/th>((?:\s*<td[^>]*>\d+<\/td>)+)\s*<\/tr>/g;
  for (const m of html.matchAll(row)) {
    rows[m[1] ?? ""] = [...(m[2] ?? "").matchAll(/<td[^>]*>(\d+)<\/td>/g)].map((c) => Number(c[1]));
  }
  return rows;
}

function heatCells(html: string): number {
  return (html.match(/class="heat-cell[ "]/g) ?? []).length;
}

/** The value columns of a column chart, as [label, count]. */
function columnsOf(html: string): Array<[string, number]> {
  return marks(html).map(({ value, label }) => [label, leadingCount(value)]);
}

function heights(html: string): number[] {
  return [...html.matchAll(/height:([^%"]*)%/g)].map((m) => Number(m[1]));
}

/** Axis lines as [percent up the plot, label]. */
function gridLines(html: string): Array<[number, string]> {
  return [...html.matchAll(/class="grid-line" style="bottom:([^%"]*)%"><span>([^<]*)<\/span>/g)].map((m) => [
    Number(m[1]),
    m[2] ?? "",
  ]);
}

function ticks(html: string): string[] {
  return [...html.matchAll(/class="col-tick">([^<]*)</g)].map((m) => m[1] ?? "");
}

function directLabels(html: string): string[] {
  return [...html.matchAll(/class="col-value">([^<]*)</g)].map((m) => m[1] ?? "");
}

function figures(html: string): string[] {
  return html.split("<figure").slice(1);
}

/**
 * A chart built by dividing counts must never print the result of a division
 * that went wrong, and no bar may be drawn outside its plot.
 */
function expectCleanNumbers(html: string): void {
  expect(html).not.toMatch(/NaN|Infinity|undefined/);
  const sizes = [...html.matchAll(/(?:height|width|bottom):([^%;"]*)%/g)];
  for (const m of sizes) {
    const value = Number(m[1]);
    expect(Number.isFinite(value), m[0]).toBe(true);
    expect(value, m[0]).toBeGreaterThanOrEqual(0);
    expect(value, m[0]).toBeLessThanOrEqual(100);
  }
}

/* ------------------------------------------------------------- rhythm --- */

describe("rhythm: what gets a chart", () => {
  it("draws nothing for a report with no commits", () => {
    expect(rhythm(report())).toBe("");
    expect(rhythm(report({ commits: [] }))).toBe("");
  });

  it("draws nothing below five commits found by search, and draws at five", () => {
    expect(rhythm(report({ commits: times(4, () => commit("2024-03-05T10:00:00Z")) }))).toBe("");
    const html = rhythm(report({ commits: times(5, () => commit("2024-03-05T10:00:00Z")) }));
    expect(placed(html)).toEqual(["Tuesday 10 x5"]);
  });

  it("leaves out commits read from the per repository endpoint, which have lost their offset", () => {
    const rewritten = times(50, () => commit("2024-03-05T10:00:00Z", PER_REPO));
    expect(rhythm(report({ commits: rewritten }))).toBe("");

    const mixed = [...rewritten, ...times(5, () => commit("2024-03-06T22:00:00+09:00"))];
    const html = rhythm(report({ commits: mixed }));
    expect(placed(html)).toEqual(["Wednesday 22 x5"]);
    expect(html).toContain("Based on the 5 newest commits found by search");
  });

  it("always draws seven days of twenty four hours", () => {
    const html = rhythm(report({ commits: times(5, () => commit("2024-03-05T10:00:00Z")) }));
    expect(heatCells(html)).toBe(7 * 24);
    const grid = spokenGrid(html);
    expect(Object.keys(grid)).toEqual(["Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"]);
    for (const hours of Object.values(grid)) expect(hours).toHaveLength(24);
    expectCleanNumbers(html);
  });
});

describe("rhythm: each commit sits at the hour on its author's own clock", () => {
  const five = (stamp: string): string => rhythm(report({ commits: times(5, () => commit(stamp)) }));

  it("reads 2024-03-05T23:30:00+07:00 as hour 23 on a Tuesday", () => {
    const html = five("2024-03-05T23:30:00+07:00");
    expect(placed(html)).toEqual(["Tuesday 23 x5"]);
    // The same instant is 16:30 in UTC. Nothing may land there.
    expect(spokenGrid(html)["Tuesday"]?.[16]).toBe(0);
    expect(spokenGrid(html)["Tuesday"]?.[23]).toBe(5);
    expect(html).toContain("UTC+07:00 on 5");
  });

  it("reads a timestamp ending in Z as written, and names the zone UTC+00:00", () => {
    const html = five("2024-03-06T04:05:06Z");
    expect(placed(html)).toEqual(["Wednesday 04 x5"]);
    expect(html).toContain("UTC+00:00 on 5");
  });

  it("reads a negative offset as written", () => {
    const html = five("2024-03-07T01:15:00-08:00");
    expect(placed(html)).toEqual(["Thursday 01 x5"]);
    expect(html).toContain("UTC-08:00 on 5");
  });

  it.each([
    // [timestamp, where it belongs, the UTC slot it must not fall into]
    ["2024-03-05T23:30:00-08:00", "Tuesday 23 x5", "Wednesday 07:30 UTC"],
    ["2024-03-05T00:30:00+07:00", "Tuesday 00 x5", "Monday 17:30 UTC"],
    ["2024-03-03T23:59:59-12:00", "Sunday 23 x5", "Monday 11:59 UTC, the next week"],
    ["2024-03-04T00:00:00+14:00", "Monday 00 x5", "Sunday 10:00 UTC, the week before"],
    ["2023-12-31T23:59:59-05:00", "Sunday 23 x5", "Monday 2024-01-01 04:59 UTC"],
    ["2024-01-01T00:00:00+13:00", "Monday 00 x5", "Sunday 2023-12-31 11:00 UTC"],
    ["2024-02-29T23:45:00-03:30", "Thursday 23 x5", "Friday 2024-03-01 03:15 UTC"],
  ])("keeps %s on its own day (%s), not at %s", (stamp, where) => {
    expect(placed(five(stamp))).toEqual([where]);
  });

  it("accepts fractional seconds and offsets that are not whole hours", () => {
    expect(placed(five("2024-03-05T09:15:00.123456789+05:45"))).toEqual(["Tuesday 09 x5"]);
    expect(five("2024-03-05T09:15:00.5+05:45")).toContain("UTC+05:45 on 5");
  });

  it("counts every commit once, and the table read aloud agrees with the cells", () => {
    const html = rhythm(
      report({
        commits: [
          ...times(4, () => commit("2024-03-05T10:00:00+07:00")),
          ...times(2, () => commit("2024-03-05T10:59:59+07:00")),
          commit("2024-03-09T18:00:00-05:00"),
          commit("2024-03-10T00:00:00Z"),
        ],
      }),
    );
    expect(placed(html)).toEqual(["Saturday 18 x1", "Sunday 00 x1", "Tuesday 10 x6"]);

    const grid = spokenGrid(html);
    const spoken: string[] = [];
    for (const [dayName, hours] of Object.entries(grid)) {
      hours.forEach((n, h) => {
        if (n) spoken.push(`${dayName} ${String(h).padStart(2, "0")} x${n}`);
      });
    }
    expect(spoken.sort()).toEqual(placed(html));
    expect(html).toContain("Based on the 8 newest commits found by search");
  });

  it("names the busiest hour and day and the weekend share from those counts", () => {
    const html = rhythm(
      report({
        commits: [
          ...times(3, () => commit("2024-03-05T10:00:00+07:00")),
          commit("2024-03-06T11:00:00+07:00"),
          commit("2024-03-09T18:00:00+07:00"),
        ],
      }),
    );
    expect(html).toContain("Busiest hour: Tuesday 10:00");
    expect(html).toContain("Busiest day: Tuesday");
    expect(html).toContain("20% at weekends");
  });

  it("shades by share of the busiest cell: darkest for the peak, none for an empty hour", () => {
    const html = rhythm(
      report({
        commits: [...times(4, () => commit("2024-03-05T10:00:00Z")), commit("2024-03-06T11:00:00Z")],
      }),
    );
    const levels = [...html.matchAll(/class="heat-cell"[^>]*\bdata-l="(\d+)"/g)].map((m) => Number(m[1]));
    expect(levels).toHaveLength(168);
    expect(levels.filter((l) => l === 4)).toHaveLength(1);
    expect(levels.filter((l) => l === 1)).toHaveLength(1);
    expect(levels.filter((l) => l === 0)).toHaveLength(166);
  });

  it("lists the three most used offsets, most used first", () => {
    const html = rhythm(
      report({
        commits: [
          ...times(3, () => commit("2024-03-05T10:00:00+07:00")),
          ...times(2, () => commit("2024-03-05T10:00:00-08:00")),
          ...times(4, () => commit("2024-03-05T10:00:00Z")),
          commit("2024-03-05T10:00:00+09:00"),
        ],
      }),
    );
    expect(html).toContain("UTC+00:00 on 4, UTC+07:00 on 3, UTC-08:00 on 2.");
    expect(html).not.toContain("UTC+09:00");
  });
});

describe("rhythm does not go through the viewer's time zone", () => {
  const original = process.env["TZ"];
  afterEach(() => {
    if (original === undefined) delete process.env["TZ"];
    else process.env["TZ"] = original;
  });

  const SAMPLE = [
    "2024-03-05T23:30:00+07:00",
    "2024-03-05T00:30:00+07:00",
    "2024-03-05T23:30:00-08:00",
    "2024-03-03T23:59:59-12:00",
    "2024-03-04T00:00:00+14:00",
    "2024-03-06T12:00:00Z",
    "2024-02-29T09:15:00+05:45",
    "2023-12-31T23:59:59.999-05:00",
  ];
  const EXPECTED = [
    "Monday 00 x1",
    "Sunday 23 x2",
    "Thursday 09 x1",
    "Tuesday 00 x1",
    "Tuesday 23 x2",
    "Wednesday 12 x1",
  ];

  // [zone, what getTimezoneOffset() answers there at noon UTC on 2024-03-05]
  const ZONES: Array<[string, number]> = [
    ["UTC", 0],
    ["Asia/Ho_Chi_Minh", -420],
    ["America/Los_Angeles", 480],
    ["Pacific/Kiritimati", -840],
    ["Pacific/Pago_Pago", 660],
    ["Asia/Kathmandu", -345],
  ];

  it("draws the identical chart under six viewer time zones", () => {
    const input = report({ commits: SAMPLE.map((stamp) => commit(stamp)) });
    const rendered = new Set<string>();
    const throughDate = new Set<number>();

    for (const [zone, offset] of ZONES) {
      process.env["TZ"] = zone;
      // Without this line the test could pass for the wrong reason: if the
      // process ignored the assignment, every pass of the loop would run in
      // one zone and the charts would agree whatever the code did.
      expect(new Date("2024-03-05T12:00:00Z").getTimezoneOffset() || 0, zone).toBe(offset);

      const html = rhythm(input);
      expect(placed(html), zone).toEqual(EXPECTED);
      rendered.add(html);
      throughDate.add(new Date(SAMPLE[0] ?? "").getHours());
    }

    expect(rendered.size).toBe(1);
    // What reading the hour through Date would have done with the first
    // commit: a different hour in every one of these zones.
    expect(throughDate.size).toBe(ZONES.length);
  });
});

describe("rhythm: timestamps it cannot place", () => {
  it("skips a timestamp that is not a full date, time and offset", () => {
    const unusable = [
      "",
      "not a timestamp",
      "2024-03-05",
      "2024-03-05T23:30:00",
      "2024-03-05 23:30:00+07:00",
      "2024-03-05T23:30:00+0700",
      "2024-03-05T23:30+07:00",
      "2024-03-05T23:30:00+07:00 trailing",
      "<script>alert(1)</script>",
    ];
    const html = rhythm(
      report({
        commits: [...times(5, () => commit("2024-03-05T10:00:00Z")), ...unusable.map((stamp) => commit(stamp))],
      }),
    );
    expect(placed(html)).toEqual(["Tuesday 10 x5"]);
    expect(html).toContain("Based on the 5 newest commits found by search");
    expect(heatCells(html)).toBe(168);
    expect(html).not.toContain("<script");
  });

  // BUG: the pattern checks only the shape of the text. Hour 24 and hour 99
  // are written into a 25th and a 100th column of the Tuesday row (cells
  // labelled "24:00 to 01:00" and "99:00 to 04:00"), month 13 and February 30
  // roll over into a different month and so a different weekday. Go never
  // writes such a timestamp, so this needs a report from somewhere else.
  it("BUG: an impossible hour or calendar date is left out", () => {
    const html = rhythm(
      report({
        commits: [
          ...times(5, () => commit("2024-03-05T10:00:00Z")),
          commit("2024-03-05T24:00:00Z"),
          commit("2024-03-05T99:00:00Z"),
          commit("2024-13-45T10:00:00Z"),
          commit("2024-02-30T10:00:00Z"),
        ],
      }),
    );
    expect(heatCells(html)).toBe(168);
    expect(placed(html)).toEqual(["Tuesday 10 x5"]);
  });

  // BUG: Go writes a date it never read as 0001-01-01T00:00:00Z. format.ts
  // day() treats that as "no date", but here it matches the pattern and is
  // counted as a commit at midnight UTC. Date.UTC also reads year 1 as 1901,
  // so it lands on a Tuesday. One more commit than was dated is claimed.
  it("BUG: the zero timestamp is not counted as a commit at midnight", () => {
    const html = rhythm(
      report({
        commits: [...times(5, () => commit("2024-03-06T10:00:00Z")), commit("0001-01-01T00:00:00Z")],
      }),
    );
    expect(placed(html)).toEqual(["Wednesday 10 x5"]);
    expect(html).toContain("Based on the 5 newest commits found by search");
  });

  // BUG: with five or more search commits and none that can be placed, a
  // chart is still drawn. It says "Busiest hour: Monday 00:00", "Busiest day:
  // Monday" and "Based on the 0 newest commits", and the list of offsets is
  // an empty space before a full stop. A finding is stated from no data.
  it("BUG: draws nothing when no commit could be placed", () => {
    expect(rhythm(report({ commits: times(5, () => commit("not a timestamp")) }))).toBe("");
  });
});

/* ------------------------------------------------------------- yearly --- */

describe("yearly", () => {
  it("draws nothing without at least two years", () => {
    expect(yearly(report())).toBe("");
    expect(yearly(report({ contributions: [] }))).toBe("");
    expect(yearly(report({ contributions: [year(2024, { commits: 9 })] }))).toBe("");
  });

  it("adds up commits, pull requests, reviews and issues, and nothing else", () => {
    const html = yearly(
      report({
        contributions: [
          year(2023, { commits: 1, prs: 2, reviews: 3, issues: 4, repos_created: 50 }),
          year(2024, { commits: 5 }),
        ],
      }),
    );
    expect(figures(html)).toHaveLength(1);
    expect(html).toContain("Public activity by year");
    expect(html).not.toContain("Private activity by year");
    expect(columnsOf(html)).toEqual([
      ["2023", 10],
      ["2024", 5],
    ]);
    expectCleanNumbers(html);
  });

  it("orders the columns by year whatever order the report lists them in", () => {
    const html = yearly(
      report({ contributions: [year(2024, { commits: 3 }), year(2021, { commits: 1 }), year(2023, { commits: 2 })] }),
    );
    expect(columnsOf(html)).toEqual([
      ["2021", 1],
      ["2023", 2],
      ["2024", 3],
    ]);
    expect(ticks(html)).toEqual(["2021", "2023", "2024"]);
  });

  it("shortens the year labels once there are more than nine columns", () => {
    const nine = yearly(report({ contributions: times(9, (i) => year(2016 + i, { commits: 1 })) }));
    expect(ticks(nine)[0]).toBe("2016");
    const ten = yearly(report({ contributions: times(10, (i) => year(2015 + i, { commits: 1 })) }));
    // An apostrophe and two digits. The apostrophe is escaped in the markup.
    expect(ticks(ten).map((t) => t.replace("&#39;", "'"))).toEqual(
      ["'15", "'16", "'17", "'18", "'19", "'20", "'21", "'22", "'23", "'24"],
    );
  });

  it("gives private contributions a chart and a scale of their own", () => {
    const html = yearly(
      report({
        contributions: [
          year(2023, { commits: 4, private_contributions: 7 }),
          year(2024, { commits: 3, private_contributions: 6688 }),
        ],
      }),
    );
    const [open = "", closed = ""] = figures(html);
    expect(figures(html)).toHaveLength(2);
    expect(open).toContain("Public activity by year");
    expect(closed).toContain("Private activity by year");
    // The one enormous private year must not flatten the public columns.
    // Their axis tops at 6: the first even number above the tallest, so the
    // line at half height is a whole 3.
    expect(heights(open)[0]).toBeCloseTo((4 / 6) * 100, 6);
    expect(heights(open)[1]).toBeCloseTo(50, 6);
    expect(columnsOf(closed)).toEqual([
      ["2023", 7],
      ["2024", 6688],
    ]);
    expect(heights(closed)[1]).toBeCloseTo(66.88, 6);
    expectCleanNumbers(html);
  });

  it("draws empty columns, not broken ones, when every year is zero", () => {
    const html = yearly(report({ contributions: [year(2023), year(2024)] }));
    expect(columnsOf(html)).toEqual([
      ["2023", 0],
      ["2024", 0],
    ]);
    expect(heights(html)).toEqual([]);
    expect(directLabels(html)).toEqual([]);
    expectCleanNumbers(html);
  });

  it("keeps a tiny year drawable next to an enormous one", () => {
    const html = yearly(report({ contributions: [year(2023, { commits: 1 }), year(2024, { commits: 1_000_000 })] }));
    const [small = 0, large = 0] = heights(html);
    expect(small).toBeGreaterThan(0);
    expect(large).toBe(100);
    expect(directLabels(html)).toEqual(["1M"]);
    expect(gridLines(html)).toEqual([
      [100, "1M"],
      [50, "500K"],
      [0, "0"],
    ]);
    expectCleanNumbers(html);
  });

  it("writes the value on the tallest column only, the first one when two tie", () => {
    const html = yearly(
      report({ contributions: [year(2022, { commits: 7 }), year(2023, { commits: 12_345 }), year(2024, { commits: 12_345 })] }),
    );
    expect(directLabels(html)).toEqual(["12.3K"]);
    const first = html.indexOf('data-tip-label="2023"');
    const label = html.indexOf('class="col-value"');
    const second = html.indexOf('data-tip-label="2024"');
    expect(first).toBeLessThan(label);
    expect(label).toBeLessThan(second);
  });

  // BUG: the middle axis line is drawn at 50% and labelled with a rounded
  // half. A chart topping out at 5 reads 5, 3, 0 and one topping out at 1
  // reads 1, 1, 0, so the line at half height names a value that belongs
  // higher up. Any chart whose tallest column is 1, or between 3 and 5, shows
  // it; a star timeline with at most one star a month is the common case.
  it("BUG: the half way axis line is labelled with half the top value", () => {
    for (const tallest of [1, 5, 40, 300]) {
      const html = yearly(report({ contributions: [year(2023, { commits: tallest }), year(2024, { commits: 1 })] }));
      const [top, middle] = gridLines(html);
      const full = Number((top?.[1] ?? "").replaceAll(",", ""));
      const half = Number((middle?.[1] ?? "").replaceAll(",", ""));
      expect(half, `tallest column ${tallest}`).toBe(full / 2);
    }
  });

  // BUG: a column worth one is described as "1 public contributions" (and
  // "1 stars" on the star timeline). The rhythm and language charts say
  // "1 commit" and "1 repository".
  it("BUG: a column of one is described in the singular", () => {
    const html = yearly(report({ contributions: [year(2023, { commits: 1 }), year(2024, { commits: 2 })] }));
    expect(marks(html)[0]?.value).toBe("1 public contribution");
  });
});

/* ------------------------------------------------------ star timeline --- */

describe("starTimeline", () => {
  it("draws nothing below eight stars", () => {
    expect(starTimeline(report())).toBe("");
    expect(starTimeline(report({ starred: [] }))).toBe("");
    const seven = [...starsIn("2024-01", 3), ...starsIn("2024-02", 2), ...starsIn("2024-03", 2)];
    expect(starTimeline(report({ starred: seven }))).toBe("");
  });

  it("draws nothing when the stars span fewer than three months", () => {
    expect(starTimeline(report({ starred: starsIn("2024-03", 30) }))).toBe("");
    expect(starTimeline(report({ starred: [...starsIn("2024-03", 15), ...starsIn("2024-04", 15)] }))).toBe("");
  });

  it("counts stars by month and accounts for every one of them", () => {
    const starred = [...starsIn("2024-03", 5), ...starsIn("2024-01", 2), ...starsIn("2024-02", 1)];
    const html = starTimeline(report({ starred }));
    expect(columnsOf(html)).toEqual([
      ["Jan 2024", 2],
      ["Feb 2024", 1],
      ["Mar 2024", 5],
    ]);
    expect(html).toContain("The 8 stars that were read");
    expect(columnsOf(html).reduce((sum, [, n]) => sum + n, 0)).toBe(starred.length);
    expect(directLabels(html)).toEqual(["5"]);
    expectCleanNumbers(html);
  });

  it("gives a quiet month its own empty column, across a change of year", () => {
    const html = starTimeline(report({ starred: [...starsIn("2023-11", 4), ...starsIn("2024-02", 4)] }));
    expect(columnsOf(html)).toEqual([
      ["Nov 2023", 4],
      ["Dec 2023", 0],
      ["Jan 2024", 0],
      ["Feb 2024", 4],
    ]);
    // The year is named under the first column and under each January.
    expect(ticks(html)).toEqual(["2023", "", "2024", ""]);
  });

  it("files a star under the month its timestamp is written in, as the tables do", () => {
    // 23:30 on 31 January in the starrer's zone is already February in UTC.
    const html = starTimeline(
      report({ starred: [star("2024-01-31T23:30:00-08:00"), ...starsIn("2024-02", 4), ...starsIn("2024-03", 4)] }),
    );
    expect(columnsOf(html)[0]).toEqual(["Jan 2024", 1]);
  });

  it("leaves out a star whose date is not a date", () => {
    const html = starTimeline(
      report({
        starred: [...starsIn("2024-01", 3), ...starsIn("2024-02", 3), ...starsIn("2024-03", 3), star(""), star("not a date")],
      }),
    );
    expect(columnsOf(html)).toEqual([
      ["Jan 2024", 3],
      ["Feb 2024", 3],
      ["Mar 2024", 3],
    ]);
    expect(starTimeline(report({ starred: times(12, () => star("not a date")) }))).toBe("");
  });

  it("keeps single star months drawable next to a month of twelve thousand", () => {
    const html = starTimeline(
      report({ starred: [...starsIn("2024-01", 1), ...starsIn("2024-02", 1), ...starsIn("2024-03", 12_000)] }),
    );
    const [first = 0, second = 0, third = 0] = heights(html);
    expect(first).toBeGreaterThan(0);
    expect(second).toBe(first);
    expect(third).toBeLessThanOrEqual(100);
    expect(directLabels(html)).toEqual(["12K"]);
    expect(html).toContain("The 12,002 stars that were read");
    expectCleanNumbers(html);
  });

  // BUG: a star whose date was never read arrives as 0001-01-01T00:00:00Z
  // (format.ts day() already treats that as "no date"). Here it passes the
  // month pattern and becomes the start of the span. The chart then runs for
  // 241 months from January of year 1 and stops at the cap, every column is
  // empty, the year labels read 1, 2, 3 and none of the real stars is drawn,
  // while the caption still says "The 9 stars that were read".
  it("BUG: one undated star does not empty the timeline", () => {
    const html = starTimeline(
      report({
        starred: [star("0001-01-01T00:00:00Z"), ...starsIn("2024-01", 2), ...starsIn("2024-02", 2), ...starsIn("2024-03", 4)],
      }),
    );
    expect(columnsOf(html)).toEqual([
      ["Jan 2024", 2],
      ["Feb 2024", 2],
      ["Mar 2024", 4],
    ]);
  });

  // BUG: the chart stops after 241 columns and keeps the oldest ones, so on a
  // span over twenty years the newest stars are dropped without a word and
  // the caption still counts them. Real dates cannot span that far before
  // 2028 (the first stars date from early 2008).
  it("BUG: a span longer than the column cap does not lose stars silently", () => {
    const starred = [...starsIn("2008-02", 1), ...starsIn("2028-10", 3), ...starsIn("2028-12", 5)];
    const html = starTimeline(report({ starred }));
    const drawn = columnsOf(html).reduce((sum, [, n]) => sum + n, 0);
    const claimed = leadingCount(/The ([\d,]+) stars/.exec(html)?.[1] ?? "");
    expect(drawn).toBe(claimed);
  });
});

/* ---------------------------------------------------------- languages --- */

describe("languages", () => {
  interface Rank {
    name: string;
    shown: string;
    width: number;
    tip: Mark;
  }

  function ranks(html: string): Rank[] {
    const names = [...html.matchAll(/class="rank-name">([^<]*)</g)].map((m) => m[1] ?? "");
    const shown = [...html.matchAll(/class="rank-value">([^<]*)</g)].map((m) => m[1] ?? "");
    const widths = [...html.matchAll(/class="rank-bar[^"]*" style="width:([^%"]*)%"/g)].map((m) => Number(m[1]));
    const tips = marks(html);
    return names.map((name, i) => ({
      name,
      shown: shown[i] ?? "",
      width: widths[i] ?? Number.NaN,
      tip: tips[i] ?? { value: "", label: "" },
    }));
  }

  it("draws nothing without at least two languages", () => {
    expect(languages(report())).toBe("");
    expect(languages(report({ repos: [] }))).toBe("");
    expect(languages(report({ repos: [repo("target/a", "Go"), repo("target/b", "Go")] }))).toBe("");
    expect(languages(report({ repos: [repo("target/a"), repo("target/b")] }))).toBe("");
  });

  it("counts only repositories the account owns, that are not forks, and that name a language", () => {
    const html = languages(
      report({
        target: "Target",
        repos: [
          repo("target/a", "Go"),
          repo("TARGET/b", "Go"),
          repo("target/c", "Rust"),
          repo("target/forked", "Rust", { fork: true }),
          repo("target/plain"),
          repo("acme-corp/widget", "Rust", { relation: "org" }),
          // Shares the first letters of the login, and is someone else.
          repo("target-two/d", "Rust"),
        ],
      }),
    );
    expect(ranks(html).map((r) => [r.name, r.shown])).toEqual([
      ["Go", "2"],
      ["Rust", "1"],
    ]);
  });

  it("ranks by count, then by name, with bars scaled to the largest", () => {
    const html = languages(
      report({
        repos: [
          ...times(4, (i) => repo(`target/go-${i}`, "Go")),
          ...times(2, (i) => repo(`target/zig-${i}`, "Zig")),
          ...times(2, (i) => repo(`target/c-${i}`, "C")),
          repo("target/shell", "Shell"),
        ],
      }),
    );
    const rows = ranks(html);
    expect(rows.map((r) => r.name)).toEqual(["Go", "C", "Zig", "Shell"]);
    expect(rows.map((r) => r.width)).toEqual([100, 50, 50, 25]);
    expect(rows.map((r) => r.tip.value)).toEqual(["4 repositories", "2 repositories", "2 repositories", "1 repository"]);
    expect(rows[0]?.tip.label).toBe("Go, 44% of those with a language");
    expectCleanNumbers(html);
  });

  it("folds everything past the eighth language into one row and loses no repository", () => {
    const repos = [
      ...times(3, (i) => repo(`target/top-${i}`, "Lang-00")),
      ...times(10, (i) => repo(`target/r-${i}`, `Lang-${String(i + 1).padStart(2, "0")}`)),
    ];
    const rows = ranks(languages(report({ repos })));
    expect(rows).toHaveLength(9);
    expect(rows[0]?.name).toBe("Lang-00");
    expect(rows[8]?.name).toBe("3 others");
    expect(rows[8]?.shown).toBe("3");
    expect(rows.reduce((sum, r) => sum + Number(r.shown), 0)).toBe(repos.length);
  });

  it("keeps a one repository language visible beside a thousand repository one", () => {
    const html = languages(
      report({ repos: [...times(1000, (i) => repo(`target/go-${i}`, "Go")), repo("target/one", "Zig")] }),
    );
    const rows = ranks(html);
    expect(rows.map((r) => r.shown)).toEqual(["1,000", "1"]);
    // 0.1% of the track would be invisible, so the bar has a floor.
    expect(rows[1]?.width).toBe(1.5);
    expectCleanNumbers(html);
  });

  it("escapes a language name in the row and in the tooltip attribute", () => {
    const hostile = '"><img src=x onerror=alert(1)>';
    const html = languages(report({ repos: [repo("target/a", hostile), repo("target/b", "Go")] }));
    expect(html).not.toContain("<img");
    expect(html).toContain("&quot;&gt;&lt;img src=x onerror=alert(1)&gt;</div>");
    expect(html).toContain('data-tip-label="&quot;&gt;&lt;img src=x onerror=alert(1)&gt;, 50% of those with a language"');
  });

  // BUG: with exactly nine languages the folded row reads "1 others".
  it("BUG: a single folded language is not called 1 others", () => {
    const repos = times(9, (i) => repo(`target/r-${i}`, `Lang-${i}`));
    const rows = ranks(languages(report({ repos })));
    expect(rows.at(-1)?.name).not.toBe("1 others");
  });
});

/* ----------------------------------------------------------- calendar --- */

/** One day a month from a given day, for as many months as asked for. */
function calendarDays(from: string, months: number, count: (i: number) => number): CalendarDay[] {
  const [y0 = 0, m0 = 0, d0 = 0] = from.split("-").map(Number);
  return times(months, (i) => {
    const y = y0 + Math.floor((m0 - 1 + i) / 12);
    const m = ((m0 - 1 + i) % 12) + 1;
    return { date: `${y}-${String(m).padStart(2, "0")}-${String(d0).padStart(2, "0")}`, count: count(i) };
  });
}

describe("calendar", () => {
  it("draws nothing when the calendar is missing or empty", () => {
    expect(calendar(report())).toBe("");
    expect(calendar(report({ calendar: [] }))).toBe("");
  });

  it("draws nothing for a single day, because one month is not a timeline", () => {
    expect(calendar(report({ calendar: [{ date: "2024-03-15", count: 9 }] }))).toBe("");
    // Two days inside one month are still one column.
    expect(
      calendar(report({ calendar: [{ date: "2024-03-15", count: 9 }, { date: "2024-03-16", count: 1 }] })),
    ).toBe("");
  });

  it("adds the days up by month and gives a quiet month its own empty column", () => {
    const html = calendar(
      report({
        calendar: [
          { date: "2023-11-01", count: 2 },
          { date: "2023-11-02", count: 3 },
          { date: "2024-02-29", count: 4 },
        ],
      }),
    );
    expect(columnsOf(html)).toEqual([
      ["Nov 2023", 5],
      ["Dec 2023", 0],
      ["Jan 2024", 0],
      ["Feb 2024", 4],
    ]);
    // The year is named under the first column and under each January.
    expect(ticks(html)).toEqual(["2023", "", "2024", ""]);
    expect(html).toContain("The 3 days GitHub records for this account, from 2023-11-01 to 2024-02-29");
    expect(html).toContain("9 in all");
    expectCleanNumbers(html);
  });

  it("draws several years, one column per month of the span", () => {
    const html = calendar(report({ calendar: calendarDays("2021-01-15", 36, (i) => i % 5) }));
    expect(columnsOf(html)).toHaveLength(36);
    expect(columnsOf(html)[0]).toEqual(["Jan 2021", 0]);
    expect(columnsOf(html)[4]).toEqual(["May 2021", 4]);
    expect(columnsOf(html).at(-1)).toEqual(["Dec 2023", 0]);
    expect(ticks(html).filter(Boolean)).toEqual(["2021", "2022", "2023"]);
    expectCleanNumbers(html);
  });

  it("draws the span when every day came back as nothing, and says it is nothing", () => {
    const html = calendar(report({ calendar: calendarDays("2023-01-10", 12, () => 0) }));
    expect(columnsOf(html)).toHaveLength(12);
    expect(columnsOf(html).every(([, n]) => n === 0)).toBe(true);
    expect(html).toContain("The 12 days GitHub records for this account, from 2023-01-10 to 2023-12-10");
    expect(html).toContain("0 in all");
    // Nothing is drawn above the baseline, and no height came out of a
    // division by the nothing that was counted.
    expect(heights(html)).toEqual([]);
    expectCleanNumbers(html);
  });

  it("says a day's count is activity and not a number of public commits", () => {
    const html = calendar(report({ calendar: calendarDays("2023-01-10", 6, () => 3) }));
    expect(html).toContain(
      "A day's count is GitHub's own and includes private contributions where the account shows them, so it is a day's activity and not a number of public commits",
    );
  });

  it("leaves out a day whose date is not a date, and a count that is not a count", () => {
    const html = calendar(
      report({
        calendar: [
          { date: "2024-01-15", count: 4 },
          { date: "2024-02-30", count: 99 },
          { date: "2024-13-01", count: 99 },
          { date: "0001-01-01T00:00:00Z", count: 99 },
          { date: "2007-12-31", count: 99 },
          { date: "", count: 99 },
          { date: "not a date", count: 99 },
          { date: "2024-02-15", count: Number.NaN },
          { date: "2024-03-15", count: -5 },
        ],
      }),
    );
    expect(columnsOf(html)).toEqual([
      ["Jan 2024", 4],
      ["Feb 2024", 0],
      ["Mar 2024", 0],
    ]);
    expect(html).toContain("The 3 days GitHub records");
    expectCleanNumbers(html);
  });

  it("keeps the newest months when the span is longer than it can draw, and says how many days it left", () => {
    // Twenty two years of months: two years more than the chart will draw.
    const html = calendar(report({ calendar: calendarDays("2008-01-15", 22 * 12, () => 1) }));
    expect(columnsOf(html)).toHaveLength(240);
    expect(columnsOf(html)[0]).toEqual(["Jan 2010", 1]);
    expect(html).toContain("24 more days are not drawn, falling before the 240 months shown.");
    expect(html).toContain("The 240 days GitHub records");
    expectCleanNumbers(html);
  });

  it("writes one day left out in the singular", () => {
    const html = calendar(report({ calendar: calendarDays("2009-12-15", 20 * 12 + 1, () => 1) }));
    expect(html).toContain("1 more day is not drawn");
  });

  it("puts no date of the report's into the page, because it rebuilds every one it draws", () => {
    const hostile = '"><img src=x onerror=alert(1)>';
    const html = calendar(
      report({
        calendar: [
          { date: `2024-01-15${hostile}`, count: 1 },
          { date: "2024-01-16", count: 1 },
          { date: "2024-03-16", count: 1 },
        ],
      }),
    );
    expect(html).not.toContain("<img");
    expect(html).not.toContain("onerror");
    expect(html).toContain("The 2 days GitHub records for this account, from 2024-01-16 to 2024-03-16");
  });
});
