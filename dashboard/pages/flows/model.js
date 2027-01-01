// API v1 flow constraints. Validate before changing history or sending a query.
const FlowFilters = (() => {
  'use strict';
  const fields = {
    address: 'Host or subnet', src_addr: 'Source address', dst_addr: 'Destination address',
    family: 'IP family', protocol: 'Protocol', port: 'Either port', src_port: 'Source port',
    dst_port: 'Destination port', interface: 'Interface', vlan: 'VLAN', direction: 'Direction'
  };
  const max = { protocol: 255, port: 65535, src_port: 65535, dst_port: 65535, interface: 4294967295, vlan: 4094 };

  function address(text) {
    const [literal, prefix, extra] = text.split('/');
    if (text.length > 49 || extra !== undefined || (prefix !== undefined && !/^(0|[1-9]\d*)$/.test(prefix))) return false;
    const v6 = literal.includes(':');
    let bits;
    if (v6) {
      if (!/^[a-f0-9:.]+$/i.test(literal)) return false;
      let normal;
      try { normal = new URL('https://[' + literal + ']').hostname.slice(1, -1); }
      catch { return false; }
      const halves = normal.split('::').map(s => s ? s.split(':') : []);
      const [left, right = []] = halves;
      const words = [...left, ...Array(8 - left.length - right.length).fill('0'), ...right];
      bits = BigInt('0x' + words.map(x => x.padStart(4, '0')).join(''));
      if ((bits >> 32n) === 65535n) return false; // IPv4-mapped
    } else {
      const parts = literal.split('.');
      if (parts.length !== 4 || parts.some(x => !/^(0|[1-9]\d{0,2})$/.test(x) || +x > 255)) return false;
      bits = parts.reduce((a, b) => a * 256n + BigInt(b), 0n);
    }
    const size = v6 ? 128 : 32;
    return prefix === undefined || (+prefix <= size && bits % (1n << BigInt(size - +prefix)) === 0n);
  }

  function parse(key, raw) {
    const values = raw.split(',').map(s => s.trim());
    if (!Object.hasOwn(fields, key) || values.length > 20 || values.some(x => !x))
      throw Error('Enter 1 to 20 comma-separated values.');
    return [...new Set(values.map(x => {
      if (key === 'direction') {
        if (!['ingress', 'egress'].includes(x)) throw Error('Use ingress or egress.');
        return x;
      }
      if (key === 'family') {
        if (!['4', '6'].includes(x)) throw Error('Use 4 or 6.');
        return +x;
      }
      if (Object.hasOwn(max, key)) {
        if (!/^\d+$/.test(x) || +x > max[key]) throw Error('Use whole numbers from 0 to ' + max[key] + '.');
        return +x;
      }
      if (!address(x)) throw Error('Enter an IP or network prefix with no host bits, such as 192.0.2.0/24.');
      return x;
    }))];
  }

  function unsupported(filter) {
    if (!filter || Array.isArray(filter) || typeof filter !== 'object') return ['filter'];
    return Object.keys(filter).filter(key => {
      const a = filter[key];
      if (!Object.hasOwn(fields, key) || !Array.isArray(a) || !a.length || a.length > 20) return true;
      try { return JSON.stringify(a) !== JSON.stringify(parse(key, a.join(','))); }
      catch { return true; }
    });
  }

  function query(view, end, filter, order) {
    if (view.minutes > 1440 || view.minutes < 1 || unsupported(filter).length) return null;
    const iso = m => new Date(m * 60000).toISOString().replace('.000Z', 'Z');
    return { range: { from_utc: iso(end - view.minutes), to_utc: iso(end) },
      ...(Object.keys(filter).length ? { filter } : {}), order_by: order, limit: 50 };
  }
  return { fields, address, parse, unsupported, query };
})();
if (typeof module !== 'undefined') module.exports = FlowFilters;
