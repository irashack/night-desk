'use strict';
// Runs web/static/app.js against a small hand-built page: enough DOM for the
// edition's page turns, history and links, without a browser.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const {readFileSync} = require('node:fs');
const vm = require('node:vm');

// Compound selectors (tag, #id, .class, [attr], [attr=v], [attr^=v]), comma
// lists and the descendant combinator: what app.js asks for.
function parts(compound) {
  const out = {tag: null, id: null, classes: [], attrs: []};
  for (const m of compound.matchAll(/([#.]?)([\w-]+)|\[([\w-]+)(?:(\^?=)"?([^"\]]*)"?)?\]/g)) {
    if (m[3]) out.attrs.push({name: m[3], op: m[4], value: m[5]});
    else if (m[1] === '#') out.id = m[2];
    else if (m[1] === '.') out.classes.push(m[2]);
    else out.tag = m[2];
  }
  return out;
}
function matchesCompound(el, c) {
  if (c.tag && el.tagName !== c.tag.toUpperCase()) return false;
  if (c.id && el.id !== c.id) return false;
  if (c.classes.some((k) => !el.classList.contains(k))) return false;
  return c.attrs.every(({name, op, value}) => {
    const v = el.getAttribute(name);
    if (v === null) return false;
    return !op || (op === '=' ? v === value : v.startsWith(value));
  });
}
function matches(el, selector) {
  return selector.split(',').some((one) => {
    const chain = one.trim().split(/\s+/).map(parts);
    if (!matchesCompound(el, chain.at(-1))) return false;
    let node = el.parentNode;
    for (let i = chain.length - 2; i >= 0; i--) {
      while (node && !(node.tagName && matchesCompound(node, chain[i]))) node = node.parentNode;
      if (!node) return false;
      node = node.parentNode;
    }
    return true;
  });
}

class Element {
  constructor(tag, attrs = {}, children = []) {
    this.tagName = tag.toUpperCase(); this.attributes = new Map(); this.children = []; this.parentNode = null;
    this.listeners = {}; this.dataset = {}; this.style = {setProperty() {}}; this.scrollTop = 0; this.offsetHeight = 40;
    this.hidden = false; this.inert = false; this.text = '';
    const self = this;
    this.classList = {
      set: new Set(),
      add(...k) { k.forEach((x) => this.set.add(x)); }, remove(...k) { k.forEach((x) => this.set.delete(x)); },
      contains(k) { return this.set.has(k); },
      toggle(k, on = !this.set.has(k)) { if (on) this.set.add(k); else this.set.delete(k); return on; },
    };
    for (const [k, v] of Object.entries(attrs)) {
      if (k === 'text') this.text = v;
      else if (k.startsWith('data-')) this.dataset[k.slice(5).replace(/-(\w)/g, (_, c) => c.toUpperCase())] = v;
      else self.setAttribute(k, v);
    }
    this.append(...children);
  }
  get id() { return this.getAttribute('id') || ''; }
  set id(v) { this.setAttribute('id', v); }
  get className() { return [...this.classList.set].join(' '); }
  set className(v) { this.classList.set = new Set(v.split(/\s+/).filter(Boolean)); }
  get href() { return this.getAttribute('href') || ''; }
  set href(v) { this.setAttribute('href', v); }
  get hash() { const h = this.href; return h.includes('#') ? h.slice(h.indexOf('#')) : ''; }
  get textContent() { return this.text + this.children.map((c) => c.textContent).join(''); }
  set textContent(v) { this.text = v; this.children = []; }
  setAttribute(k, v) { if (k === 'class') this.className = String(v); else this.attributes.set(k, String(v)); }
  getAttribute(k) {
    if (k === 'class') return this.className || null;
    if (k.startsWith('data-')) { const d = this.dataset[k.slice(5).replace(/-(\w)/g, (_, c) => c.toUpperCase())]; if (d !== undefined) return d; }
    return this.attributes.has(k) ? this.attributes.get(k) : null;
  }
  hasAttribute(k) { return this.getAttribute(k) !== null; }
  toggleAttribute(k, on = !this.hasAttribute(k)) { if (on) this.attributes.set(k, ''); else this.attributes.delete(k); return on; }
  append(...nodes) {
    for (const n of nodes) {
      if (!n) continue;
      if (n.parentNode) n.parentNode.children = n.parentNode.children.filter((c) => c !== n);
      n.parentNode = this; this.children.push(n);
    }
  }
  *descendants() { for (const c of this.children) { yield c; yield* c.descendants(); } }
  querySelectorAll(s) { return [...this.descendants()].filter((el) => matches(el, s)); }
  querySelector(s) { return this.querySelectorAll(s)[0] || null; }
  closest(s) { for (let el = this; el && el.tagName; el = el.parentNode) if (matches(el, s)) return el; return null; }
  addEventListener(type, fn) { (this.listeners[type] ||= []).push(fn); }
  focus() {}
  scrollIntoView() {}
  getBoundingClientRect() { return {top: 0, bottom: 0}; }
}

const h = (tag, attrs, ...children) => new Element(tag, attrs, children);
const turnbar = (title, page) => h('nav', {class: 'turnbar'}, h('a', {href: '#front', class: 'where', 'aria-label': `Front page (${title}, page ${page} of 3)`}, h('span', {class: 'where-page', text: `⌂ ${page} of 3`})));

// An edition of three pages, as the server renders it.
function load({onLine = true} = {}) {
  const front = h('article', {class: 'page front', id: 'front', 'data-title': 'Front page'},
    h('nav', {class: 'index'}, h('a', {href: '#section-economy', text: 'Economy'}), h('a', {href: '#section-faith', text: 'Faith'})),
    h('div', {class: 'item story', id: 'item-story-a'}, h('div', {class: 'meta'}, h('a', {href: '/read/2026-10-27/story-a', class: 'read-here', text: 'Read here ›'}))),
    turnbar('Front page', 1));
  const economy = h('article', {class: 'page', id: 'section-economy', 'data-title': 'Economy'}, turnbar('Economy', 2));
  const faith = h('article', {class: 'page', id: 'section-faith', 'data-title': 'Faith'}, turnbar('Faith', 3));
  const status = h('p', {id: 'status'});
  const body = h('body', {}, h('main', {class: 'reader', 'data-date': '2026-10-27'}, h('div', {class: 'book', id: 'book'}, front, economy, faith), h('div', {id: 'controls'})), status);
  const root = h('html', {}, h('head', {}, h('meta', {name: 'base', content: ''}), h('meta', {name: 'csrf', content: 'token'})), body);
  root.scrollHeight = 1000;
  const listeners = {};
  const location = {hash: '', pathname: '/'};
  const document = {
    documentElement: root, body,
    querySelector: (s) => root.querySelector(s), querySelectorAll: (s) => root.querySelectorAll(s),
    getElementById: (id) => (id ? root.querySelectorAll('#' + id)[0] || null : null),
    createElement: (tag) => new Element(tag),
    addEventListener: (type, fn) => (listeners['doc:' + type] ||= []).push(fn),
    visibilityState: 'visible',
  };
  const window = {
    document, location, innerHeight: 800, scrollY: 0, navigator: {onLine},
    history: {pushState(_, __, url) { location.hash = url; }},
    localStorage: {getItem: () => null, setItem() {}},
    matchMedia: () => ({matches: true}),
    addEventListener: (type, fn) => (listeners['win:' + type] ||= []).push(fn),
    requestAnimationFrame: (fn) => fn(), setTimeout, scrollTo() {}, URLSearchParams,
  };
  window.window = window;
  vm.runInContext(readFileSync(__dirname + '/static/app.js', 'utf8'), vm.createContext(window));
  const fire = (key, event) => (listeners[key] || []).forEach((fn) => fn(event));
  return {
    window, location, status, pages: {front, economy, faith},
    current: () => [front, economy, faith].find((p) => p.classList.contains('is-current'))?.id,
    click(el) {
      const event = {target: el, button: 0, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() {}};
      for (let node = el; node && node.tagName; node = node.parentNode) (node.listeners.click || []).forEach((fn) => fn(event));
      fire('doc:click', event);
      return event;
    },
    // What the browser does on Back or Forward between same-page entries.
    traverse(hash) { location.hash = hash; fire('win:hashchange', {}); },
  };
}

test('a section link turns to its page and records it', () => {
  const page = load();
  assert.equal(page.current(), 'front');
  const event = page.click(page.pages.front.querySelector('a[href="#section-economy"]'));
  assert.ok(event.defaultPrevented);
  assert.equal(page.location.hash, '#section-economy');
  assert.equal(page.current(), 'section-economy');
});

test('Back to the address without a fragment returns to the front page', () => {
  const page = load();
  page.click(page.pages.front.querySelector('a[href="#section-economy"]'));
  page.click(page.pages.front.querySelector('a[href="#section-faith"]'));
  assert.equal(page.current(), 'section-faith');
  page.traverse('#section-economy');
  assert.equal(page.current(), 'section-economy');
  page.traverse('');
  assert.equal(page.current(), 'front');
  page.traverse('#section-faith');
  assert.equal(page.current(), 'section-faith');
});

test('offline, Read here stays on the paper and says why', () => {
  const page = load({onLine: false});
  const link = page.pages.front.querySelector('a.read-here');
  assert.ok(page.click(link).defaultPrevented);
  assert.match(page.status.textContent, /reading view needs a connection/);
  page.window.navigator.onLine = true; page.status.textContent = '';
  assert.equal(page.click(link).defaultPrevented, false);
  assert.equal(page.status.textContent, '');
});
