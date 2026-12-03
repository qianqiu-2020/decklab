'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

module.exports = async function ({rpc, evaluate, out}) {
  const id = name => 'document.getElementById(' + JSON.stringify(name) + ')';
  async function click(name) {
    const point = await evaluate('(()=>{const e=' + id(name) + ';e.scrollIntoView({block:"nearest"});'
      + 'const r=e.getBoundingClientRect();return {x:r.x+r.width/2,y:r.y+r.height/2}})()');
    for (const type of ['mousePressed','mouseReleased']) {
      await rpc('Input.dispatchMouseEvent', {type, ...point, button:'left', clickCount:1});
    }
  }
  const text = name => evaluate(id(name) + '.textContent');
  const selected = () => evaluate('document.querySelector(".dev.sel")?.dataset.key');
  async function until(expr) {
    for (let i = 0; i < 60; i++) {
      if (await evaluate(expr)) return;
      await new Promise(resolve => setTimeout(resolve, 40));
    }
    assert.fail(expr);
  }
  async function key(key, code, modifiers = 0, repeat = false) {
    await rpc('Input.dispatchKeyEvent', {type:'keyDown', key, code, modifiers, autoRepeat:repeat});
    await rpc('Input.dispatchKeyEvent', {type:'keyUp', key, code, modifiers});
  }
  const dialog = id('device-shortcuts'), prev = id('shortcut-prev'), next = id('shortcut-next');
  const storageKey = 'decklab.device-shortcuts.v1';
  const saved = () => evaluate('JSON.parse(localStorage.getItem(' + JSON.stringify(storageKey) + '))');
  const order = await evaluate('Array.from(document.querySelectorAll(".dev"), row => row.dataset.key)');
  await click('b-shortcuts');
  assert.equal(await text('shortcut-prev'), 'Alt + Shift + ←');
  assert.equal(await evaluate('document.querySelectorAll("#shortcut-prev").length'), 1);
  await click('shortcut-prev');
  await key('Tab', 'Tab');
  assert.equal(await evaluate(prev + '.getAttribute("aria-pressed")'), 'false');
  await click('shortcut-prev');
  await key('Escape', 'Escape');
  assert.equal(await evaluate(dialog + '.open'), true);
  assert.equal(await evaluate(prev + '.getAttribute("aria-pressed")'), 'false');
  await click('shortcut-prev');
  await key('f', 'KeyF', 2);
  assert.match(await text('shortcuts-status'), /请换一个/);
  await key('ArrowRight', 'ArrowRight', 9);
  assert.match(await text('shortcuts-status'), /用于其他/);
  await key('Ж', 'KeyK', 10); // Use the physical key even with a different layout.
  assert.equal((await saved()).prev, 'Ctrl+Shift+K');
  assert.equal(await text('shortcut-prev'), 'Ctrl + Shift + K');
  await click('shortcut-next');
  await key('Delete', 'Delete');
  assert.equal((await saved()).next, '');
  await evaluate('DeckLabI18n.setLocale("en")');
  assert.equal(await text('shortcut-next'), 'Unassigned');
  const shot = await rpc('Page.captureScreenshot', {format:'png'});
  fs.writeFileSync(path.join(out, 'device-shortcuts.png'), Buffer.from(shot.data, 'base64'));
  await evaluate('DeckLabI18n.setLocale("zh-CN")');

  // A second top-level browser context delivers an actual storage event, including clear().
  assert.equal(await evaluate('window.shortcutPeer = window.open("about:blank"); !!window.shortcutPeer', true), true);
  try {
    await rpc('Page.bringToFront');
    await click('shortcut-next');
    await evaluate('shortcutPeer.localStorage.setItem(' + JSON.stringify(storageKey) + ',JSON.stringify({prev:"Ctrl+G",next:"Ctrl+H",number:"Alt"}))');
    await until(next + '.textContent === "Ctrl + H"');
    assert.equal(await evaluate(next + '.getAttribute("aria-pressed")'), 'false');
    await click('shortcuts-close');
    await evaluate('document.querySelector(".dev").click()');
    const terminal = 'document.querySelector("#d-term textarea")';
    await until(terminal);
    await evaluate(terminal + '.focus()');
    await key('h', 'KeyH', 2);
    assert.equal(await selected(), order[1]);
    await key('h', 'KeyH', 2, true);
    assert.equal(await selected(), order[1]);
    await key('1', 'Digit1', 1);
    assert.equal(await selected(), order[0]);

    await evaluate(id('terminal-search') + '.focus()');
    await key('h', 'KeyH', 2);
    assert.equal(await selected(), order[0], 'editing a field preserves its native shortcut');
    await click('b-shortcuts');
    await evaluate('shortcutPeer.localStorage.setItem(' + JSON.stringify(storageKey) + ',"{broken")');
    await until(prev + '.textContent.includes("←")');
    assert.equal(await evaluate(id('shortcut-number') + '.value'), 'Alt+Shift');
    await evaluate('shortcutPeer.localStorage.clear()');
    await click('shortcuts-reset');
    assert.deepEqual(await saved(), {prev:'Alt+Shift+ArrowLeft', next:'Alt+Shift+ArrowRight', number:'Alt+Shift'});
    await click('shortcuts-close');
  } finally {
    await evaluate('shortcutPeer.close()');
  }
};
