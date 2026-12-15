// Replace tsc's bare npm import with a self-contained browser module.
import { readFileSync } from "node:fs";
import { build } from "esbuild";

const license = readFileSync(new URL("../LICENSE", import.meta.resolve("uqr")), "utf8").trimEnd();
await build({
  absWorkingDir: import.meta.dirname,
  entryPoints: ["qr.ts"],
  outfile: "../internal/shell/page/js/qr.js",
  bundle: true,
  format: "esm",
  target: "es2023",
  minify: true,
  banner: { js: `/* Built by ui/build-qr.mjs. Includes uqr.\n\n${license}\n*/` },
});
