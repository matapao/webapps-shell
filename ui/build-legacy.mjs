// Builds internal/shell/page/js/rooms.legacy.js from ui/rooms-legacy.ts: the rooms' client as one classic script in
// ES5, for the oldest browsers a phone kept as a game controller still runs: iOS 9's Safari (an iPhone 4s, an iPad 2),
// Chrome 38 and Firefox 45 on. What those lack of the calls the client makes is in legacy-standins.ts: found by
// listing the built-in calls in Babel's ES5 output and checking each against those browsers (Map, Set, WeakMap,
// Symbol and Promise they have).
//   node ui/build-legacy.mjs
import { transformAsync } from "@babel/core";
import { Parser } from "acorn";
import { build } from "esbuild";
import fs from "node:fs";
import path from "node:path";

const ui = import.meta.dirname;
const root = path.dirname(ui);
const out = path.join(root, "internal/shell/page/js/rooms.legacy.js");
export const TARGETS = { ios: "9", safari: "9", chrome: "38", firefox: "45" };

// 1. The client and its stand-ins as one module, types stripped and nothing else lowered: Babel lowers the rest.
//    (esbuild's own lowering of object spread reads Object.getOwnPropertyDescriptors once, as the script starts,
//    which iOS 9 lacks; Babel's helpers check for it.)
const first = await build({
  entryPoints: [path.join(ui, "rooms-legacy.ts")],
  bundle: true,
  format: "esm",
  target: "esnext",
  write: false,
  logLevel: "warning",
});
// 2. ES5 syntax throughout (forceAllTransforms: iOS 9 lacks arrow functions, classes, let in loops, and the rest).
const second = await transformAsync(first.outputFiles[0].text, {
  babelrc: false,
  configFile: false,
  sourceType: "module",
  filename: "rooms-legacy.js",
  presets: [["@babel/preset-env", { targets: TARGETS, useBuiltIns: false, modules: false, forceAllTransforms: true }]],
});
// 3. One classic script, including the notices for the code it bundles.
const notices = [
  new URL("./LICENSE", import.meta.resolve("@noble/ciphers/aes.js")),
  new URL("../LICENSE", import.meta.resolve("@babel/helpers")),
].map(file => fs.readFileSync(file, "utf8").trimEnd()).join("\n\n");
const third = await build({
  stdin: { contents: second.code, resolveDir: root, loader: "js" },
  bundle: true,
  format: "iife",
  target: "es5",
  minify: true,
  write: false,
  logLevel: "warning",
  legalComments: "none",
  banner: {
    js: `/* webapps rooms.legacy.js, built by ui/build-legacy.mjs. Includes @noble/ciphers and Babel helpers.\n\n${notices}\n*/`,
  },
});
const code = third.outputFiles[0].text;
Parser.parse(code, { ecmaVersion: 5, sourceType: "script" }); // throws if anything newer than ES5 is left
fs.writeFileSync(out, code);
console.log(`${path.relative(root, out)}: ${Buffer.byteLength(code)} bytes, ES5`);
