// Each sample covers a time interval. A break in coverage must break the ink.
function windowTrace(rows, start, end, value, separated = delta => delta > 0) {
  if (!rows.length || !(end > start)) return null;
  let peak = 0;
  for (const row of rows) {
    const n = value(row);
    if (!(row.start < row.end) || !Number.isFinite(n) || n < 0) return null;
    peak = Math.max(peak, n);
  }
  const x = time => (100 * (time - start) / (end - start)).toFixed(2);
  let path = '', previous;
  for (const row of rows) {
    const join = previous && !separated(Math.abs(row.start - previous.end));
    const y = (28 - 26 * value(row) / (peak || 1)).toFixed(2);
    path += (join ? 'L' : 'M') + x(row.start) + ' ' + y + 'H' + x(row.end);
    previous = row;
  }
  return { path, peak };
}

function flowRibbons(root) {
  function svg(tag, attrs) {
    const node = document.createElementNS('http://www.w3.org/2000/svg', tag);
    for (const [key, value] of Object.entries(attrs)) node.setAttribute(key, value);
    return node;
  }
  // Decorative strands echo the paired paths of the mark, outside the data view.
  for (var strand = 0; strand < 38; strand++) {
    var offset = strand * 3;
    root.append(svg('path', {
      d: 'M0 ' + (130 + offset) + ' C210 ' + (130 + offset) + ' 160 ' + (340 - offset) +
        ' 300 ' + (195 - offset) + ' S440 ' + (125 + offset) + ' 620 ' + (30 + offset * 2),
      fill: 'none', stroke: strand < 19 ? 'var(--fw-observed)' : 'var(--fw-prior)',
      'stroke-width': strand % 6 ? 1 : 2.4, opacity: .7
    }));
  }
}

if (typeof module !== 'undefined') module.exports = { windowTrace };
