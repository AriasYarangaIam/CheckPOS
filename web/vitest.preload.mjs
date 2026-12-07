import { createRequire } from 'node:module'

// jsdom@30 depends on undici@8, which unconditionally binds zlib.createZstdDecompress
// at module load time (added in Node >= 22.15 / >= 22.19). On Node 22.14.x this
// property is undefined and crashes every worker before any test runs.
const require = createRequire(import.meta.url)
const zlib = require('node:zlib')

if (typeof zlib.createZstdDecompress !== 'function') {
  zlib.createZstdDecompress = () => {
    throw new Error('zstd decompression is not supported on this Node.js version')
  }
}
