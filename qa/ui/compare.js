'use strict';

const fs = require('node:fs');
const path = require('node:path');
const { PNG } = require('pngjs');

module.exports = function compare(name, actual, update) {
  const file = path.join(__dirname, 'baselines', name + '.png');
  if (update) {
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, actual);
    return;
  }
  const expected = fs.existsSync(file) && fs.readFileSync(file);
  if (expected && actual.equals(expected)) return;
  const a = PNG.sync.read(actual);
  const b = expected ? PNG.sync.read(expected) : { width: 0, height: 0 };
  const width = Math.max(a.width, b.width || 0);
  const height = Math.max(a.height, b.height || 0);
  const diff = new PNG({ width, height });
  let changed = 0;
  for (let y = 0; y < height; y++) {
    for (let x = 0; x < width; x++) {
      const i = 4 * (y * a.width + x);
      const j = 4 * (y * b.width + x);
      const k = 4 * (y * width + x);
      // Allow a single quantization step per channel for raster rounding.
      if (x >= Math.min(a.width, b.width) || y >= Math.min(a.height, b.height) ||
          Math.abs(a.data[i] - b.data[j]) > 1 ||
          Math.abs(a.data[i + 1] - b.data[j + 1]) > 1 ||
          Math.abs(a.data[i + 2] - b.data[j + 2]) > 1 ||
          a.data[i + 3] !== b.data[j + 3]) {
        diff.data.writeUInt32BE(0xff0080ff, k);
        changed++;
      } else {
        diff.data.writeUInt32BE(0xeeeeeeff, k);
      }
    }
  }
  if (!changed) return;
  const dir = path.join(__dirname, 'artifacts', name);
  fs.mkdirSync(dir, { recursive: true });
  fs.writeFileSync(path.join(dir, 'actual.png'), actual);
  if (expected) fs.writeFileSync(path.join(dir, 'expected.png'), expected);
  fs.writeFileSync(path.join(dir, 'diff.png'), PNG.sync.write(diff));
  throw Error(name + (expected ? ' changed pixels: ' + changed : ' missing baseline'));
};
