// A worker that computes the SHA-256 of a file, a piece at a time. Browsers have
// this built in, but only for pages that came by HTTPS, and only for what fits in
// memory. It is given a file, and says how far it has got, and in the end the hash.
"use strict";

const K = new Int32Array(64), H = new Int32Array(8);
{
  // They come from the fractions of the square and cube roots of the first primes.
  // Whole numbers are used to find them, because a number here has too few bits.
  const root = (n, power) => {
    let low = 0n, high = 1n << 40n; // of n's root, times 2^32
    const whole = BigInt(n) << (32n * BigInt(power));
    while (high - low > 1n) {
      const middle = (low + high) >> 1n;
      if (middle ** BigInt(power) <= whole) low = middle;
      else high = middle;
    }
    return Number(BigInt.asIntN(32, low));
  };
  for (let n = 2, i = 0; i < 64; n++) {
    let prime = true;
    for (let d = 2; d * d <= n; d++) if (n % d === 0) prime = false;
    if (!prime) continue;
    if (i < 8) H[i] = root(n, 2);
    K[i++] = root(n, 3);
  }
}

class Sha256 {
  state = H.slice();
  words = new Int32Array(64);
  rest = new Uint8Array(64); // what does not fill a block yet
  length = 0;

  add(data) {
    let at = 0;
    const held = this.length % 64;
    this.length += data.length;
    if (held > 0) {
      const some = data.subarray(0, 64 - held);
      this.rest.set(some, held);
      if (held + some.length < 64) return;
      this.blocks(this.rest, 0, 64);
      at = some.length;
    }
    const end = data.length - ((data.length - at) % 64);
    this.blocks(data, at, end);
    this.rest.set(data.subarray(end));
  }

  // Each step is cut down to 32 bits, which looks needless, but lets browsers use
  // whole numbers throughout. It makes this more than twice as fast.
  blocks(data, from, to) {
    const w = this.words, s = this.state;
    for (let at = from; at < to; at += 64) {
      for (let i = 0, j = at; i < 16; i++, j += 4) w[i] = (data[j] << 24) | (data[j + 1] << 16) | (data[j + 2] << 8) | data[j + 3];
      for (let i = 16; i < 64; i++) {
        const x = w[i - 15], y = w[i - 2];
        const p = (x >>> 7 | x << 25) ^ (x >>> 18 | x << 14) ^ (x >>> 3);
        const q = (y >>> 17 | y << 15) ^ (y >>> 19 | y << 13) ^ (y >>> 10);
        w[i] = (((w[i - 16] + p) | 0) + ((w[i - 7] + q) | 0)) | 0;
      }
      let a = s[0], b = s[1], c = s[2], d = s[3], e = s[4], f = s[5], g = s[6], h = s[7];
      for (let i = 0; i < 64; i++) {
        const p = (e >>> 6 | e << 26) ^ (e >>> 11 | e << 21) ^ (e >>> 25 | e << 7);
        const q = (a >>> 2 | a << 30) ^ (a >>> 13 | a << 19) ^ (a >>> 22 | a << 10);
        const t = (((h + p) | 0) + (((g ^ (e & (f ^ g))) + ((K[i] + w[i]) | 0)) | 0)) | 0;
        const u = (q + ((a & b) | (c & (a | b)))) | 0;
        h = g; g = f; f = e; e = (d + t) | 0;
        d = c; c = b; b = a; a = (t + u) | 0;
      }
      s[0] += a; s[1] += b; s[2] += c; s[3] += d; s[4] += e; s[5] += f; s[6] += g; s[7] += h;
    }
  }

  hex() {
    const length = this.length, held = length % 64;
    const end = new Uint8Array((held < 56 ? 64 : 128) - held);
    end[0] = 0x80;
    new DataView(end.buffer).setBigUint64(end.length - 8, BigInt(length) * 8n);
    this.add(end);
    return [...this.state].map((x) => (x >>> 0).toString(16).padStart(8, "0")).join("");
  }
}

const piece = 4 << 20;

self.onmessage = async ({ data: file }) => {
  try {
    const hash = new Sha256();
    const read = async (at) => new Uint8Array(await file.slice(at, at + piece).arrayBuffer());
    let next = read(0);
    for (let at = 0; at < file.size;) {
      const data = await next;
      if (data.length !== Math.min(piece, file.size - at)) throw new Error("the file is shorter than it was");
      at += data.length;
      next = read(at); // while this piece is worked on
      next.catch(() => {}); // it is dealt with when its turn comes
      hash.add(data);
      self.postMessage({ done: at });
    }
    await next;
    self.postMessage({ hash: hash.hex() });
  } catch (err) {
    self.postMessage({ error: String(err) });
  }
};
