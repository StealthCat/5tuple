'use strict';

const assert = require('node:assert/strict');

async function keyboard(page) {
  for (const [key, id, name] of [
    ['Tab', 'help', /^Help$/], ['Tab', 'demo', /^Synthetic demo/],
    ['Tab', 'file', /^Local file/], ['Shift+Tab', 'demo', /^Synthetic demo/],
    ['Shift+Tab', 'help', /^Help$/]
  ]) {
    await page.keyboard.press(key);
    const button = page.getByRole('button', { name });
    assert.equal(await button.getAttribute('id'), id);
    assert.ok(await button.evaluate(el => {
      const css = getComputedStyle(el);
      const { left, top, width, height } = el.getBoundingClientRect();
      return el.matches(':focus-visible') && parseFloat(css.outlineWidth) > 0 &&
        css.outlineStyle !== 'none' && css.outlineColor !== 'rgba(0, 0, 0, 0)' &&
        el.contains(document.elementFromPoint(left + width / 2, top + height / 2));
    }), 'visible keyboard focus on ' + id);
  }
  await page.keyboard.press('Enter');
  await page.waitForSelector('#guide[open] :focus');
  await page.keyboard.press('Escape');
  await page.waitForSelector('#help:focus');
}

async function audit(page, selector, name) {
  const issues = await page.locator(selector).first().evaluate(target => {
    const issues = [];
    const root = document.documentElement;
    const dialog = document.querySelector('dialog[open]');
    if (root.scrollWidth > root.clientWidth + 1 || (dialog && dialog.scrollWidth > dialog.clientWidth + 1))
      issues.push('horizontal overflow');
    const rect = target.getBoundingClientRect();
    if (rect.width < 24 || rect.height < 24) issues.push('target below 24px');
    if (getComputedStyle(root).getPropertyValue('--fw-fast').trim() !== '0s' ||
        document.getAnimations().some(a => a.playState === 'running' && a.effect.getTiming().duration > 1))
      issues.push('motion with reduce enabled');

    // Sample opaque text surfaces. Gradients and composited colors need manual inspection.
    function luminance(rgb) {
      const [r, g, b] = rgb.match(/[0-9.]+/g).map(value => {
        const c = Number(value) / 255;
        return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
      });
      return 0.2126 * r + 0.7152 * g + 0.0722 * b;
    }
    let samples = 0;
    for (const el of (dialog || document).querySelectorAll('h1,h2,h3,p,label,button,strong,small,dt,dd')) {
      if (!el.getClientRects().length || !el.innerText.trim()) continue;
      const css = getComputedStyle(el);
      let bg;
      for (let node = el; node; node = node.parentElement) {
        const style = getComputedStyle(node);
        if (style.backgroundImage !== 'none') break;
        if (style.backgroundColor !== 'rgba(0, 0, 0, 0)') {
          bg = style.backgroundColor;
          break;
        }
      }
      if (!bg?.startsWith('rgb(') || !css.color.startsWith('rgb(')) continue;
      samples++;
      const [a, b] = [luminance(css.color), luminance(bg)].sort((x, y) => x - y);
      const large = parseFloat(css.fontSize) >= (Number(css.fontWeight) >= 700 ? 56 / 3 : 24);
      if ((b + 0.05) / (a + 0.05) < (large ? 3 : 4.5))
        issues.push('contrast ' + el.innerText.slice(0, 30));
    }
    if (!samples) issues.push('no contrast samples');
    return issues;
  });
  assert.deepEqual(issues, [], name + ' ' + issues.join(', '));
}

module.exports = { audit, keyboard };
