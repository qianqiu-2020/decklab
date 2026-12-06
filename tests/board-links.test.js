'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const {loadPreact} = require('./preact-dom');

// Let the real language switcher visit the same text nodes that the list creates.
class Element {
  constructor(tag) {
    this.tagName = tag;
    this.localName = tag;
    this.nodeType = 1;
    this.childNodes = [];
    this.attrs = new Map();
  }
  set textContent(value) {
    this.childNodes = [{nodeType: 3, nodeValue: value, parentElement: this}];
  }
  get textContent() {
    return this.childNodes.map(node => node.nodeValue ?? node.textContent).join('');
  }
  set innerHTML(value) { throw new Error('Link descriptions must be rendered as text'); }
  get children() { return this.childNodes.filter(node => node.nodeType === 1); }
  get firstChild() { return this.childNodes[0] || null; }
  get nextSibling() {
    const siblings = this.parentNode?.childNodes;
    return siblings?.[siblings.indexOf(this) + 1] || null;
  }
  get title() { return this.attrs.get('title'); }
  set title(value) { this.attrs.set('title', value); }
  appendChild(child) { this.insertBefore(child, null); }
  insertBefore(child, before) {
    if (child === before) return child;
    if (child.parentNode) child.parentNode.removeChild(child);
    child.parentNode = this;
    if (child instanceof Element) child.parentElement = this;
    const index = before ? this.childNodes.indexOf(before) : this.childNodes.length;
    this.childNodes.splice(index, 0, child);
    return child;
  }
  removeChild(child) {
    this.childNodes.splice(this.childNodes.indexOf(child), 1);
    child.parentNode = null;
    if (child instanceof Element) child.parentElement = null;
    return child;
  }
  getAttribute(key) { return this.attrs.get(key) ?? null; }
  setAttribute(key, value) { this.attrs.set(key, value); }
  removeAttribute(key) { this.attrs.delete(key); }
  closest() {
    if (this.attrs.has('data-i18n-ignore')) return this;
    return this.parentElement?.closest() ?? null;
  }
}

const root = new Element('html');
const env = {
  document: {createElementNS: (_, tag) => new Element(tag), documentElement: root, querySelectorAll: () => []},
  navigator: {language: 'zh-CN'},
  MutationObserver: class { observe() {} }, CustomEvent: class {}, dispatchEvent() {},
};
env.window = env;
loadPreact(env);
const createTextNode = env.document.createTextNode;
env.document.createTextNode = value => Object.defineProperty(createTextNode(value), 'parentElement', {
  get() { return this.parentNode; }
});
for (const name of ['board-links.js', 'i18n.js']) {
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '..', 'static', name), 'utf8'), env);
}
function render(links) {
  const host = new Element('div');
  return env.DeckLabBoardLinks.renderDeviceInfo(host, {}, links) ? host.children[0] : null;
}
const links = Object.assign(Object.create({inherited_link: {state: 'connected'}}), {
  serial: {state: 'connected', capabilities: ['serial']}, adb: {state: 'observed'},
  fastboot: {state: 'configured'}, ssh: {state: 'last_seen'}, control: {state: 'offline'},
  debug_lan: {label: '调试网口', state: 'connected', capabilities: ['ssh'], location: 'port-3'},
  diagnostic: {label: '<img src=x> 串口 1', state: 'configured', capabilities: ['<check>', 'toString']},
  constructor: {label: '   ', state: 'ambiguous'},
  absent: {state: 'unknown'}, metadata: 7,
});
const result = render(links);
root.appendChild(result);
const [heading, list] = result.children;
const cells = list.children;
const labels = () => cells.filter(node => node.tagName === 'dt').map(node => node.textContent);
assert.equal(heading.textContent, '设备链路');
assert.deepEqual(labels(), ['串口', 'ADB', 'Fastboot', 'SSH', '板卡控制', '调试网口', '<img src=x> 串口 1', 'constructor']);
assert.equal(cells[11].textContent, '已连接 · 终端');
assert.equal(cells[11].title, 'port-3');
assert.equal(cells[12].children.length, 0);
assert.equal(cells[13].textContent, '已配置 · <check> · toString');
assert.equal(cells[15].textContent, '绑定冲突');
assert.equal(render({serial: {state: 'unknown'}}), null);
assert.equal(render(undefined), null);
assert.equal(render({serial: {label: 'UART A', state: 'configured'}}).children[1].children[0].textContent,
  'UART A', 'a supplied title can also override a legacy kind');

env.DeckLabI18n.setLocale('en');
assert.equal(heading.textContent, 'Device connections');
assert.deepEqual(labels(), ['Serial', 'ADB', 'Fastboot', 'SSH', 'Board control', '调试网口', '<img src=x> 串口 1', 'constructor']);
assert.equal(cells[11].textContent, 'Connected · Terminal');
env.DeckLabI18n.setLocale('zh-CN');
assert.equal(labels()[0], '串口');
assert.equal(cells[11].textContent, '已连接 · 终端');

// A retained standalone page can load the task helpers after the link renderer.
env.DeckLabTasks = {configuredControlRoute: providers => providers?.join(' / ')};
const wired = render({control: {state:'configured', capabilities:['hardware-reset'],
  routes:{reset:['serial-relay', 'redfish']}}});
assert.match(wired.children[1].children[1].textContent, /复位 · serial-relay \/ redfish/);
console.log('ok - board links render station-provided kinds and preserve legacy translations');
