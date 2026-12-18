// The page server supplies this worker and the fixed bootstrap only.
// Home keeps a non-exportable key. App keys live only in the worker.
const home = location.hostname.startsWith("h")
const requireOK = valid => { if (!valid) throw new Error("Connection unavailable") }
const utf8 = new TextEncoder()
const fields = ["content-type", "accept", "accept-language", "authorization", "if-match",
  "range", "x-authorization", "x-webapps-browser", "x-webapps-installation", "x-webapps-instance", "last-event-id"]

self.addEventListener("install", event => event.waitUntil(self.skipWaiting()))
self.addEventListener("activate", event => event.waitUntil(self.clients.claim()))

// Do not cache grants or keep the browser's pairing ticket in storage.
function identity(value, attempt) {
  requireOK(home)
  return new Promise((resolve, reject) => {
    const open = indexedDB.open("webapps.device", 1)
    open.onupgradeneeded = () => open.result.createObjectStore("device")
    open.onerror = () => reject(open.error)
    open.onsuccess = () => {
      const db = open.result
      const tx = db.transaction("device", value ? "readwrite" : "readonly")
      const store = tx.objectStore("device")
      const result = store.get("identity")
      if (value) result.onsuccess = () => {
        const old = result.result
        if (attempt && old?.attempt !== attempt) return
        if (old && (old.pin !== value.pin || old.name !== value.name)) tx.abort()
        else store.put(value, "identity")
      }
      tx.oncomplete = () => resolve(result.result)
      tx.onabort = () => reject(tx.error)
      db.close()
    }
  })
}

async function request(profile, path, method, headers, body, signal) {
  const key = Uint8Array.from(atob(profile.pin.replaceAll("-","+").replaceAll("_","/")), c => c.charCodeAt(0))
  const head = utf8.encode(JSON.stringify({method, path, headers}) + "\n")
  requireOK(head.length <= 32768 && body.length <= 64 * 1024 * 1024)
  const message = new Uint8Array(head.length + body.length)
  message.set(head)
  message.set(body, head.length)
  const stream = await exchange("https://" + profile.name + "/.webapps/channel", key, profile.keys, message, signal)
  const reader = stream.getReader()
  const first = await reader.read()
  requireOK(!first.done && first.value.length <= 32768)
  const meta = JSON.parse(new TextDecoder().decode(first.value))
  // The original stream was disturbed by the metadata read. A Response
  // needs an untouched stream, including cancellation and backpressure.
  const bodyStream = new ReadableStream({
    async pull(controller) {
      const chunk = await reader.read()
      if (chunk.done) controller.close()
      else controller.enqueue(chunk.value)
    },
    cancel: reason => reader.cancel(reason),
  })
  return {status:meta.status, headers:new Headers(meta.headers), stream:bodyStream}
}

async function drain(stream) {
  const reader = stream.getReader()
  while (!(await reader.read()).done) { /* verify the final record */ }
}

// Authenticate the complete pair/enter response before committing a new
// identity. A bad link or unauthenticated reply cannot replace a saved pin.
let active, renewal

async function start({link, label}) {
  const saved = home ? await identity() : active
  if (!Object.keys(link).length) {
    requireOK(home && saved)
    return
  }
  requireOK(location.pathname === "/sw-" + link.h + ".js")
  requireOK(/^[a-z0-9]{34,58}\.[a-z0-9.-]+$/.test(link.n) && /^[A-Za-z0-9_-]{87}$/.test(link.k))
  requireOK(!saved || saved.pin === link.k && saved.name === link.n)
  requireOK(home ? /^[A-Z2-9]{8}$/.test(link.c) && label : /^[a-f0-9]{64}$/.test(link.p))
  if (!home) requireOK(/^[a-f0-9]{64}$/.test(link.b))
  const keys = !home && saved?.binding === link.b ? saved.keys : await crypto.subtle.generateKey(
    {name:"ECDSA", namedCurve:"P-256"}, false, ["sign","verify"])
  const profile = {name:link.n, pin:link.k, binding:link.b, keys}
  const response = home
    ? await request(profile, "/.webapps/pair", "POST", {"content-type":"application/x-www-form-urlencoded"},
        utf8.encode(new URLSearchParams({name:label, code:link.c}).toString()))
    : await request(profile, "/.webapps/enter?pass=" + encodeURIComponent(link.p), "GET", {}, new Uint8Array())
  await drain(response.stream)
  requireOK(response.status === 303 && response.headers.get("location") === (home ? "/" : "/.webapps/launch"))
  if (home) {
    // Retain the previously approved identity until the owner accepts
    // the new pairing. Another attempt must never be rolled back here.
    const previous = saved?.attempt ? saved.previous : saved
    await identity({...profile, previous, attempt:crypto.randomUUID()})
  } else {
    active = {...profile, parent:link.o, renewAt:Date.now() + 4 * 60 * 1000}
    renewal?.resolve(active)
  }
}

// A suspended worker loses its private key. Its fixed launch page can
// request another pass from the open Home pane. No client chooses an app,
// and no key or credential is sent in a window message.
async function appIdentity() {
  if (active && Date.now() < active.renewAt) return active
  if (!renewal) {
    let resolve, reject
    const pending = new Promise((yes,no) => { resolve=yes; reject=no })
    const timer = setTimeout(reject, 20000)
    renewal = {resolve, pending:pending.finally(() => {clearTimeout(timer); renewal = null})}
    self.clients.matchAll({type:"window"}).then(windows => {
      const page = windows.find(w => new URL(w.url).pathname === "/")
      if (page) page.postMessage("webapps:renew")
      else reject()
    }, reject)
  }
  return renewal.pending
}

