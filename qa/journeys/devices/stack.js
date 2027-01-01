'use strict';
// A throwaway copy of the real services on loopback: ClickHouse, the summary history and flowwatch-api. Made-up events only.
const { execFile, execFileSync, spawn } = require('node:child_process'), { randomBytes } = require('node:crypto'), fs = require('node:fs'), net = require('node:net'), os = require('node:os'), path = require('node:path');
const ROOT = path.resolve(__dirname, '../../..'), IMAGE = 'clickhouse/clickhouse-server:25.8@sha256:0152dd511befe6a2c2ef53e930726179669b08116da78500b37c51c96ff5ee77';
const SOURCE = '0'.repeat(31) + '1', MIN = 60000, sleep = ms => new Promise(r => setTimeout(r, ms));
const secret = () => randomBytes(16).toString('hex'), iso = t => new Date(t).toISOString(), stamp = t => iso(t).replace('T', ' ').replace('Z', '');
const sh = (cmd, args, o = {}) => execFileSync(cmd, args, { encoding: 'utf8', stdio: ['pipe', 'pipe', 'pipe'], ...o });
const port = () => new Promise(done => { const s = net.createServer().listen(0, '127.0.0.1', () => { const p = s.address().port; s.close(() => done(p)); }); });

// Every event is listed here, so the expected numbers come from this list and never from the database.
const HOST = { busy: '192.0.2.14', silent: '192.0.2.15', large: '192.0.2.16', six: '2001:db8::a1b2:c3d4:e5f6:1234' }, EARLY = '198.51.100.50', LATE = '198.51.100.51';
function events(from, to) {
  const list = [], add = (at, a, b, bytes, packets, protocol) => list.push({ at, src: list.length % 3 ? a : b, dst: list.length % 3 ? b : a, bytes, packets, protocol });
  const inside = () => from + 1000 + (list.length * 104729) % (to - from - 2000);
  for (let peer = 1; peer <= 10; peer++) for (let i = 0; i < 13 - peer; i++) add(inside(), HOST.busy, '198.51.100.' + peer, 1000n + BigInt(list.length), 1 + i, [6, 17, 1][(peer + i) % 3]);
  add(from - 1, HOST.busy, EARLY, 7000000n, 70, 6); add(from, HOST.busy, '198.51.100.1', 11n, 1, 6);       // just outside and just inside the start
  add(to - 1, HOST.busy, '198.51.100.1', 13n, 1, 6); add(to, HOST.busy, LATE, 9000000n, 90, 6);             // the end itself is outside
  for (let i = 0; i < 5; i++) add(inside(), HOST.silent, '203.0.113.5', null, 2, 17);                       // bytes never reported
  for (const b of [2n ** 64n - 1n, 2n ** 64n - 1n, null]) add(inside(), HOST.large, '203.0.113.6', b, 3, 6); // beyond 64 bits, and partly reported
  for (let i = 0; i < 7; i++) add(inside(), HOST.six, '2001:db8:1::3', 500n, 4, 6);
  return list;
}

// Runs every step, also after one failed, and then says which ones did.
async function teardown(steps, first = null) {
  const failed = [];
  for (const [name, run] of steps) try { await run(); } catch (e) { failed.push(`${name}: ${String(e.message).split('\n')[0]}`); }
  if (failed.length) throw new Error([first && String(first.message).split('\n')[0], 'teardown failed: ' + failed.join('; ')].filter(Boolean).join('; '));
  if (first) throw first;
}

