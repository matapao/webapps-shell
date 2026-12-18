import assert from "node:assert/strict";
import test from "node:test";
import { CREATOR, LAYOUTS, MIN_SHARE, arrange, roomPage, hashOf, makeKey, makeOf, sizesFor, viewOf } from "../../internal/shell/page/js/layout.js";

test("Creator has its own route even if an app is named create", () => {
  assert.equal(CREATOR, ":create");
  assert.equal(makeOf(CREATOR), "");
  for (const [hash, key] of [["create", CREATOR], ["app=create", "create"], ["make=create", makeKey("create")]]) {
    const view = viewOf("#" + hash);
    assert.deepEqual(view, { kind: "panes", layout: "cols", panes: [key], sizes: [100] });
    assert.equal(hashOf(view), hash);
  }
});

test("removing the launch parameter keeps the Creator route", () => {
  const params = new URLSearchParams("launch=example&create");
  params.delete("launch");
  assert.equal(params.toString(), "create=");
  assert.equal(hashOf(viewOf("#" + params)), "create");
  assert.deepEqual(viewOf("#create=&create"), { kind: "home" });
});

test("Creator retains the other pane and divider when resizing a split", () => {
  for (const panes of [["game", CREATOR], [CREATOR, makeKey("demo")], [CREATOR, "game", makeKey("demo"), "create"]]) {
    for (const layout of LAYOUTS) {
      const n = panes.length;
      const lines = arrange(layout, n, sizesFor(layout, n, [])).lines;
      for (const line of lines) for (const to of [-1, 37, 105]) {
        const view = viewOf(hashOf({ kind: "panes", panes, layout, sizes: line.move(to) }));
        assert.deepEqual(view.panes, panes);
        assert.equal(view.layout, layout);
        const { rects } = arrange(view.layout, n, view.sizes);
        assert.ok(rects.every(({ w, h }) => w >= 10 && h >= 10));
      }
    }
  }
});

test("Creator rejects app or maker aliases, conflicting routes and invalid splits", () => {
  for (const route of [
    "app=:create", "make=:create", "create=demo", "create&app=demo", "create&settings",
    "split=cols&p=:create,:create", "split=cols&p=:make=:create,game", "split=cols&p=:create,shell",
    "split=rows&p=:create,game&s=5,95", "split=cols&p=:create,a,b,c,d",
  ]) assert.deepEqual(viewOf("#" + route), { kind: "home" }, route);
});

test("divider ranges describe the named pane and match drag limits", () => {
  for (const layout of LAYOUTS) for (let n = 2; n <= 4; n++) {
    const { lines, rects } = arrange(layout, n, []);
    for (const [i, line] of lines.entries()) {
      const dimension = line.dir === "v" ? "w" : "h";
      assert.equal(line.size, rects[line.pane][dimension]);
      for (const [size, position] of [[MIN_SHARE, 0], [line.max, 100]]) {
        const next = line.resize(size);
        assert.deepEqual(next, line.move(position));
        const moved = arrange(layout, n, next);
        assert.ok(Math.abs(moved.rects[line.pane][dimension] - size) < 1e-6);
        assert.ok(Math.abs(moved.lines[i].size - size) < 1e-6);
      }
    }
  }
});

test("a middle divider changes only adjacent panes and reports their available space", () => {
  const { lines } = arrange("cols", 4, [15, 25, 35, 25]);
  assert.deepEqual(lines.map(l => [l.pane, l.size, l.max]), [[0, 15, 30], [1, 25, 50], [2, 35, 50]]);
  assert.deepEqual(lines[1].resize(50), [15, 50, 10, 25]);
  assert.deepEqual(lines[1].resize(10), [15, 10, 50, 25]);
  assert.deepEqual(lines[1].resize(27), lines[1].move(42));
});

test("room invitations stay inside the indicated installation and carry only room fields", () => {
  const origin = "https://a" + "b".repeat(26) + ".p.example.test";
  const hash = (page, extra = "") => "#webapps.open=" + encodeURIComponent(page) +
    "&webapps.room=test&webapps.ticket=ticket&webapps.key=key" + extra;
  const target = origin + "/apps/demo/board/?state=1";
  const got = roomPage(hash(target));
  assert.equal(got.app, "demo");
  assert.equal(got.page.href, target + "#webapps.room=test&webapps.ticket=ticket&webapps.key=key");
  for (const bad of ["", "https://other.test/apps/demo/", target.replace("https:", "http:"),
    target.replace("https://", "https://user@"), target + "#token=bad", origin + "/shell/seat",
    origin + "/apps/demo/../../shell/", origin + "/apps/shell/"]) assert.equal(roomPage(hash(bad)), undefined);
  for (const extra of ["&token=no", "&app=different", "&webapps.room=two", "&webapps.ticket=two"]) {
    assert.equal(roomPage(hash(target, extra)), undefined);
  }
});
