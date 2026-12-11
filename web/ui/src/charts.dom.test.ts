// @vitest-environment happy-dom
import { describe, expect, it } from "vitest";
import { languages, wireCharts } from "./charts";
import type { Repo, Report } from "./types";

const HOSTILE = '"><img src=x onerror=alert(1)><script>alert(1)</script>';

function repo(name: string, language: string): Repo {
  return {
    full_name: `target/${name}`,
    owner: "target",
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
    _prov: { source: "GET /users/{login}/repos", fetched_at: "2024-06-01T00:00:00Z", confidence: "verified" },
  };
}

const REPORT: Report = {
  target: "target",
  started_at: "2024-06-01T00:00:00Z",
  finished_at: "2024-06-01T00:01:00Z",
  tool: "gosint",
  // Two repositories in the hostile language, so it is the first row.
  repos: [repo("a", HOSTILE), repo("b", HOSTILE), repo("c", "Go")],
};

/** A chart mounted the way the page mounts one, with the tooltip wired to it. */
function mountChart(): { root: HTMLElement; tracks: HTMLElement[] } {
  const root = document.createElement("div");
  root.innerHTML = `<p id="elsewhere">Not a chart mark</p>${languages(REPORT)}`;
  document.body.append(root);
  wireCharts(root);
  return { root, tracks: Array.from(root.querySelectorAll<HTMLElement>(".rank-track")) };
}

function tooltip(): HTMLElement | null {
  return document.querySelector<HTMLElement>(".chart-tip");
}

describe("the chart tooltip", () => {
  it("repeats a mark's label as text, never as markup", () => {
    const { tracks } = mountChart();
    expect(tracks).toHaveLength(2);

    tracks[0]?.dispatchEvent(new MouseEvent("pointermove", { bubbles: true, clientX: 200, clientY: 200 }));

    const tip = tooltip();
    expect(tip).not.toBeNull();
    expect(tip?.hidden).toBe(false);
    expect(tip?.querySelector("strong")?.textContent).toBe("2 repositories");
    // The language name came from the scanned account. It has to arrive
    // whole, as characters, with no element made out of it.
    expect(tip?.querySelector("span")?.textContent).toBe(`${HOSTILE}, 67% of those with a language`);
    expect(tip?.querySelectorAll("*")).toHaveLength(2);
    expect(tip?.querySelectorAll("img, script")).toHaveLength(0);
    expect(document.querySelectorAll("img, script")).toHaveLength(0);
  });

  it("follows the pointer from one mark to the next and hides away from any mark", () => {
    const { root, tracks } = mountChart();

    tracks[1]?.dispatchEvent(new MouseEvent("pointermove", { bubbles: true, clientX: 200, clientY: 200 }));
    expect(tooltip()?.hidden).toBe(false);
    expect(tooltip()?.querySelector("strong")?.textContent).toBe("1 repository");
    expect(tooltip()?.querySelector("span")?.textContent).toBe("Go, 33% of those with a language");

    root.querySelector("#elsewhere")?.dispatchEvent(new MouseEvent("pointermove", { bubbles: true }));
    expect(tooltip()?.hidden).toBe(true);
  });

  it("answers keyboard focus the same way, and hides when focus leaves", () => {
    const { tracks } = mountChart();

    tracks[0]?.dispatchEvent(new Event("focusin", { bubbles: true }));
    expect(tooltip()?.hidden).toBe(false);
    expect(tooltip()?.querySelector("strong")?.textContent).toBe("2 repositories");

    tracks[0]?.dispatchEvent(new Event("focusout", { bubbles: true }));
    expect(tooltip()?.hidden).toBe(true);
  });

  it("keeps to one tooltip however many charts are wired", () => {
    const first = mountChart();
    const second = mountChart();
    first.tracks[0]?.dispatchEvent(new MouseEvent("pointermove", { bubbles: true }));
    second.tracks[1]?.dispatchEvent(new MouseEvent("pointermove", { bubbles: true }));
    expect(document.querySelectorAll(".chart-tip")).toHaveLength(1);
    expect(tooltip()?.querySelector("strong")?.textContent).toBe("1 repository");
  });
});
