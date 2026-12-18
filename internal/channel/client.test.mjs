// WebCrypto against the actual Go handler. Simulate a gateway that can
// modify either HTTP leg, but has neither endpoint's private key.
import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { exchange } from "./client.js"

const { subtle } = crypto
const [url, pin] = readFileSync(0, "utf8").split("\n")
globalThis.location = { origin: "https://page.test" }
const server = new Uint8Array(Buffer.from(pin, "hex"))
const generate = () => subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, false, ["sign", "verify"])
const device = await generate()
const point = async key => new Uint8Array(await subtle.exportKey("raw", key.publicKey))
const pub = await point(device)
const bytes = text => new TextEncoder().encode(text)
const marker = bytes("synthetic-private-channel-content")
const expect = new Uint8Array([...pub, ...marker])
const fetchHTTP = globalThis.fetch
const run = async (data = marker, key = server, pair = device, signal) => {
    const stream = await exchange(url, key, pair, data, signal)
    return new Uint8Array(await new Response(stream).arrayBuffer())
}

let tamper, recorded, secondPosts = 0
globalThis.fetch = async (target, init) => {
    assert.equal(target, url)
    assert.equal(init.redirect, "error")
    assert.equal(init.credentials, "omit")
    assert.equal(init.referrerPolicy, "no-referrer")
    const body = init.body
    assert(!Buffer.from(body).includes(marker))
    assert(!Buffer.from(body).includes(pub))
    const opening = body[0] === 1
    if (!opening) secondPosts++
    const changeOrigin = tamper === (opening ? "hello origin" : "request origin")
    init.headers.Origin = changeOrigin ? "https://other.test" : location.origin
    if (!opening) {
        if (tamper === "request tag") body[body.length - 1] ^= 1
        if (tamper === "selector") body[1] ^= 1
        if (tamper === "request path") target += "/other"
        if (tamper === "race") {
            const copies = await Promise.all(Array.from({ length: 12 }, () => fetchHTTP(target, init)))
            assert.equal(copies.filter(x => x.status === 400).length, 11)
            return copies.find(x => x.status === 200)
        }
    }
    const res = await fetchHTTP(target, init)
    if (!tamper || !res.ok) return res
    let b = new Uint8Array(await res.arrayBuffer())
    assert(!Buffer.from(b).includes(marker))
    assert(!Buffer.from(b).includes(pub))
    if (opening) {
        if (tamper === "hello signature") b[b.length - 1] ^= 1
        if (tamper === "record") recorded = b
        if (tamper === "replay hello") b = recorded
        if (tamper === "extra hello") b = new Uint8Array([...b, 0])
    } else {
        // The reply sends a device point, echo and authenticated EOF.
        const first = pub.length + 20
        if (tamper === "reply tag") b[first - 1] ^= 1
        if (tamper === "reply size") b[0] = 255
        if (tamper === "final tag") b[b.length - 1] ^= 1
        if (tamper === "truncated") b = b.slice(0, -20)
        if (tamper === "extra reply") b = new Uint8Array([...b, 0])
        if (tamper === "replayed record") b = new Uint8Array([...b.slice(0, first), ...b])
        if (tamper === "reordered") b = new Uint8Array([...b.slice(first, -20), ...b.slice(0, first), ...b.slice(-20)])
    }
    if (tamper === "fragmented") {
        return new Response(new ReadableStream({
            start(controller) {
                for (const value of b) controller.enqueue(Uint8Array.of(value))
                controller.close()
            },
        }), { headers: res.headers })
    }
    return new Response(b, { headers: res.headers })
}

for (tamper of ["record", "fragmented", "race"]) assert.deepEqual(await run(), expect)
const before = secondPosts
tamper = ""
await assert.rejects(run(marker, await point(await generate())))
for (tamper of ["hello signature", "extra hello", "replay hello", "hello origin"]) {
    await assert.rejects(run(), undefined, tamper)
}
assert.equal(secondPosts, before, "no signed request until the server proves its identity")
tamper = ""
await assert.rejects(run(marker, server, { publicKey: (await generate()).publicKey, privateKey: device.privateKey }))
for (tamper of ["selector", "request tag", "request path", "request origin", "reply tag", "reply size",
    "truncated", "extra reply", "final tag", "replayed record", "reordered"]) {
    await assert.rejects(run(), undefined, tamper)
}
tamper = ""
await assert.rejects(run(bytes("abort")))
await assert.rejects(run(new Uint8Array(64 * 1024 * 1024 + 32768 + 1)))
assert.deepEqual(await run(bytes("empty")), new Uint8Array())
await Promise.all(Array.from({ length: 20 }, async (_, i) => {
    const keys = await generate()
    const payload = new Uint8Array(131072 + i).fill(i)
    const output = await run(payload, server, keys)
    assert.deepEqual(output.slice(0, pub.length), await point(keys))
    assert.deepEqual(output.slice(pub.length), payload)
}))
const reader = (await exchange(url, server, device, bytes("wait"))).getReader()
assert.deepEqual((await reader.read()).value, pub)
await reader.cancel()
