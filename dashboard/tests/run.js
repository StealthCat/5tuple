'use strict';
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { execFileSync } = require('node:child_process');

const root = path.resolve(__dirname, '..');
const browser = process.argv[2] === 'browser';
const update = process.argv[3] === '--update';
const suites = [
  { name: 'viewer', dir: '.', unit: 'core.test.js' },
  { name: 'shared UI', dir: 'ui', unit: 'ui.test.js' },
  // Enable these on the first checkout containing each component. Never
  // decide by test-file existence: a missing entry point must fail CI.
  { name: 'shell', dir: 'shell', unit: 'view.test.js', incoming: true },
  { name: 'table', dir: 'table', incoming: true },
  { name: 'charts', dir: 'charts', unit: 'model.test.js', incoming: true }
];

function run(work, env) {
  for (const { name, dir, unit, incoming } of suites) {
    if (!browser && !unit) continue;
    if (incoming && !fs.existsSync(path.join(root, dir))) {
      console.log('[dashboard] ' + name + ' has not landed in this checkout');
      continue;
    }
    const file = path.join(dir, 'tests', browser ? 'browser.js' : unit);
    const args = browser ? ['--require', './tests/offline.js', file] : ['--test', file];
    console.log('[dashboard] ' + name + ' ' + process.argv[2] + ' — ' + file);
    execFileSync(process.execPath, args, { cwd: work, env, stdio: 'inherit' });
    if (browser) {
      const shots = path.join(work, dir, 'screenshots');
      if (!fs.existsSync(shots) || !fs.readdirSync(shots).some(file => file.endsWith('.png'))) {
        throw new Error(name + ' browser suite produced no screenshots');
      }
    }
  }
}

function browsers() {
  // The component scripts write relative to __dirname. Run the real scripts
  // from an isolated tree, without copying previous screenshots or dependencies.
  const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'flowwatch-dashboard-'));
  try {
    const work = path.join(temp, 'dashboard');
    fs.cpSync(root, work, {
      recursive: true,
      filter: src => !['node_modules', 'screenshots'].includes(path.basename(src))
    });
    const env = { ...process.env, NODE_PATH: require.resolve.paths('playwright').join(path.delimiter) };
    delete env.UPDATE_SNAPSHOTS;
    delete env.NO_SCREENSHOTS;
    run(work, env);
    if (update) {
      for (const { dir } of suites) {
        const shots = path.join(work, dir, 'screenshots');
        if (fs.existsSync(shots)) fs.cpSync(shots, path.join(root, dir, 'screenshots'), { recursive: true });
      }
    }
  } finally {
    fs.rmSync(temp, { recursive: true, force: true, maxRetries: 3 });
  }
}

if (browser) browsers();
else run(root, process.env);
