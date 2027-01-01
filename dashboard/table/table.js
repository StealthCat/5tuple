'use strict';

// In-memory adapter for immutable snapshots. Other sources can supply opaque
// cursors with the same query/response shape. Ties always use ascending ID.
function localPages(rows, columns, size) {
  return async function ({ filter, sort, descending, cursor }) {
    const query = filter.trim().toLowerCase();
    const matches = rows.filter(row => !query || columns.some(({ key }) =>
      String(row[key] ?? '').toLowerCase().includes(query)));
    matches.sort((a, b) => {
      const x = a[sort], y = b[sort];
      const missing = Number(x == null) - Number(y == null);
      const order = x < y ? -1 : x > y ? 1 : 0;
      return missing || order * (descending ? -1 : 1) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0);
    });
    const start = cursor ?? 0;
    return {
      rows: matches.slice(start, start + size), start, total: matches.length,
      prev: start ? Math.max(0, start - size) : null,
      next: start + size < matches.length ? start + size : null
    };
  };
}

function investigationTable(root, columns, load) {
  const find = selector => root.querySelector(selector);
  const wrap = find('.fw-table-wrap'), status = find('[role=status]');
  const order = find('#order'), choices = find('#choices'), detail = find('#detail');
  order.replaceChildren();
  choices.replaceChildren();
  const selected = new Set(), visible = new Set(columns);
  let sort = columns[1].key, descending = true, request = 0, page;
  const format = (row, col) => row[col.key] == null ? 'Unknown' :
    col.format ? col.format(row[col.key]) : String(row[col.key]);

  function add(parent, tag, text, cls) {
    const el = document.createElement(tag);
    if (text != null) el.textContent = text;
    if (cls) el.className = cls;
    parent.append(el);
    return el;
  }

  function inspect(row, opener) {
    find('#detail-title').textContent = format(row, columns[0]);
    const list = find('dl');
    list.replaceChildren();
    for (const col of columns.slice(1)) {
      const pair = add(list, 'div');
      add(pair, 'dt', col.label);
      add(pair, 'dd', format(row, col));
    }
    const { scrollTop, scrollLeft } = wrap;
    detail.addEventListener('close', () => {
      wrap.scrollTo(scrollLeft, scrollTop);
    }, { once: true });
    FlowUI.openDialog(detail, opener);
  }

  function announce() {
    const range = page.total ? FlowUI.format.count(page.start + 1) + '–' +
      FlowUI.format.count(page.start + page.rows.length) + ' of ' +
      FlowUI.format.count(page.total) : 'No matching rows';
    status.textContent = range + (selected.size ? ' · ' + selected.size + ' selected' : '');
  }

  function identity(cell, row, text) {
    const group = add(cell, 'div', null, 'identity');
    const box = add(add(group, 'label'), 'input');
    box.type = 'checkbox';
    box.checked = selected.has(row.id);
    box.setAttribute('aria-label', 'Select ' + text);
    box.onchange = () => {
      if (box.checked) selected.add(row.id);
      else selected.delete(row.id);
      announce();
    };
    const name = add(group, 'button', text, 'name');
    name.setAttribute('aria-haspopup', 'dialog');
    name.onclick = () => inspect(row, name);
  }

  function render() {
    const head = find('thead'), body = find('tbody');
    const fields = columns.filter(col => visible.has(col));
    head.replaceChildren();
    const header = add(head, 'tr');
    for (const col of fields) {
      const th = add(header, 'th', null, col.numeric ? 'fw-num' : '');
      th.scope = 'col';
      if (sort === col.key) th.setAttribute('aria-sort', descending ? 'descending' : 'ascending');
      const button = add(th, 'button', col.label, 'fw-sort');
      button.setAttribute('aria-label', col.label);
      button.onclick = () => {
        descending = sort === col.key ? !descending : !!col.numeric;
        sort = col.key;
        refresh(null, 'sort');
      };
    }
    for (const option of order.options)
      option.hidden = !fields.some(col => col.key === option.value.slice(0, -1));
    order.value = sort + (descending ? '-' : '+');
    const fragment = document.createDocumentFragment();
    for (const row of page.rows) {
      const tr = add(fragment, 'tr');
      const cell = add(tr, 'th');
      cell.scope = 'row';
      identity(cell, row, format(row, fields[0]));
      for (const col of fields.slice(1)) {
        const td = add(tr, 'td', null, col.numeric ? 'fw-num' : col.className);
        add(td, 'span', format(row, col), row[col.key] == null ? 'fw-muted' : col.badge ? 'fw-badge' : '');
        if (col.max && row[col.key] != null) {
          const bar = add(td, 'progress');
          bar.max = col.max;
          bar.value = row[col.key];
          bar.setAttribute('aria-hidden', 'true');
        }
      }
    }
    body.replaceChildren(fragment);
    announce();
  }

  function reveal(el) {
    el.style.scrollMargin = '6px';
    el.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    el.style.scrollMargin = '';
  }

  async function refresh(cursor = null, opener) {
    const token = ++request;
    status.textContent = 'Loading…';
    wrap.setAttribute('aria-busy', 'true');
    wrap.inert = true;
    for (const key of ['prev', 'next']) find('#' + key).disabled = true;
    try {
      const result = await load({ filter: find('#filter').value, sort, descending, cursor });
      if (token !== request) return;
      page = result;
      render();
      wrap.scrollTo(opener === 'sort' ? wrap.scrollLeft : 0, 0);
      for (const key of ['prev', 'next']) find('#' + key).disabled = page[key] == null;
    } catch {
      if (token !== request) return;
      page = null;
      find('tbody').replaceChildren();
      find('thead').replaceChildren();
      status.textContent = 'Could not load rows. Change the filter to retry.';
    } finally {
      if (token === request) {
        wrap.inert = false;
        wrap.removeAttribute('aria-busy');
        // Empty after a failed load, the region would be a keyboard stop without height or visible outline.
        wrap.style.minHeight = page ? '' : '48px';
        if (opener && (document.activeElement === document.body || document.activeElement.id === opener)) {
          const target = (opener === 'sort' ? find('[aria-sort] button') : find('.name')) || wrap;
          target.focus({ preventScroll: true });
          // The pager can be far below the first row: bring the page along, with room for the focus outline.
          if (opener !== 'sort') reveal(target);
        }
      }
    }
  }

  for (const col of columns) {
    for (const direction of ['+', '-']) {
      add(order, 'option', col.label + (direction === '+' ? ' ↑' : ' ↓')).value = col.key + direction;
    }
    if (col === columns[0]) continue;
    const label = add(choices, 'label', null, 'fw-check');
    const box = add(label, 'input');
    box.type = 'checkbox';
    box.checked = true;
    label.append(col.label);
    box.onchange = () => {
      if (box.checked) visible.add(col);
      else visible.delete(col);
      for (const input of choices.querySelectorAll('input')) input.disabled = input.checked && visible.size === 2;
      if (!visible.has(col) && sort === col.key) {
        sort = columns[0].key;
        descending = false;
        refresh();
      } else if (page) render();
    };
  }
  order.onchange = () => {
    sort = order.value.slice(0, -1);
    descending = order.value.endsWith('-');
    refresh();
  };
  find('#filter').oninput = () => refresh();
  for (const key of ['prev', 'next']) find('#' + key).onclick = () => refresh(page[key], key);
  find('#density').onclick = function () {
    const compact = this.getAttribute('aria-pressed') !== 'true';
    this.setAttribute('aria-pressed', String(compact));
    wrap.dataset.density = compact ? 'compact' : 'normal';
  };
  wrap.onfocus = () => { // after a failed load, bring the message below the empty region along
    if (page) return;
    reveal(status);
    reveal(wrap);
  };
  wrap.onkeydown = event => {
    if (!event.target.matches('.name') || !['ArrowUp', 'ArrowDown'].includes(event.key)) return;
    event.preventDefault();
    const tr = event.target.closest('tr');
    const next = event.key === 'ArrowDown' ? tr.nextElementSibling : tr.previousElementSibling;
    next?.querySelector('.name').focus();
  };
  return refresh();
}
