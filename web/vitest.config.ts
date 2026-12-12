import { defineConfig } from 'vitest/config';
import path from 'node:path';

export default defineConfig({
  resolve: {
    alias: {
      '@canvas-engine': path.resolve(__dirname, 'packages/canvas-engine/src'),
      '@': path.resolve(__dirname, 'src'),
    },
  },
  test: {
    fileParallelism: false,
  },
});
