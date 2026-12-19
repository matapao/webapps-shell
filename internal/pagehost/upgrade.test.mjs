// Run the embedded Home loader. Its current worker reports the version
// authorized by the paired shell. Simulate the static host and browser.
import assert from "node:assert/strict"
import { createHash } from "node:crypto"
import { readFileSync } from "node:fs"
import { Script } from "node:vm"

const [, source] = readFileSync(0, "utf8").match(/<script>([\s\S]*?)<\/script>/)
const loader = new Script(source, { filename: "index.html" })
const origin = "https://habcdefghijklmnopqrstuvwxyz.p.example.test"
const digest = bytes => createHash("sha256").update(bytes).digest("base64url")
const url = hash => origin + "/sw-" + hash + ".js"

async function open(from, to, { bytes = to, link, active = false } = {}) {
  const events = []
  const sw = new EventTarget()
  function control(worker) {
    sw.controller = worker
    events.push(["controllerchange", worker.scriptURL])
    sw.dispatchEvent(new Event("controllerchange"))
  }
  function worker(scriptURL) {
    return {
      scriptURL,
      postMessage(data, [port]) {
        events.push([data.version ? "version" : data.claim ? "claim" : "start", scriptURL])
        if (data.claim) control(this)
        port.postMessage(data.version ? digest(to) : true)
      },
    }
  }
  sw.controller = worker(url(digest(from)))
  sw.register = async (path, options) => {
    events.push(["register", path, options.updateViaCache])
    // Another tab may already have activated the requested worker.
    if (active) return { active: worker(path) }
    setImmediate(() => control(worker(path)))
    return { active: sw.controller }
  }
  const self = { indexedDB: {} }
  const location = new URL(origin)
  location.hash = link ? "n=gateway&k=pin&c=ABCDEFGH&h=" + link : "app=demo"
  location.replace = path => events.push(["navigate", path])
  const form = { querySelector: () => ({}) }
  await loader.runInNewContext({
    self, top: self, location, crypto, btoa, URL, URLSearchParams, MessageChannel, setTimeout, clearTimeout,
    navigator: { serviceWorker: sw, language: "en" },
    history: { replaceState() { location.hash = "" } },
    document: { documentElement: {}, querySelector: selector => selector === "form" ? form : {} },
    fetch(path, options) {
      events.push(["fetch", path, options.credentials, options.cache, options.redirect, options.referrerPolicy])
      return new Response(bytes)
    },
  })
  return events
}

const previous = "// previous"
const current = "// current"
const a = url(digest(previous))
const b = url(digest(current))
const preflight = target => ["fetch", target, "omit", "no-store", "error", "no-referrer"]
const resume = ["navigate", "/.webapps/home#app=demo"]

assert.deepEqual(await open(previous, current), [
  ["version", a], preflight(b), ["register", b, "none"],
  ["controllerchange", b], ["start", b], resume,
])
assert.deepEqual(await open(current, previous, { active: true }), [
  ["version", b], preflight(a), ["register", a, "none"],
  ["claim", a], ["controllerchange", a], ["start", a], resume,
])
assert.deepEqual(await open(current, current), [["version", b], ["start", b], resume])
assert.deepEqual(await open(previous, current, { bytes: "altered" }), [["version", a], preflight(b)])
assert.deepEqual(await open(current, current, { link: digest(previous) }), [["version", b]])
assert.deepEqual(await open(previous, current, { link: digest(previous) }), [["version", a]])
