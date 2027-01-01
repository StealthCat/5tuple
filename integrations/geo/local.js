'use strict';
// Local prefix indexes. No network, storage or dependency on the dashboard.
const LocalGeo = (() => {
  function parse(s) {
    if (typeof s !== 'string' || s.length > 45) return null;
    if (/^\d{1,3}(\.\d{1,3}){3}$/.test(s)) {
      const octets = s.split('.');
      if (octets.some((x) => Number(x) > 255 || String(+x) !== x)) return null;
      return { width: 32, bits: octets.reduce((v, x) => v * 256n + BigInt(x), 0n), ip: s };
    }
    if (!s.includes(':') || !/^[a-f0-9:.]+$/i.test(s)) return null;
    try {
      // URL parses a bracketed literal without DNS or a request.
      const ip = new URL('https://[' + s + ']/').hostname.slice(1, -1);
      const [a, b = []] = ip.split('::').map((x) => (x ? x.split(':') : []));
      const words = [...a, ...Array(8 - a.length - b.length).fill('0'), ...b];
      return { width: 128, bits: words.reduce((v, x) => v * 65536n + BigInt('0x' + x), 0n), ip };
    } catch {
      return null;
    }
  }
  function requireValid(ok) {
    if (!ok) throw Error('Invalid local geography data');
  }
  function prefix(cidr) {
    requireValid(typeof cidr === 'string');
    const [s, n, ...extra] = cidr.split('/'),
      a = parse(s);
    requireValid(a && !extra.length && /^(0|[1-9]\d{0,2})$/.test(n) && +n <= a.width);
    const shift = BigInt(a.width - Number(n)),
      key = a.bits >> shift;
    requireValid(key << shift === a.bits);
    return { width: a.width, shift, key };
  }
  // Conservative special-use exclusions, including entire IETF assignment blocks.
  const local = ['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', 'fc00::/7'].map(prefix);
  const special = [
    '0.0.0.0/8',
    '100.64.0.0/10',
    '127.0.0.0/8',
    '169.254.0.0/16',
    '192.0.0.0/24',
    '192.0.2.0/24',
    '192.31.196.0/24',
    '192.52.193.0/24',
    '192.88.99.0/24',
    '192.175.48.0/24',
    '198.18.0.0/15',
    '198.51.100.0/24',
    '203.0.113.0/24',
    '224.0.0.0/3',
    '2001::/23',
    '2001:db8::/32',
    '2002::/16',
    '2620:4f:8000::/48',
    '3fff::/20'
  ].map(prefix);
  function classify(a) {
    if (!a) return 'unknown';
    const match = (p) => a.width === p.width && a.bits >> p.shift === p.key;
    if (local.some(match)) return 'private';
    if ((a.width === 128 && a.bits >> 125n !== 1n) || special.some(match)) return 'reserved';
    return 'public';
  }
  const label = (s) => typeof s === 'string' && s.trim() && s.length <= 100 && !/[\x00-\x1f\x7f]/.test(s);
  function index(kind, db) {
    if (!db) return null;
    const { version, license, issued, expires, entries } = db;
    const date = (s) =>
      typeof s === 'string' && /^\d{4}-\d\d-\d\d$/.test(s) && new Date(s).toISOString().slice(0, 10) === s;
    requireValid(
      db.kind === kind &&
        label(version) &&
        label(license) &&
        date(issued) &&
        date(expires) &&
        issued < expires &&
        Array.isArray(entries) &&
        entries.length <= 100000
    );
    const tables = { 32: new Map(), 128: new Map() },
      names = new Map();
    for (const e of entries) {
      const { width, key, shift } = prefix(e.cidr);
      const table = tables[width];
      if (!table.has(shift)) table.set(shift, new Map());
      const bucket = table.get(shift);
      requireValid(!bucket.has(key));
      let value;
      if (kind === 'country') {
        const { code, name, lat, lon } = e;
        requireValid(
          typeof code === 'string' &&
            /^[A-Z]{2}$/.test(code) &&
            !['ZZ', 'XX', 'EU', 'AP'].includes(code) &&
            label(name)
        );
        requireValid(
          (lat === undefined && lon === undefined) ||
            (Number.isFinite(lat) && Math.abs(lat) <= 90 && Number.isFinite(lon) && Math.abs(lon) <= 180)
        );
        value = { id: code, name, lat, lon };
      } else {
        requireValid(Number.isInteger(e.asn) && e.asn > 0 && e.asn < 4294967295 && label(e.name));
        value = { id: 'AS' + e.asn, name: e.name };
      }
      requireValid(!names.has(value.id) || JSON.stringify(value) === JSON.stringify(names.get(value.id)));
      names.set(value.id, value);
      bucket.set(key, value);
    }
    const sorted = {};
    for (const width of [32, 128]) sorted[width] = [...tables[width]].sort(([a], [b]) => Number(a - b));
    return {
      version,
      license,
      issued,
      expires,
      find(a) {
        for (const [shift, table] of sorted[a.width]) {
          const hit = table.get(a.bits >> shift);
          if (hit) return hit;
        }
        return null;
      }
    };
  }
  function create({ country, asn } = {}, today) {
    const dbs = { country: index('country', country), asn: index('asn', asn) };
    function status(kind) {
      const db = dbs[kind];
      if (!db) return { state: 'absent' };
      const now = today ?? new Date().toISOString().slice(0, 10);
      const { version, license, issued, expires } = db;
      return {
        version,
        license,
        issued,
        expires,
        state: now < issued ? 'future' : now >= expires ? 'stale' : 'current'
      };
    }
    function lookup(s) {
      const a = parse(s),
        type = classify(a);
      if (type !== 'public') return { type };
      const find = (kind) => (status(kind).state === 'current' ? dbs[kind].find(a) : null);
      const country = find('country'),
        asn = find('asn');
      return { type: country ? 'mapped' : 'unmapped', country, asn };
    }
    return { lookup, status };
  }
  // The trusted host supplies locally read JSON, never a user-controlled path or URL.
  function fromJSON({ country, asn }, today) {
    function decode(text) {
      if (text == null) return null;
      requireValid(typeof text === 'string' && text.length <= 16 * 1024 * 1024);
      try {
        return JSON.parse(text);
      } catch {
        throw Error('Invalid local geography data');
      }
    }
    return create({ country: decode(country), asn: decode(asn) }, today);
  }
  return { create, parse, fromJSON };
})();
if (typeof module !== 'undefined') module.exports = LocalGeo;
