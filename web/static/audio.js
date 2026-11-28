// The audio edition's player: chapter skips, lock-screen controls and a
// fresh signed URL when the page's own has expired (an offline copy of the
// page keeps the URL it was rendered with).
(() => {
  const box = document.querySelector('.listen');
  if (!box) return;
  const player = box.querySelector('audio');
  const chapters = [...box.querySelectorAll('[data-at]')];
  let refreshing = null;
  const expired = () => Date.now() / 1000 > Number(box.dataset.expires || 0) - 60;
  async function refresh() {
    refreshing = refreshing || (async () => {
      const r = await fetch(box.dataset.refresh, {credentials: 'same-origin', cache: 'no-store'});
      if (!r.ok) throw new Error('no audio');
      const v = await r.json();
      const at = player.currentTime;
      player.src = v.url;
      box.dataset.expires = String(Math.floor(Date.parse(v.expires_at) / 1000));
      if (at) player.currentTime = at;
    })().finally(() => { refreshing = null; });
    return refreshing;
  }
  player.addEventListener('play', () => {
    if (!expired()) return;
    player.pause();
    refresh().then(() => player.play()).catch(() => {});
  });
  // One fresh URL per failure: a file that still fails after it is broken,
  // not expired, and asking again would loop.
  let retried = false;
  player.addEventListener('playing', () => { box.classList.remove('listen-failed'); });
  player.addEventListener('error', () => {
    if (retried || refreshing) { box.classList.add('listen-failed'); return; }
    retried = true;
    refresh().then(() => player.play()).catch(() => box.classList.add('listen-failed'));
  });
  const seek = (t) => { player.currentTime = Math.max(0, t); if (player.paused) player.play().catch(() => {}); };
  for (const b of chapters) b.addEventListener('click', () => seek(Number(b.dataset.at)));
  const starts = chapters.map((b) => Number(b.dataset.at));
  const index = () => { let i = 0; starts.forEach((s, j) => { if (player.currentTime + 0.5 >= s) i = j; }); return i; };
  player.addEventListener('timeupdate', () => {
    const i = index();
    chapters.forEach((b, j) => { if (j === i) b.parentElement.setAttribute('aria-current', 'true'); else b.parentElement.removeAttribute('aria-current'); });
  });
  if ('mediaSession' in navigator) {
    const ms = navigator.mediaSession;
    player.addEventListener('play', () => {
      ms.metadata = new MediaMetadata({title: box.dataset.title, artist: box.dataset.paper, album: 'Night Desk',
        artwork: [{src: '/static/icon-512.png', sizes: '512x512', type: 'image/png'}]});
    }, {once: true});
    const handlers = {
      seekbackward: () => seek(player.currentTime - 15),
      seekforward: () => seek(player.currentTime + 15),
      previoustrack: () => seek(starts[Math.max(0, index() - (player.currentTime - starts[index()] < 3 ? 1 : 0))] || 0),
      nexttrack: () => { const i = index() + 1; if (i < starts.length) seek(starts[i]); },
    };
    for (const [k, f] of Object.entries(handlers)) { try { ms.setActionHandler(k, f); } catch (_) {} }
  }
})();
