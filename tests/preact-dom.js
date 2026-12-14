// DOM operations used by Preact, shared by the two browser-free workstation tests.
require('../tools/prepare_frontend');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const runtime = new vm.Script(fs.readFileSync(path.join(__dirname, '../vendor/preact/preact.umd.js'), 'utf8'),
  {filename:'preact.umd.js'});

function nextSibling(node) {
  if (!node.parentNode) return null;
  const siblings = node.parentNode.childNodes;
  return siblings[siblings.indexOf(node) + 1] || null;
}

class TextNode {
  constructor(value) { this.data = String(value); this.nodeType = 3; }
  get nodeValue() { return this.data; }
  set nodeValue(value) { this.data = String(value); }
  get textContent() { return this.data; }
  get nextSibling() { return nextSibling(this); }
  remove() { if (this.parentNode) this.parentNode.removeChild(this); }
}

function prepareElements(Element) {
  const proto = Element.prototype;
  Object.defineProperties(proto, {
    localName: {get() { return this.tagName; }},
    nodeType: {value: 1},
    childNodes: {get() { return this.children; }},
    nextSibling: {get() { return nextSibling(this); }},
  });
  if (!('firstChild' in proto)) {
    Object.defineProperty(proto, 'firstChild', {get() { return this.children[0] || null; }});
  }
  proto.className = '';
  proto.removeChild = function (child) {
    const index = this.children.indexOf(child);
    if (index < 0) throw new Error('Child not found');
    this.children.splice(index, 1);
    child.parentNode = null;
    return child;
  };
}

function loadPreact(context) {
  context.document.createTextNode = value => new TextNode(value);
  runtime.runInNewContext(context);
}

module.exports = {prepareElements, loadPreact};