// Two panes may open the same origin together. Finish committing the
// first key before the next launch decides whether to reuse it.
let opening = Promise.resolve()
self.addEventListener("message", event => {
  const port = event.ports[0]
  if (!port || event.origin !== location.origin || event.source?.type !== "window" ||
      new URL(event.source.url).pathname !== "/") return
  if (event.data?.claim) {
    event.waitUntil(self.clients.claim().then(() => port.postMessage(true), () => port.postMessage(false)))
    return
  }
  opening = opening.then(async () => {
    if (home && event.data?.version) {
      const saved = await identity()
      if (!saved) return true
      const reply = await request(saved, "/.webapps/worker", "GET", {}, new Uint8Array())
      await drain(reply.stream)
      // A pending or forgotten device must still reach the approval or
      // recovery screen. Its current worker cannot authorize an update.
      if (reply.status === 401) return true
      const hash = reply.headers.get("x-webapps-worker")
      requireOK(reply.status === 204 && /^[\w-]{43}$/.test(hash))
      return hash
    }
    if (!home && event.data?.room) {
      requireOK(active && active.parent === event.data.home)
      const reply = await request(active, "/.webapps/launch", "GET", {}, new Uint8Array())
      await drain(reply.stream)
      requireOK(reply.status === 302)
      return reply.headers.get("location")
    }
    await start(event.data)
    return true
  }).then(result => port.postMessage(result), () => port.postMessage(false))
  event.waitUntil(opening)
})

async function landing() {
  const js = startPage.split("<script>")[1].split("</script>")[0]
  const hash = btoa(String.fromCharCode(...new Uint8Array(await crypto.subtle.digest("SHA-256", utf8.encode(js)))))
  const parent = home ? "'none'" : "https://*." + location.hostname.slice(28)
  return new Response(startPage, {headers:{
    "Content-Type":"text/html; charset=utf-8", "Cache-Control":"no-store", "Referrer-Policy":"no-referrer",
    "Content-Security-Policy":"default-src 'none'; base-uri 'none'; form-action 'none'; style-src 'unsafe-inline'; script-src 'sha256-" + hash + "'; connect-src 'self'; worker-src 'self'; frame-ancestors " + parent,
  }})
}

async function readBody(r) {
  if (!r.body) return new Uint8Array()
  const reader = r.body.getReader()
  let size = 0
  const chunks = []
  for (;;) {
    const part = await reader.read()
    if (part.done) break
    size += part.value.length
    if (size > 64 * 1024 * 1024) {
      await reader.cancel()
      throw new Error("Request too large")
    }
    chunks.push(part.value)
  }
  if (chunks.length === 1) return chunks[0]
  const data = new Uint8Array(size)
  let i = 0
  for (const chunk of chunks) {
    data.set(chunk, i)
    i += chunk.length
  }
  return data
}

async function forward(event, url) {
  const r = event.request
  const navigation = r.mode === "navigate"
  if (navigation && url.pathname === "/" && !url.search) return landing()
  requireOK(navigation ? r.method === "GET" : !!event.clientId)
  const profile = home ? await identity() : await appIdentity()
  requireOK(profile)
  if (!home && url.pathname === "/.webapps/home" && !navigation && r.method === "GET") {
    return new Response(profile.parent, {headers:{"Cache-Control":"no-store"}})
  }
  const path = home && url.pathname === "/.webapps/home" ? "/" : url.pathname + url.search
  const input = {}
  for (const field of fields) if (r.headers.has(field)) input[field] = r.headers.get(field)
  const body = await readBody(r)
  const {status, headers, stream} = await request(profile, path, r.method, input, body, r.signal)
  if (home && navigation && path === "/" && profile.attempt) {
    if (status === 200) {
      const {attempt, previous, ...approved} = profile
      await identity(approved, attempt)
    } else if (status === 401 && profile.previous) {
      await drain(stream)
      await identity(profile.previous, profile.attempt)
      return Response.redirect(location.origin + "/", 303)
    }
  }
  headers.set("Cache-Control","no-store")
  if ([301,302,303,307,308].includes(status)) {
    await drain(stream)
    const target = new URL(headers.get("location"), url)
    requireOK(target.origin === location.origin ||
      home && path.startsWith("/.webapps/open/") && target.protocol === "https:" &&
      /^a[a-z2-7]{26}$/.test(target.hostname.split(".")[0]) && target.host.slice(27) === location.host.slice(27) &&
      target.pathname === "/" && !target.search && new URLSearchParams(target.hash.slice(1)).get("o") === location.origin)
    return Response.redirect(target, status)
  }
  if (r.method === "HEAD" || [204,205,304].includes(status)) {
    await drain(stream)
    return new Response(null,{status,headers})
  }
  return new Response(stream, {status,headers})
}

self.addEventListener("fetch", event => {
  const url = new URL(event.request.url)
  if (url.origin !== location.origin) return
  // Only a bootstrap page can preflight another immutable worker. Do not
  // leak a private URL, request headers or a referrer to the static host.
  if (/^\/sw-[\w-]{43}\.js$/.test(url.pathname) && url.href === location.origin + url.pathname &&
      event.request.method === "GET" && event.request.credentials === "omit") {
    event.respondWith(self.clients.get(event.clientId).then(client => {
      requireOK(client && new URL(client.url).pathname === "/")
      return fetch(url.href, {credentials:"omit", cache:"no-store", redirect:"error", referrerPolicy:"no-referrer"})
    }))
    return
  }
  // Never retry a failed private request on the static server.
  event.respondWith(forward(event,url).catch(() => Response.error()))
})
