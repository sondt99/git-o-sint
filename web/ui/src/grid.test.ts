import { describe, expect, it } from "vitest";
import { gridStep } from "./charts";

// The commit rhythm grid: seven weekdays of twenty four hours.
const W = 24;
const N = 7 * W;

describe("gridStep", () => {
  it("moves one cell in each direction", () => {
    const middle = 3 * W + 10;
    expect(gridStep(middle, "ArrowRight", W, N)).toBe(middle + 1);
    expect(gridStep(middle, "ArrowLeft", W, N)).toBe(middle - 1);
    expect(gridStep(middle, "ArrowDown", W, N)).toBe(middle + W);
    expect(gridStep(middle, "ArrowUp", W, N)).toBe(middle - W);
  });

  it("stops at every edge instead of wrapping", () => {
    // Wrapping would carry the reader from Sunday night to Monday morning.
    expect(gridStep(W - 1, "ArrowRight", W, N)).toBe(W - 1);
    expect(gridStep(N - 1, "ArrowRight", W, N)).toBe(N - 1);
    expect(gridStep(W, "ArrowLeft", W, N)).toBe(W);
    expect(gridStep(0, "ArrowLeft", W, N)).toBe(0);
    expect(gridStep(5, "ArrowUp", W, N)).toBe(5);
    expect(gridStep(N - 3, "ArrowDown", W, N)).toBe(N - 3);
  });

  it("jumps to the ends of the row", () => {
    const at = 2 * W + 7;
    expect(gridStep(at, "Home", W, N)).toBe(2 * W);
    expect(gridStep(at, "End", W, N)).toBe(2 * W + W - 1);
  });

  it("leaves every other key to the browser", () => {
    for (const key of ["Tab", "Enter", " ", "a", "PageDown", "Escape"]) {
      expect(gridStep(10, key, W, N), key).toBeNull();
    }
  });

  it("never returns a cell outside the grid", () => {
    for (let at = 0; at < N; at++) {
      for (const key of ["ArrowRight", "ArrowLeft", "ArrowDown", "ArrowUp", "Home", "End"]) {
        const next = gridStep(at, key, W, N);
        expect(next, `${key} from ${at}`).not.toBeNull();
        expect(next as number).toBeGreaterThanOrEqual(0);
        expect(next as number).toBeLessThan(N);
      }
    }
  });

  it("copes with a last row that is not full, and with nonsense", () => {
    // 50 cells in rows of 24: the last row holds two.
    expect(gridStep(48, "End", 24, 50)).toBe(49);
    expect(gridStep(49, "ArrowRight", 24, 50)).toBe(49);
    expect(gridStep(30, "ArrowDown", 24, 50)).toBe(30);
    expect(gridStep(-1, "ArrowRight", W, N)).toBeNull();
    expect(gridStep(N, "ArrowLeft", W, N)).toBeNull();
    expect(gridStep(0, "ArrowRight", 0, N)).toBeNull();
  });
});
