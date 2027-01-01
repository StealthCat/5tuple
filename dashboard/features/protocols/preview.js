// Offline preview with synthetic records. The live shell uses page.js with the real client instead.
window.opened = []; window.cleared = 0;
window.start = (options = {}) => {
  const range = options.range ?? FlowFixtures.HOUR, minute = t => Date.parse(t) / 60000;
  window.fake = FlowFixtures.service(options.flows ?? FlowFixtures.flows(), options);
  window.handoff = FlowHandoff.create();
  handoff.onClear(() => { cleared++; });
  handoff.set({ filter: options.filter ?? {}, source: options.source ?? null }, { replace: true });
  window.end = minute(range.to_utc);
  window.view = { minutes: end - minute(range.from_utc), end: options.live ? null : end };
  window.page = FlowProtocolsPage.create(document.getElementById('page'), { api: fake.api, handoff, investigate: x => opened.push(x), links: { signin: '#signin' }, wait: options.wait });
  return page.draw(view, end);
};
if (!location.search) start();
