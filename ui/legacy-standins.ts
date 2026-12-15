// What iOS 9's Safari and Chrome 38 to 48 lack of what rooms.legacy.js calls, each set only where it is missing. Small
// on purpose: just the calls the rooms' client and its AES-GCM make (build-legacy.mjs lists how that was found).

type Anything = Record<string, unknown>;
const define = (target: object, name: string, value: unknown) => {
  if (!(name in target)) Object.defineProperty(target, name, { value, writable: true, configurable: true });
};

// Typed arrays' slice and fill (Safari 10, Chrome 45).
for (const T of [Uint8Array, Uint16Array, Uint32Array, Int32Array, Float32Array, Float64Array]) {
  define(T.prototype, "slice", function (this: Uint8Array, start?: number, end?: number) {
    return new (this.constructor as Uint8ArrayConstructor)(Array.prototype.slice.call(this, start, end) as number[]);
  });
  define(T.prototype, "fill", function (this: Uint8Array, value: number, start?: number, end?: number) {
    const n = this.length;
    let i = start === undefined ? 0 : start < 0 ? Math.max(n + start, 0) : Math.min(start, n);
    const stop = end === undefined ? n : end < 0 ? Math.max(n + end, 0) : Math.min(end, n);
    for (; i < stop; i++) this[i] = value;
    return this;
  });
}

// Array#includes (Chrome 47).
define(Array.prototype, "includes", function (this: unknown[], value: unknown, from?: number) {
  const n = this.length;
  for (let i = from === undefined ? 0 : from < 0 ? Math.max(n + from, 0) : from; i < n; i++) {
    const v = this[i];
    if (v === value || (v !== v && value !== value)) return true;
  }
  return false;
});

// Object.getOwnPropertyDescriptors (Safari 10, Chrome 54).
define(Object, "getOwnPropertyDescriptors", function (o: object) {
  const out: Record<PropertyKey, PropertyDescriptor> = {};
  const keys: PropertyKey[] = (Object.getOwnPropertyNames(o) as PropertyKey[]).concat(
    typeof Object.getOwnPropertySymbols === "function" ? Object.getOwnPropertySymbols(o) : [],
  );
  for (const k of keys) out[k as string] = Object.getOwnPropertyDescriptor(o, k)!;
  return out;
});

// Object.assign and Array.from (Chrome 45).
define(Object, "assign", function (target: Anything, ...sources: (Anything | null | undefined)[]) {
  const to = Object(target) as Anything;
  for (const s of sources) {
    if (s === null || s === undefined) continue;
    for (const k of Object.keys(s)) to[k] = s[k];
  }
  return to;
});
define(Array, "from", function (items: ArrayLike<unknown> | Iterable<unknown>, map?: (v: unknown, i: number) => unknown) {
  const out: unknown[] = [];
  const it = typeof Symbol === "function" && items != null ? (items as Iterable<unknown>)[Symbol.iterator] : undefined;
  if (typeof it === "function") for (const v of items as Iterable<unknown>) out.push(v);
  else for (let i = 0; i < (items as ArrayLike<unknown>).length; i++) out.push((items as ArrayLike<unknown>)[i]);
  return map ? out.map(map) : out;
});

// URLSearchParams, as much of it as reading a link's fragment needs (Safari 10.1, Chrome 49).
if (typeof URLSearchParams === "undefined") {
  const decode = (s: string) => decodeURIComponent(s.replace(/\+/g, " "));
  const encode = (s: string) =>
    encodeURIComponent(s)
      .replace(/[!'()~]/g, (c) => "%" + c.charCodeAt(0).toString(16).toUpperCase())
      .replace(/%20/g, "+");
  class SearchParams {
    private pairs: [string, string][] = [];
    constructor(init = "") {
      for (const part of init.replace(/^\?/, "").split("&")) {
        if (!part) continue;
        const at = part.indexOf("=");
        this.pairs.push(at < 0 ? [decode(part), ""] : [decode(part.slice(0, at)), decode(part.slice(at + 1))]);
      }
    }
    get(name: string): string | null {
      for (const [k, v] of this.pairs) if (k === name) return v;
      return null;
    }
    has(name: string): boolean {
      return this.get(name) !== null;
    }
    set(name: string, value: string): void {
      this.delete(name);
      this.pairs.push([name, String(value)]);
    }
    delete(name: string): void {
      this.pairs = this.pairs.filter(([k]) => k !== name);
    }
    toString(): string {
      return this.pairs.map(([k, v]) => encode(k) + "=" + encode(v)).join("&");
    }
  }
  (window as unknown as Anything)["URLSearchParams"] = SearchParams;
}
