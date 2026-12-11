import react from '@vitejs/plugin-react';
import { defineConfig } from 'vite';
import { fileURLToPath } from 'node:url';

export default defineConfig({
  plugins: [react({ babel: { plugins: [['babel-plugin-styled-components', { ssr: false }]] } })],
  resolve: {
    alias: {
      design: fileURLToPath(new URL('./vendor/teleport/design', import.meta.url)),
      teleport: fileURLToPath(new URL('./vendor/teleport/teleport', import.meta.url)),
      shared: fileURLToPath(new URL('./vendor/teleport/shared', import.meta.url)),
    },
    dedupe: ['react', 'react-dom', 'styled-components', '@emotion/react'],
  },
  server: { proxy: { '/api': 'http://127.0.0.1:7777' } },
  build: {
    outDir: '../internal/swarm/dashboard',
    emptyOutDir: true,
    assetsInlineLimit: 0,
    license: { fileName: 'THIRD_PARTY_NOTICES.txt' },
    rolldownOptions: {
      output: { entryFileNames: 'observer.js', assetFileNames: asset => asset.names?.some(n => n.endsWith('.css')) ? 'observer.css' : 'assets/[name]-[hash][extname]' },
    },
  },
});
