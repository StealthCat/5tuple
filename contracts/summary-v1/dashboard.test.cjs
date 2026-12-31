'use strict';
// Exercise the same JSON text as the Go checker, including exact uint64 tokens.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const html = fs.readFileSync(path.join(__dirname, '../../dashboard/index.html'), 'utf8');
const core = /<script id="flowwatch-core">([\s\S]*?)<\/script>/.exec(html);
const F = new Function(core[1] + '\nreturn FlowWatch;')();
const supportsSource = JSON.parse('1', (key, value, ctx) => !!ctx?.source);

for (const c of require('./cases.json')) {
  test(c.name, () => {
    const d = F.parse(c.line);
    if (!supportsSource && /"octets"\s*:\s*\d{16,}/.test(c.line) && d.rows[0]?.octets === null) {
      // A legacy engine cannot distinguish an overflow from a valid wide value.
      assert.ok(d.issues.some(i => i.kind === 'precision'));
      return;
    }
    assert.equal(d.rows.length, c.valid ? 1 : 0);
    if (c.valid && c.exceeds_safe_integer) {
      const digits = /"octets"\s*:\s*(\d+)/.exec(c.line);
      assert.equal(String(d.rows[0].octets), digits[1]);
    }
  });
}
