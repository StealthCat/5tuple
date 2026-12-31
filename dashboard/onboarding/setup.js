(() => {
  'use strict';
  const $ = id => document.getElementById(id);
  const labels = { demo: 'Synthetic demo', file: 'Local file', live: 'Live source · Simulated' };
  const { count, time, duration } = FlowUI.format;
  const demo = Sources.fixture('healthy', Date.now());
  let mode = 'demo', imported = null, reader = null;

  function render(message = '') {
    const now = Date.now();
    const data = mode === 'file' ? imported : mode === 'demo' ? demo : Sources.fixture($('scenario').value, now);
    const [title, advice, icon] = Sources.states[Sources.status(data, mode === 'demo' ? demo.latest.end : now)];
    for (const id of Object.keys(labels)) $(id).setAttribute('aria-pressed', String(mode === id));
    $('simulation').hidden = mode !== 'live';
    $('actions').hidden = !imported && !reader;
    $('file-label').textContent = reader ? 'Checking file…' : imported ?
      count(imported.count) + (imported.count === 1 ? ' window' : ' windows') + ' checked · View import' : 'Choose a summary v1 JSON Lines file.';
    $('source').textContent = labels[mode];
    $('badge').className = 'fw-badge ' + ({ check: 'fw-good', alert: 'fw-warn' }[icon] || '');
    $('badge').replaceChildren(FlowUI.icon(icon), title);
    $('advice').textContent = advice;
    const w = data.latest;
    $('metrics').hidden = !w;
    $('time').textContent = w ? time(w.end).replace(' UTC', new Date(w.end).toISOString().slice(19, 23).replace('.000', '') + ' UTC') + ' · ' + duration(w.seconds) : '';
    $('total').textContent = w ? count(w.records) : '';
    for (const key of ['datagrams', 'rejected', 'invalid', 'missing_template']) {
      $(key).textContent = w ? count(w[key]) : '';
    }
    $('sampling').textContent = w ? (w.sampling ? 'Present' : 'Unknown') : '';
    $('explore').hidden = mode !== 'demo';
    if (message) $('notice').textContent = message + ' ' + labels[mode] + '. ' + title + '.';
  }

  function cancel() {
    const pending = reader;
    reader = null;
    pending?.abort();
    $('input').value = '';
    $('failure').hidden = true;
    $('reason').textContent = '';
  }

  function select(id) {
    cancel();
    mode = id;
    render('Selected.');
  }

  function clear() {
    imported = null;
    select('demo');
    $('notice').textContent = 'Import cleared. Synthetic demo selected.';
  }

  function fail(reason) {
    reader = null;
    $('reason').textContent = reason + ' Your previous view is unchanged.';
    $('failure').hidden = false;
    render();
  }

  $('demo').onclick = () => select('demo');
  $('live').onclick = () => select('live');
  $('scenario').onchange = () => render('Simulation updated.');
  $('file').onclick = () => imported ? select('file') : $('input').click();
  $('replace').onclick = () => $('input').click();
  $('clear').onclick = () => { clear(); $('file').focus(); };
  $('input').onchange = () => {
    const file = $('input').files[0];
    if (!file) return;
    cancel();
    if (file.size > Sources.limit) return fail('Choose a file up to 8 MiB.');
    const current = reader = new FileReader();
    render('Checking local file.');
    current.onerror = () => {
      if (reader === current) fail('Could not read this file.');
    };
    current.onload = () => {
      if (reader !== current) return;
      let snapshot;
      try {
        const text = new TextDecoder('utf-8', { fatal: true }).decode(current.result);
        snapshot = Sources.read(text);
      } catch {
        return fail('Choose UTF-8 JSON Lines.');
      }
      if (snapshot.error) return fail(snapshot.error);
      reader = null;
      imported = snapshot;
      select('file');
    };
    current.readAsArrayBuffer(file);
  };
  window.addEventListener('pagehide', clear);
  setInterval(() => { if (mode !== 'demo') render(); }, 10000);
  render();
})();
