(() => {
  interface Revision {
    backend: string;
    watcher: string;
    reload: number;
    styles: Record<string, number>;
  }
  const script = document.currentScript;
  if (!(script instanceof HTMLScriptElement) || !script.dataset.revision) return;
  const seen: Revision = JSON.parse(script.dataset.revision);

  function updateStyle(path: string, revision: number) {
    const links = Array.from(document.querySelectorAll<HTMLLinkElement>('link[rel="stylesheet"]'))
      .filter(link => new URL(link.href).pathname === path);
    if (!links.length) return false;
    return Promise.all(links.map(link => new Promise<boolean>(resolve => {
      const replacement = link.cloneNode(true) as HTMLLinkElement;
      const url = new URL(link.href);
      url.searchParams.set('decklab-dev', String(revision));
      replacement.href = url.href;
      const timeout = setTimeout(() => finish(false), 1600);
      function finish(applied: boolean) {
        clearTimeout(timeout);
        replacement.onload = null;
        replacement.onerror = null;
        if (applied) link.remove();
        else replacement.remove();
        resolve(applied);
      }
      replacement.onload = () => finish(true);
      replacement.onerror = () => finish(false);
      link.after(replacement);
    }))).then(results => results.every(Boolean));
  }

  let etag = '';
  async function check() {
    try {
      // The normal station already serves a conditional GET for the index.
      const response = await fetch('/index.html', {
        cache:'no-store', signal:AbortSignal.timeout(2000),
        headers:etag ? {'If-None-Match':etag} : {},
      });
      if (!response.ok) return;
      const page = new DOMParser().parseFromString(await response.text(), 'text/html');
      const state = page.querySelector('script[data-revision]')?.getAttribute('data-revision');
      if (!state) return;
      const current: Revision = JSON.parse(state);
      if (current.backend !== seen.backend || current.watcher !== seen.watcher || current.reload !== seen.reload) {
        location.reload();
        return;
      }
      for (const [path, revision] of Object.entries(current.styles)) {
        if (seen.styles[path] === revision) continue;
        const applied = updateStyle(path, revision);
        if (applied === false) {
          location.reload();
          return;
        }
        if (!await applied) return;
        seen.styles[path] = revision;
      }
      etag = response.headers.get('ETag') || '';
    } catch (_) {
      // The old page remains usable during a temporary backend restart.
    } finally {
      setTimeout(check, 400);
    }
  }

  setTimeout(check, 400);
})();
