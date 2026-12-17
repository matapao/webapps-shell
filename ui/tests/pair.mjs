import assert from "node:assert/strict";
import test from "node:test";
import { sixDigits } from "../../internal/shell/page/js/pair.js";

test("the number to compare is drawn again rather than folded, so no number is likelier than another", t => {
  // 0xfffff is 1,048,575 (a million or more): drawn again. The next keeps
  // only its low twenty bits, 42.
  const draws = [0xfffff, 0xfff0002a];
  t.mock.method(crypto, "getRandomValues", bits => {
    bits[0] = draws.shift();
    return bits;
  });
  assert.equal(sixDigits(), "000042");
  assert.equal(draws.length, 0);
});

test("the number to compare is six digits", () => {
  for (let i = 0; i < 200; i++) assert.match(sixDigits(), /^\d{6}$/);
});
