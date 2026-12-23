import { writeFileSync } from "node:fs";
import { fileURLToPath, URL } from "node:url";
import tailwindcss from "@tailwindcss/vite";
import react from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vite";

const outDir = fileURLToPath(new URL("../internal/webui/dist", import.meta.url));

// The build is embedded into agentd; .gitkeep keeps the directory in git between builds.
const keepDir: Plugin = {
  name: "charter-keep-dist",
  closeBundle() {
    writeFileSync(`${outDir}/.gitkeep`, "");
  },
};

// The text fonts are preloaded, so the first screen is drawn in them and does not reflow from a
// fallback once they arrive. Only the Latin and Cyrillic files of the variable faces the UI reads.
const preloadFonts: Plugin = {
  name: "charter-preload-fonts",
  apply: "build",
  transformIndexHtml(_html, ctx) {
    return Object.keys(ctx.bundle ?? {})
      .filter((f) => /\/(inter|geist)-(latin|cyrillic)-wght-normal-[\w-]+\.woff2$/.test(f))
      .map((f) => ({ tag: "link", attrs: { rel: "preload", as: "font", type: "font/woff2", href: `./${f}`, crossorigin: "" }, injectTo: "head" as const }));
  },
};

export default defineConfig({
  // Relative asset paths: the core serves the UI under /ui/ and a proxy may add its own prefix.
  base: "./",
  plugins: [react(), tailwindcss(), keepDir, preloadFonts],
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  build: { outDir, emptyOutDir: true },
  server: {
    // the lessons lie beside web/
    fs: { allow: [".."] },
    // In development the API goes to a local agentd.
    proxy: { "/v1": process.env.CHARTER_DEV_API ?? "http://localhost:8080" },
  },
});
