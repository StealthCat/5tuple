'use strict';
// Preload only in the isolated Playwright child. Cover suites that create a
// context directly as well as those that use browser.newPage().
const { chromium } = require('playwright');
const launch = chromium.launch.bind(chromium);
chromium.launch = async options => {
  const browser = await launch(options);
  for (const method of ['newContext', 'newPage']) {
    const create = browser[method].bind(browser);
    browser[method] = settings => create({ ...settings, offline: true });
  }
  return browser;
};
