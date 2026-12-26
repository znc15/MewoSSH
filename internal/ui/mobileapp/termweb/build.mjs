import * as esbuild from "esbuild";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const distDir = resolve(here, "dist");
mkdirSync(distDir, { recursive: true });

await esbuild.build({
  entryPoints: [resolve(here, "src/main.js")],
  bundle: true,
  minify: true,
  format: "iife",
  target: ["chrome90", "es2020"],
  outfile: resolve(distDir, "term.js"),
});

const xtermCss = readFileSync(
  resolve(here, "node_modules/@xterm/xterm/css/xterm.css"),
  "utf8"
);
const customCss = readFileSync(resolve(here, "src/term.css"), "utf8");
writeFileSync(resolve(distDir, "term.css"), `${xtermCss}\n${customCss}`, "utf8");
copyFileSync(resolve(here, "src/index.html"), resolve(distDir, "index.html"));
console.log("Built mobile xterm.js bundle into", distDir);