async function start() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), '5tuple-devices-')), admin = secret(), reader = secret(), password = secret(), [db, web] = [await port(), await port()];
  const url = 'http://127.0.0.1:' + db, file = f => path.join(dir, f);
  let api = null, id = null, built = null; // the container is only ever addressed by the id that this run got for it
  const end = signal => new Promise(done => { if (!api || api.exitCode !== null || api.signalCode !== null) return done(); api.once('exit', done); api.kill(signal); });
  const stop = first => teardown([['service', () => end('SIGKILL')], ['builds', () => built], ['container', () => { if (id) sh('docker', ['rm', '-f', '-v', id]); }], ['folder', () => fs.rmSync(dir, { recursive: true, force: true })]], first);
  try {
    fs.chmodSync(dir, 0o700);
    id = sh('docker', ['create', '--label', '5tuple-devices', '--memory', '2g', '-p', `127.0.0.1:${db}:8123`, '-v', path.join(ROOT, 'storage/clickhouse/server/flowwatch.xml') + ':/etc/clickhouse-server/config.d/flowwatch.xml:ro',
      '-e', 'CLICKHOUSE_USER=test_admin', '-e', 'CLICKHOUSE_PASSWORD', '-e', 'CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT=1', IMAGE], { env: { ...process.env, CLICKHOUSE_PASSWORD: admin } }).trim();
    if (!/^[0-9a-f]{64}$/.test(id)) { id = null; throw new Error('docker gave no container id'); }
    sh('docker', ['start', id]);
    // Built while the database starts.
    const build = (out, dir, pkg) => new Promise((ok, no) => execFile('go', ['build', '-o', file(out), pkg], { cwd: path.join(ROOT, dir) }, e => e ? no(e) : ok()));
    built = Promise.allSettled([build('history', 'services/summary', './cmd/flowwatch-history'), build('accounts', 'api', './auth/cmd/flowwatch-accounts'), build('api', 'api', './cmd/flowwatch-api')]);
    const sql = async q => { const r = await fetch(url, { method: 'POST', body: q, headers: { Authorization: 'Basic ' + Buffer.from('test_admin:' + admin).toString('base64') } }); if (!r.ok) throw new Error('database refused a statement'); return (await r.text()).trim(); };
    const database = async () => { for (let i = 0; i < 240; i++) { if (await sql('SELECT 1').catch(() => '') === '1') return; await sleep(250); } throw new Error('database did not start'); };
    await database();
    await sql('CREATE DATABASE flowwatch');
    const migrations = path.join(ROOT, 'storage/clickhouse/migrations');
    for (const f of fs.readdirSync(migrations).filter(f => f.endsWith('.sql')).sort()) for (const s of fs.readFileSync(path.join(migrations, f), 'utf8').split(';\n')) if (s.trim()) await sql(s.trim());
    await sql(`CREATE USER test_reader IDENTIFIED BY '${reader}' DEFAULT ROLE flowwatch_read_flows`); await sql('GRANT flowwatch_read_flows TO test_reader');
    await sql('INSERT INTO flowwatch.policy VALUES (1,true,now()-10800,now(),24,3,3)');

    const now = Math.floor(Date.now() / MIN) * MIN, to = now - 6 * MIN, from = to - 37 * MIN, seeded = events(from, to);
    const v6 = a => a.includes(':') ? a : '::ffff:' + a;
    await sql('INSERT INTO flowwatch.events (exporter_id,session_id,sequence,ingest_order,observed_at,received_at,observed_from,hour,expires_at,family,src_addr,dst_addr,protocol,src_port,dst_port,bytes_delta,packets_delta,direction) FORMAT JSONEachRow\n' + seeded.map((e, i) => {
      const hour = Math.floor(e.at / 3600000) * 3600000;
      return JSON.stringify({ exporter_id: '00000000-0000-0000-0000-000000000001', session_id: '00000000-0000-0000-0000-0000000000aa', sequence: i, ingest_order: i, observed_at: stamp(e.at), received_at: stamp(now), observed_from: 'export', hour: stamp(hour).slice(0, 19), expires_at: stamp(hour + 86400000).slice(0, 19),
        family: e.src.includes(':') ? 6 : 4, src_addr: v6(e.src), dst_addr: v6(e.dst), protocol: e.protocol, src_port: 50000 + i, dst_port: 443, bytes_delta: e.bytes?.toString() ?? null, packets_delta: e.packets, direction: 'ingress' });
    }).join('\n'));

    for (const b of await built) if (b.status === 'rejected') throw b.reason;
    sh(file('history'), ['ingest', '-db', file('history.db'), '-source', SOURCE, '-retain', '24h'], { input: Array.from({ length: 111 }, (_, i) => JSON.stringify({ schema: 1, end_utc: iso(now - (110 - i) * MIN).slice(0, 19) + 'Z', seconds: 60, datagrams: 22, rejected: 0, invalid: 0,
      missing_template: 0, templates: 3, options: 1, records: 20, ipv4: 17, ipv6: 3, vlan: 0, interfaces: 20, sampling: 1, octets: 532400 })).join('\n') + '\n' });
    sh('openssl', ['req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', '1', '-subj', '/CN=trial', '-addext', 'subjectAltName=IP:127.0.0.1', '-keyout', file('key.pem'), '-out', file('cert.pem')]);
    sh(file('accounts'), ['bootstrap', '-file', file('accounts.json'), '-name', 'owner'], { input: password + '\n' });

    const origin = 'https://127.0.0.1:' + web;
    // Without detail the same accounts and history are served in the aggregate-only setup.
    const serve = async detail => {
      await end('SIGTERM');
      api = spawn(file('api'), ['-listen', '127.0.0.1:' + web, '-cert', file('cert.pem'), '-key', file('key.pem'), '-accounts', file('accounts.json'), '-history', file('history.db'), '-source', SOURCE, '-summary-retention', '24h', ...detail ? ['-detail-url', url, '-detail-retention', '24h'] : []],
        { cwd: path.join(ROOT, 'api'), env: { PATH: process.env.PATH, ...detail && { FLOWWATCH_FLOW_OUTPUT: 'on', FLOWWATCH_DETAIL_STORAGE: 'on', FLOWWATCH_READ_USER: 'test_reader', FLOWWATCH_READ_PASSWORD: reader } }, stdio: ['ignore', fs.openSync(file('api.log'), 'a'), fs.openSync(file('api.log'), 'a')] });
      for (let i = 0; i < 100; i++) { if (await new Promise(r => { const s = net.connect(web, '127.0.0.1', () => { s.destroy(); r(true); }).on('error', () => r(false)); })) return; await sleep(100); }
      throw new Error('service did not start');
    };
    await serve(true);
    return { origin, password, from, to, events: seeded, stop: () => stop(), serve, log: () => fs.readFileSync(file('api.log'), 'utf8'),
      withdraw: () => sql('INSERT INTO flowwatch.policy VALUES (2,false,now(),now(),24,3,3)'), stored: async () => +await sql('SELECT count() FROM flowwatch.events'),
      database: { pause: () => sh('docker', ['pause', id]), unpause: () => sh('docker', ['unpause', id]), stop: () => sh('docker', ['stop', '-t', '5', id]), start: async () => { sh('docker', ['start', id]); await database(); } } };
  } catch (e) { return stop(e); }
}
module.exports = { start, teardown, HOST, EARLY, LATE, ROOT, sleep };
