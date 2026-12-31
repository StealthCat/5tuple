'use strict';
// Preload only in the isolated Playwright child. Cover suites that create a
// context directly as well as those that use browser.newPage().
const { chromium } = require('playwright');
// A clean exit alone cannot distinguish a passing suite from an empty script.
// Require a completed local page load even when screenshots are opt-in.
let loaded = false;
function observe(page) {
  // Arm interception before navigation. Enabling it only when waitForEvent
  // starts can race an immediate keyboard activation in headless Chromium.
  // The suite still has to receive the event and supply its synthetic file.
  page.on('filechooser', () => {});
  page.on('load', () => {
    if (page.url().startsWith('file:')) loaded = true;
  });
}
process.on('exit', code => {
  if (!code && !loaded) {
    console.error('Browser suite did not load a local page');
    process.exitCode = 1;
  }
});

const launch = chromium.launch.bind(chromium);
chromium.launch = async options => {
  const browser = await launch(options);
  for (const method of ['newContext', 'newPage']) {
    const create = browser[method].bind(browser);
    browser[method] = async settings => {
      const result = await create({ ...settings, offline: true });
      if (method === 'newContext') result.on('page', observe);
      else observe(result);
      return result;
    };
  }
  return browser;
};
