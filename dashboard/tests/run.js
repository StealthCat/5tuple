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
  { name: 'onboarding', dir: 'onboarding', unit: 'source.test.js', capture: 'env' },
  { name: 'account', dir: 'account', unit: 'session.test.js', capture: 'flag' },
  { name: 'live account', dir: 'account/live', unit: 'session.test.js', capture: 'flag' },
  { name: 'shell', dir: 'shell', unit: 'view.test.js' },
  { name: 'table', dir: 'table' },
  { name: 'charts', dir: 'charts', unit: 'model.test.js' },
  { name: 'overview', dir: 'pages/overview', unit: 'model.test.js', capture: 'flag' },
  { name: 'flows', dir: 'pages/flows', unit: 'model.test.js', capture: 'flag' },
  { name: 'devices', dir: 'pages/devices', unit: 'model.test.js', capture: 'flag' },
  { name: 'collector health', dir: 'pages/health', unit: 'model.test.js', capture: 'flag' },
  { name: 'alerts', dir: 'features/alerts', unit: 'model.test.js', capture: 'flag' },
  { name: 'networks', dir: 'features/networks', unit: 'model.test.js', capture: 'flag' },
  { name: 'conversations', dir: 'features/conversations', unit: 'model.test.js', capture: 'flag' },
  { name: 'protocols', dir: 'features/protocols', unit: 'model.test.js', capture: 'flag' }
];

function run(work, env) {
  for (const { name, dir, unit, capture } of suites) {
    if (!browser && !unit) continue;
    const file = path.join(dir, 'tests', browser ? 'browser.js' : unit);
    const args = browser ? ['--require', './tests/offline.js', file] : ['--test', file];
    console.log('[dashboard] ' + name + ' ' + process.argv[2] + ' — ' + file);
    const childEnv = { ...env };
    if (browser && update) {
      if (capture === 'env') childEnv.UPDATE_SCREENSHOTS = '1';
      if (capture === 'flag') args.push('--update');
    }
    execFileSync(process.execPath, args, { cwd: work, env: childEnv, stdio: 'inherit' });
    if (browser) {
      const shots = path.join(work, dir, 'screenshots');
      const wrote = fs.existsSync(shots) && fs.readdirSync(shots).some(file => file.endsWith('.png'));
      if (capture && !update) {
        if (wrote) throw new Error(name + ' wrote screenshots without opt-in');
      } else if (!wrote) {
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
    delete env.UPDATE_SCREENSHOTS;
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
