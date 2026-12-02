import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'
import { mkdirSync, writeFileSync } from 'node:fs'
import { resolve } from 'node:path'

const outDir = resolve(import.meta.dirname, '../internal/console/dist')

// emptyOutDir wipes the Go embed directory; recreate the tracked .keep file so
// `go build` keeps working from a clean checkout and git stays clean.
function keepFile(): Plugin {
  return {
    name: 'cloudify-keep-file',
    apply: 'build',
    closeBundle() {
      mkdirSync(outDir, { recursive: true })
      writeFileSync(resolve(outDir, '.keep'), '')
    },
  }
}

// The console only renders Iconsax's Bulk variant (see src/icons.tsx). Each icon
// module bundles all six variants; stub the other five so they are not shipped.
function iconsaxBulkOnly(): Plugin {
  const variant = /var (Bold|Broken|Linear|Outline|TwoTone) = function \1\(_ref\d*\) \{[\s\S]*?\n\};\n/g
  const iconModule = /[\\/]iconsax-reactjs[\\/]dist[\\/]esm[\\/][A-Z]\w*\.js$/
  return {
    name: 'cloudify-iconsax-bulk-only',
    enforce: 'pre',
    transform(code, id) {
      if (!iconModule.test(id)) return null
      return { code: code.replace(variant, 'var $1 = function $1() {\n  return null;\n};\n'), map: null }
    },
  }
}

export default defineConfig({
  plugins: [iconsaxBulkOnly(), react(), keepFile()],
  build: {
    outDir,
    emptyOutDir: true,
    sourcemap: false,
    chunkSizeWarningLimit: 900,
  },
  server: {
    port: 5173,
    proxy: {
      // Keep the Host header (no changeOrigin) so WebAuthn origin checks match the dev URL.
      '/api': { target: process.env.CLOUDIFY_API ?? 'http://127.0.0.1:7080', ws: true },
    },
  },
})
