import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: 'tests',
  workers: 1,
  use: {
    baseURL: 'https://filefindagent.test',
    viewport: { width: 1000, height: 680 },
    reducedMotion: 'reduce',
    channel: process.env.PLAYWRIGHT_CHANNEL || 'msedge',
  },
})
