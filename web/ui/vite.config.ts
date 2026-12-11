import { defineConfig } from "vite";
import type { Plugin } from "vite";
import tailwindcss from "@tailwindcss/vite";

/**
 * Preloads the two font files every first screen needs.
 *
 * The fonts are self hosted and declared with font-display: swap, so without
 * this the page paints once in a fallback face and then again when the font
 * arrives. On a fast local server that is invisible; on a real deployment it
 * was plainly visible in a screenshot. The file names carry a content hash,
 * so they are read from the bundle instead of being written down here.
 */
function preloadFonts(): Plugin {
  return {
    name: "preload-fonts",
    transformIndexHtml: {
      order: "post",
      handler(_html, ctx) {
        return Object.keys(ctx.bundle ?? {})
          .filter((file) => /ibm-plex-sans-latin-(400|600)-normal-[^/]+\.woff2$/.test(file))
          .sort()
          .map((file) => ({
            tag: "link",
            injectTo: "head" as const,
            attrs: { rel: "preload", as: "font", type: "font/woff2", href: `/${file}`, crossorigin: "" },
          }));
      },
    },
  };
}

// The build output is committed and embedded into the Go binary, so `go build`
// and `go install` keep working with no Node toolchain present. Node is a
// development dependency only.
export default defineConfig({
  plugins: [tailwindcss(), preloadFonts()],
  build: {
    outDir: "../assets",
    emptyOutDir: true,
    assetsDir: "static",
    target: "es2022",
    cssMinify: true,
  },
  server: {
    proxy: {
      "/api": "http://127.0.0.1:7788",
    },
  },
});
