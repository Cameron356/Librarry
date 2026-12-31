import { defineConfig } from 'vite';

// Relative base ('./') so the built dist can be embedded in the Go binary and
// served from / or from an api.base_path prefix (e.g. /librarry/).
export default defineConfig({
  base: './',
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    target: 'es2020',
    sourcemap: false,
    assetsDir: 'assets',
  },
  server: {
    host: '127.0.0.1',
    port: 5173,
    proxy: {
      // `npm run dev` talks to a local `librarry serve` on 127.0.0.1:8080.
      '/api': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: false,
        ws: false,
      },
    },
  },
  preview: {
    host: '127.0.0.1',
    port: 4173,
    proxy: {
      // `npm run preview` also proxies /api to a local `librarry serve` on 8080.
      '/api': {
        target: 'http://127.0.0.1:8080',
        changeOrigin: false,
        ws: false,
      },
    },
  },
});
