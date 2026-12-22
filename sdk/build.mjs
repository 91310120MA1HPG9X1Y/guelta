// Builds dist/guelta.mjs (ES module) and dist/guelta.js (script, global `guelta`),
// and fails if the script outgrows its budget.
import { build } from "esbuild";
import { readFileSync } from "node:fs";
import { gzipSync } from "node:zlib";

const BUDGET = 3.5 * 1024;
const { version } = JSON.parse(readFileSync("package.json", "utf8"));
const common = {
  entryPoints: ["src/index.ts"], bundle: true, minify: true, target: "es2015",
  define: { SDK_VERSION: JSON.stringify(version) },
};
await Promise.all([
  build({ ...common, format: "esm", outfile: "dist/guelta.mjs" }),
  build({ ...common, format: "iife", globalName: "guelta", outfile: "dist/guelta.js" }),
]);
const code = readFileSync("dist/guelta.js");
const size = gzipSync(code, { level: 9 }).length;
console.log(`guelta.js: ${code.length} bytes, ${size} gzipped (budget ${BUDGET})`);
if (size > BUDGET) process.exit(1);
