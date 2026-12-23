import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
export default defineConfig({
  plugins: [react()],
  server: { proxy: { '/panel/api': 'http://127.0.0.1:9090' } },
  build: { outDir: 'dist', emptyOutDir: true, chunkSizeWarningLimit: 1000,
    // every lazily loaded page is a management page (see App.tsx); the server hides assets/admin/ on the customer domain
    rollupOptions: { output: { chunkFileNames: 'assets/admin/[name]-[hash].js' } } },
})
