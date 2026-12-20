import path from 'node:path';
import { defineConfig } from 'vitest/config';

// Vitest config lives in its own file so the production `vite.config.ts`
// stays free of test-only concerns (jsdom, setup files, etc).
//
// `jsdom` is the environment because most tests under `src/` reach into
// React Testing Library at some point — pure-function suites pay a small
// fixed cost (a few ms per file) but the alternative of per-file
// `@vitest-environment` comments fragments quickly.
// Vitest's own budgets are five and ten seconds, which is what a developer
// machine with a free core needs. A shared runner takes several times as long
// for the same work, so the default turns "the runner is busy" into a wall of
// red that says nothing about the product. They must also stay above the
// Testing Library wait budget in vitest.setup.ts, or a failing findBy is killed
// with its test and loses its error and DOM dump. A long budget costs nothing
// on a passing test — only a failing one waits it out.
const TEST_TIMEOUT = 30_000;
const HOOK_TIMEOUT = 60_000;

export default defineConfig({
    resolve: {
        alias: {
            '@': path.resolve(__dirname, './src'),
        },
    },
    test: {
        environment: 'jsdom',
        globals: false,
        hookTimeout: HOOK_TIMEOUT,
        // e2e/**/*.unit.test.ts = pure e2e-helper logic (no browser); Playwright
        // specs are *.spec.ts and stay out of vitest.
        include: ['src/**/*.{test,spec}.{ts,tsx}', 'e2e/**/*.unit.test.ts'],
        setupFiles: ['./vitest.setup.ts'],
        testTimeout: TEST_TIMEOUT,
    },
});
