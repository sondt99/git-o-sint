import { defineConfig } from "vite";
import tailwindcss from "@tailwindcss/vite";

// The build output is committed and embedded into the Go binary, so `go build`
// and `go install` keep working with no Node toolchain present. Node is a
// development dependency only.
export default defineConfig({
  plugins: [tailwindcss()],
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
