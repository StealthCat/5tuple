'use strict';
const $ = (id) => document.getElementById(id);
const attr = (v) => (v === '' ? null : Number(v));
for (const kind of ['count', 'rate', 'bytes', 'time']) {
  document.querySelectorAll(`[data-${kind}]`).forEach((n) => { n.textContent = FlowUI.format[kind](attr(n.dataset[kind])); });
}
FlowUI.setError($('f-bad'), 'Enter a number above zero.');

const samples = [80, 90, 102, 140, 190, 270, 215, null, 130, 162, 170, 112.1]
  .map((count, i) => ({ start: i * 5, end: i * 5 + 5, count }))
  .filter(row => row.count !== null);
$('sample').lastElementChild.setAttribute('d', windowTrace(samples, 0, 60, row => row.count).path);

$('busy').addEventListener('click', () => {
  FlowUI.setBusy($('busy'), true, 'Reading…');
  setTimeout(() => { FlowUI.setBusy($('busy'), false); $('busy-status').textContent = 'Done.'; }, 1200);
});
$('form').addEventListener('submit', (e) => {
  e.preventDefault();
  const name = $('f-name'), length = $('f-bad');
  FlowUI.setError(name, !name.value.trim() ? 'Enter a name.' : name.value.length > 40 ? 'Use 40 characters or fewer.' : '');
  FlowUI.setError(length, Number(length.value) > 0 ? '' : 'Enter a number above zero.');
  const bad = document.querySelector('#form [aria-invalid="true"]');
  $('form-status').textContent = bad ? '' : 'Saved in this example only.';
  if (bad) bad.focus();
});
$('confirm-remove').addEventListener('click', () => { $('open-remove').remove(); $('remove-dialog').close(); });
$('density').addEventListener('click', () => {
  const on = $('density').getAttribute('aria-pressed') !== 'true';
  $('density').setAttribute('aria-pressed', on);
  if (on) $('table').dataset.density = 'compact'; else delete $('table').dataset.density;
});
document.querySelectorAll('.fw-nav a').forEach((a) => a.addEventListener('click', () => {
  document.querySelector('.fw-nav [aria-current]').removeAttribute('aria-current');
  a.setAttribute('aria-current', 'true');
}));
