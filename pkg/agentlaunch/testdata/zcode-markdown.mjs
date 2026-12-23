// Run with the managed Node: node --expose-gc zcode-markdown.mjs /path/to/packages/tui
// Exercise the built factory and native library without starting a session.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const tui = resolve(process.argv[2]);
const src = readFileSync(process.argv[3] ?? resolve(tui, "dist/index.js"), "utf8");
const core = pathToFileURL(resolve(tui, "node_modules/@mbears/opentui-core/index.js"));
const { SyntaxStyle } = await import(core);

function section(start, end) {
  const i = src.indexOf(start);
  const j = src.indexOf(end, i);
  assert(i >= 0 && j > i, "unexpected pinned TUI layout");
  return src.slice(i, j);
}

const make = new Function("SyntaxStyle",
  section("var DARK_TUI_THEME", "var BUILTIN_TUI_THEMES") +
  section("function markdownSyntaxRules", "// src/app-markdown.tsx") +
  "return i => createMarkdownSyntaxStyle(i % 2 ? DARK_TUI_THEME : LIGHT_TUI_THEME)"
)(SyntaxStyle);

function measure(count) {
  global.gc();
  console.log(count, "heap bytes", process.memoryUsage().heapUsed);
  if (process.platform === "darwin") {
    const map = execFileSync("vmmap", ["-summary", String(process.pid)], { encoding: "utf8" });
    console.log(map.split("\n").filter(line => /Physical footprint:|^VM_ALLOCATE +\d/.test(line)));
  }
}

const themes = [make(0), make(1)];
assert(themes[0] && themes[1] && themes[0] !== themes[1]);
measure(0);
let misses = 0;
for (let i = 0; i < 10000; i++) {
  if (make(i) !== themes[i % 2]) misses++;
}
measure(10000);
assert.equal(misses, 0, "Markdown rerenders allocated fresh native styles");
