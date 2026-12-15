import assert from "node:assert/strict";
import test from "node:test";
import { qrImage } from "../../internal/shell/page/js/qr.js";

function image(text) {
  const url = qrImage(text);
  const prefix = "data:image/svg+xml,";
  assert.ok(url.startsWith(prefix));
  return decodeURIComponent(url.slice(prefix.length));
}

test("a 240-byte invite uses a version 11 QR at level M with four clear modules on each edge", () => {
  const link = "https://example.test/?game=demo#join.key=".padEnd(240, "x");
  const svg = image(link);
  // Version 11 has 61 modules. The white border adds eight.
  assert.match(svg, /viewBox="0 0 69 69"/);
  assert.match(svg, /<rect fill="white" width="69" height="69"\/>/);
  assert.match(svg, /M4,4h1v1h-1z/);
  for (const [, x, y] of svg.matchAll(/M(\d+),(\d+)/g)) {
    assert.ok(Number(x) >= 4 && Number(x) < 65 && Number(y) >= 4 && Number(y) < 65);
  }
});

test("the fragment changes the QR without inserting caller text or markup into the image", () => {
  const link = "https://example.test/#";
  const svg = image(link + '<script>alert("private")</script>');
  assert.notEqual(svg, image(link));
  assert.doesNotMatch(svg, /example|private|script/i);
  assert.deepEqual([...svg.matchAll(/<(\w+)/g)].map(match => match[1]), ["svg", "rect", "path"]);
});
