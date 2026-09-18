import { fileURLToPath } from 'node:url'
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

const aframeUMD = fileURLToPath(new URL('./node_modules/aframe/dist/aframe-master.min.js', import.meta.url))

// The app is served by the Go server under /web/ (see web/fs.go).
export default defineConfig({
  base: '/web/',
  plugins: [react(), tailwindcss()],
  resolve: {
    // A-Frame owns the only Three.js dependency used by the WebXR player.
    dedupe: ['three'],
    alias: {
      'xbvr-aframe-umd': aframeUMD,
    },
  },
  build: {
    outDir: 'dist',
    // A-Frame is a deliberately lazy chunk (~1.32 MB, only loaded when the
    // WebXR player first opens); raise the default so it doesn't warn.
    chunkSizeWarningLimit: 1500,
  },
  server: {
    port: 5174,
    proxy: {
      '/api': { target: 'http://localhost:9999', changeOrigin: true },
      '/img': { target: 'http://localhost:9999', changeOrigin: true },
      '/imghm': { target: 'http://localhost:9999', changeOrigin: true },
      '/heresphere': { target: 'http://localhost:9999', changeOrigin: true },
      '/download': { target: 'http://localhost:9999', changeOrigin: true },
      '/ws': { target: 'ws://localhost:9999', ws: true }
    }
  }
})
