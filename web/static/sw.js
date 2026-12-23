'use strict';
const SHELL = 'nd-shell-v3', PAPER = 'nd-paper-v1';
const SHELL_URLS = ['/static/app.css', '/static/app.js', '/static/icon-32.png', '/static/apple-touch-icon.png', '/static/icon-192.png', '/static/icon-512.png', '/static/icon-maskable-512.png', '/static/fonts/oldstandard-regular.woff2', '/static/fonts/oldstandard-bold.woff2', '/static/fonts/unifrakturcook-bold.woff2', '/static/fonts/librefranklin-var.woff2'];
let generation = 0, work = Promise.resolve();
const serial = (fn) => { const result = work.then(fn); work = result.catch(() => {}); return result; };
async function clearPaper() { generation++; await caches.delete(PAPER); }
async function clearAll() { generation++; await Promise.all((await caches.keys()).filter((k) => k.startsWith('nd-')).map((k) => caches.delete(k))); }
self.addEventListener('install', (event) => { event.waitUntil(caches.open(SHELL).then((c) => c.addAll(SHELL_URLS)).then(() => self.skipWaiting())); });
self.addEventListener('activate', (event) => {
  event.waitUntil(Promise.all([self.clients.claim(), caches.keys().then((keys) => Promise.all(keys.filter((k) => k.startsWith('nd-') && k !== SHELL && k !== PAPER).map((k) => caches.delete(k))))]));
});
// A versioned asset (/static/app.js?v=<hash>) replaces its older versions,
// so each release does not leave the previous one behind in the shell cache.
async function putShell(cache, req, res) {
  const url = new URL(typeof req === 'string' ? req : req.url, self.location.origin);
  if (url.search) for (const old of await cache.keys()) {
    const u = new URL(old.url);
    if (u.pathname === url.pathname && u.search && u.search !== url.search) await cache.delete(old);
  }
  await cache.put(req, res);
}
// A server error, timeout or rate limit says nothing about access, so the
// saved paper stays; a refusal, redirect or signed-out page clears it.
const transient = (status) => status >= 500 || status === 408 || status === 429;
async function saveLatest(response, revision) {
  if (revision !== generation || transient(response.status)) return;
  const text = await response.clone().text();
  const owner = text.match(/<meta name="offline-owner" content="([A-Za-z0-9_-]+)">/)?.[1];
  const date = text.match(/data-date="(\d{4}-\d{2}-\d{2})"/)?.[1];
  if (!owner || !date || response.redirected || response.status !== 200) { await clearPaper(); return; }
  let cache = await caches.open(PAPER);
  const old = await cache.match('/__nd_owner');
  if (old && await old.text() !== owner) { await clearPaper(); revision = generation; cache = await caches.open(PAPER); }
  // Keep exactly one edition and its images, not an ever-growing archive.
  const oldDate = await cache.match('/__nd_date');
  if (oldDate && await oldDate.text() !== date) { await caches.delete(PAPER); cache = await caches.open(PAPER); }
  await cache.put('/__nd_owner', new Response(owner)); await cache.put('/__nd_date', new Response(date));
  await cache.put('/', response.clone()); await cache.put('/e/' + date, response.clone());
  const urls = new Set([...text.matchAll(/(?:src|href)="(\/(?:img\/[a-f0-9]{64}\.jpg|static\/[^"<>]+))"/g)].map((m) => m[1]));
  const keep = new Set(['/__nd_owner', '/__nd_date', '/', '/e/' + date, ...urls]);
  for (const req of await cache.keys()) if (!keep.has(new URL(req.url).pathname)) await cache.delete(req);
  for (const path of urls) {
    const image = path.startsWith('/img/');
    try {
      const res = await fetch(path, {credentials: 'same-origin'});
      if (res.ok && !res.redirected && (image ? res.headers.get('Content-Type')?.startsWith('image/jpeg') : true)) {
        // Logout invalidates even an in-flight edition/image fill.
        if (revision !== generation) return;
        if (image) await cache.put(path, res); else await putShell(await caches.open(SHELL), path, res);
      }
    } catch (_) {}
  }
}
self.addEventListener('message', (event) => {
  if (event.data?.type === 'LOGOUT') { generation++; event.waitUntil(serial(clearAll)); }
  if (event.data?.type === 'CACHE_LATEST') {
    const revision = generation;
    event.waitUntil(serial(async () => { try { await saveLatest(await fetch('/', {cache: 'no-store', credentials: 'same-origin'}), revision); } catch (_) {} }));
  }
});
// A plain page for an address with nothing saved; text and link are our own.
const offlinePage = (text, link) => new Response(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Offline</title><p>${text}</p>${link && `<p>${link}</p>`}`, {status: 503, headers: {'Content-Type': 'text/html; charset=utf-8', 'Content-Security-Policy': "default-src 'none'; frame-ancestors 'none'; base-uri 'none'"}});
self.addEventListener('fetch', (event) => {
  const req = event.request, url = new URL(req.url);
  if (url.origin !== self.location.origin || req.method !== 'GET') return;
  if (url.pathname.startsWith('/static/')) {
    event.respondWith((async () => {
      const c = await caches.open(SHELL), hit = await c.match(req); if (hit) return hit;
      const res = await fetch(req); if (res.ok) await putShell(c, req, res.clone()); return res;
    })()); return;
  }
  if (url.pathname.startsWith('/img/')) {
    event.respondWith((async () => { const c = await caches.open(PAPER); return await c.match(req) || fetch(req); })()); return;
  }
  // Offline, a notification click to /push/open names no paper and shows the
  // saved default one. A headline's click names its paper, the default one too:
  // it shows the saved copy only of that paper, and otherwise links to it.
  if (req.mode === 'navigate' && url.pathname === OPEN) {
    event.respondWith(fetch(req).catch(async () => await (await caches.open(PAPER)).match('/') || fetch(req)));
    return;
  }
  const named = req.mode === 'navigate' && url.pathname.match(/^\/p\/([a-z0-9][a-z0-9-]{0,63})\/$/);
  if (named) {
    event.respondWith(fetch(req).catch(async () => {
      const saved = await (await caches.open(PAPER)).match('/');
      if (saved && (await saved.clone().text()).includes(`<meta name="paper" content="${named[1]}">`)) return saved;
      return offlinePage('This paper is not saved offline. Connect and try again.', saved ? '<a href="/">Open the saved paper</a>' : '');
    }));
    return;
  }
  // A story's reading view is never saved: offline, say so with a way back.
  const story = req.mode === 'navigate' && url.pathname.match(/^(\/p\/[a-z0-9-]+)?\/read\/\d{4}-\d{2}-\d{2}\/[a-z0-9-]+$/);
  if (story) {
    event.respondWith(fetch(req).catch(() => offlinePage("This story's reading view is not saved offline. Connect and try again.", `<a href="${story[1] || ''}/">Back to the paper</a>`)));
    return;
  }
  if (req.mode !== 'navigate' || (url.pathname !== '/' && !/^\/e\/\d{4}-\d{2}-\d{2}$/.test(url.pathname))) return;
  const revision = generation;
  const network = fetch(req);
  event.waitUntil(network.then((res) => { const copy = res.clone(); return serial(async () => {
    if (url.pathname === '/') await saveLatest(copy, revision);
    // A refusal or redirect may mean access ended (an unmapped reader gets 404).
    else if (res.redirected || (!res.ok && !transient(res.status))) await clearPaper();
  }); }).catch(() => {}));
  event.respondWith(network.catch(async () => {
    const cached = await (await caches.open(PAPER)).match(url.pathname);
    return cached || new Response('This paper is not saved offline. Connect and try again.', {status: 503, headers: {'Content-Type': 'text/plain', 'Content-Security-Policy': "default-src 'none'; frame-ancestors 'none'; base-uri 'none'"}});
  }));
});
function sameOriginTarget(value) {
  if (typeof value !== 'string' || !value) return;
  try {
    const url = new URL(value, self.location.origin);
    if (url.origin === self.location.origin) return url.href;
  } catch (_) {}
}
self.addEventListener('push', (event) => {
  let title = 'Night Desk';
  const options = {body: "Today's paper is ready", icon: '/static/icon-192.png', tag: 'nd-edition'};
  try {
    const n = event.data?.json()?.notification;
    if (typeof n?.title === 'string' && n.title.trim() && typeof n.body === 'string' && n.body.trim()) {
      title = n.title;
      options.body = n.body;
      const navigate = sameOriginTarget(n.navigate);
      if (navigate) options.data = {navigate};
    }
  } catch (_) {}
  event.waitUntil(self.registration.showNotification(title, options));
});
const OPEN = '/push/open';
self.addEventListener('notificationclick', (event) => {
  event.notification.close();
  event.waitUntil((async () => {
    const target = sameOriginTarget(event.notification.data?.navigate) || OPEN;
    const open = (await self.clients.matchAll({type: 'window'})).find((c) => new URL(c.url).origin === self.location.origin);
    if (!open) return self.clients.openWindow(target);
    await open.focus();
    await open.navigate(target);
  })());
});
