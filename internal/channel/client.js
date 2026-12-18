// One authenticated exchange per request. Only ephemeral public material
// goes over the first POST. Device identity and payload wait for the pin.
export async function exchange(url, serverKey, deviceKeys, data, signal) {
    const { subtle } = crypto
    const target = new URL(url)
    const { origin } = location
    const check = valid => { if (!valid) throw new Error("Channel unavailable") }
    check(target.protocol === "https:" || (target.protocol === "http:" && target.hostname === "127.0.0.1"))
    check(origin && origin !== "null" && target.href === target.origin + target.pathname)
    check(serverKey instanceof Uint8Array && serverKey.length === 65)
    check(data instanceof Uint8Array && data.length <= 64 * 1024 * 1024 + 32768)
    const signing = deviceKeys.privateKey
    check(!signing.extractable && signing.algorithm.name === "ECDSA" && signing.algorithm.namedCurve === "P-256")

    const utf8 = text => new TextEncoder().encode(text)
    const join = (...parts) => {
        const result = new Uint8Array(parts.reduce((n, a) => n + a.length, 0))
        let offset = 0
        for (const part of parts) {
            result.set(part, offset)
            offset += part.length
        }
        return result
    }
    const digest = async (...parts) => new Uint8Array(await subtle.digest("SHA-256", join(...parts)))
    const raw = async key => new Uint8Array(await subtle.exportKey("raw", key))
    const ecdsa = { name: "ECDSA", hash: "SHA-256" }
    const ecdh = { name: "ECDH", namedCurve: "P-256" }
    const pin = await subtle.importKey("raw", serverKey, { name: "ECDSA", namedCurve: "P-256" }, false, ["verify"])

    // Bound every read, including the unauthenticated server hello. HTTP
    // chunk boundaries need not coincide with encrypted record boundaries.
    async function post(body) {
        const response = await fetch(target.href, {
            method: "POST", mode: "cors", credentials: "omit", redirect: "error",
            referrerPolicy: "no-referrer", cache: "no-store", signal,
            headers: { "Content-Type": "application/octet-stream" }, body,
        })
        const reader = response.body?.getReader()
        const cancel = () => reader?.cancel().catch(() => {})
        if (!reader || response.status !== 200 || response.headers.get("Content-Type") !== "application/octet-stream") {
            await cancel()
            check(false)
        }
        let chunk = new Uint8Array()
        async function take(n) {
            const bytes = new Uint8Array(n)
            for (let i = 0; i < n;) {
                if (!chunk.length) {
                    const { done, value } = await reader.read()
                    check(!done)
                    chunk = value
                }
                const size = Math.min(n - i, chunk.length)
                bytes.set(chunk.subarray(0, size), i)
                i += size
                chunk = chunk.subarray(size)
            }
            return bytes
        }
        const end = async () => check(!chunk.length && (await reader.read()).done)
        return { take, end, cancel }
    }

    const ephemeral = await subtle.generateKey(ecdh, false, ["deriveBits"])
    const client = await raw(ephemeral.publicKey)
    const hello = await post(join(Uint8Array.of(1), client))
    let server, signature
    try {
        server = await hello.take(65)
        signature = await hello.take(64)
        await hello.end()
    } finally {
        await hello.cancel()
    }
    const version = "WebApps channel v1 P256 HKDF-SHA256 AES256GCM\0"
    const binding = await digest(utf8(version + target.host + "\0" + target.pathname + "\0" + origin + "\0"), serverKey)
    const transcript = join(binding, client, server)
    check(await subtle.verify(ecdsa, pin, signature, transcript))
    const id = await digest(transcript)
    const peer = await subtle.importKey("raw", server, ecdh, false, [])
    const secret = await subtle.deriveBits({ name: "ECDH", public: peer }, ephemeral.privateKey, 256)
    const base = await subtle.importKey("raw", secret, "HKDF", false, ["deriveKey"])
    new Uint8Array(secret).fill(0)
    const key = (label, use) => subtle.deriveKey(
        { name: "HKDF", hash: "SHA-256", salt: id, info: utf8(label) },
        base, { name: "AES-GCM", length: 256 }, false, [use])
    const device = await raw(deviceKeys.publicKey)
    const proof = join(utf8("WebApps device proof v1\0"), id, device, await digest(data))
    const signed = new Uint8Array(await subtle.sign(ecdsa, signing, proof))
    const iv = new Uint8Array(12)
    const sealed = await subtle.encrypt({ name: "AES-GCM", iv, additionalData: id },
        await key("request", "encrypt"), join(device, signed, data))
    const reply = await key("reply", "decrypt")
    const stream = await post(join(Uint8Array.of(2), id, new Uint8Array(sealed)))
    let count = 0, total = 0
    return new ReadableStream({
        async pull(controller) {
            try {
                const header = await stream.take(4)
                const length = new DataView(header.buffer).getUint32(0)
                total += length
                check(count < 2 ** 20 && length <= 65536 && total <= 2 ** 30)
                new DataView(iv.buffer).setUint32(8, count++)
                const plain = await subtle.decrypt({ name: "AES-GCM", iv, additionalData: header },
                    reply, await stream.take(length + 16))
                if (length === 0) {
                    await stream.end()
                    controller.close()
                } else {
                    controller.enqueue(new Uint8Array(plain))
                }
            } catch (error) {
                await stream.cancel()
                throw error
            }
        },
        cancel: stream.cancel,
    })
}
