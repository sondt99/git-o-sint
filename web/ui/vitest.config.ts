import { defineConfig } from "vitest/config";

// Tests get a config of their own on purpose. Without this file Vitest loads
// vite.config.ts, and with it the Tailwind plugin and a build section that
// points at the committed web/assets folder. A test needs neither, and a test
// run must never be one typo away from touching the committed build output.
export default defineConfig({
  test: {
    include: ["src/**/*.test.ts"],
    // A DOM is opted into per file with a `@vitest-environment happy-dom`
    // comment, so the pure helpers are tested without one.
    environment: "node",
    // The commit rhythm tests assign process.env.TZ while they run, to prove
    // the chart ignores the viewer's time zone. That only reaches Date in a
    // real child process: a worker thread works on a copy of the environment,
    // where the assignment changes nothing and the proof would be empty.
    pool: "forks",
  },
});
