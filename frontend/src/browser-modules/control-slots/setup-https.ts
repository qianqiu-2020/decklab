// The proof identifies the running station. It is not a login credential.
// The only cross-origin fetch is anonymous and must not follow a redirect.
const path = '/setup/https';

export function managedOrigins(values: unknown): string[] {
  if (!Array.isArray(values)) return [];
  return [...new Set(values.filter((value): value is string => {
    if (typeof value !== 'string') return false;
    try {
      const url = new URL(value);
      return url.protocol === 'https:' && url.origin === value;
    } catch (_) { return false; }
  }))];
}

export function isDomainOrigin(origin: string) {
  const host = new URL(origin).hostname;
  return host !== 'localhost' && !host.endsWith('.localhost') && !host.includes(':') && !/^[\d.]+$/.test(host);
}

async function request(browser: Window, url: string, options: RequestInit) {
  const controller = new AbortController();
  const timer = browser.setTimeout(() => controller.abort(), 5000);
  try {
    const response = await browser.fetch(url, {...options, cache:'no-store', redirect:'error', signal:controller.signal});
    return response.ok ? await response.json() : null;
  } catch (_) {
    return null;
  } finally {
    browser.clearTimeout(timer);
  }
}

export async function probeSetupHTTPS(browser: Window, origin: string) {
  const result = await request(browser, origin + path, {mode:'cors', credentials:'omit', referrerPolicy:'no-referrer'});
  if (typeof result?.proof !== 'string' || !/^[0-9a-f]{64}$/.test(result.proof)) return null;
  return {origin, proof:result.proof as string};
}

// This is safe to poll while DNS propagates. A valid certificate alone
// does not identify the station behind the name.
export async function verifySetupHTTPS(browser: Window, probe: {origin:string; proof:string}) {
  const result = await request(browser, path, {method:'POST', mode:'same-origin', credentials:'same-origin',
    headers:{'Content-Type':'application/json'}, body:JSON.stringify({...probe, check:true})});
  return result?.verified === true;
}

export async function continueSetupHTTPS(browser: Window, probe: {origin:string; proof:string}, current: () => boolean) {
  if (!current()) return false;
  const result = await request(browser, path, {method:'POST', mode:'same-origin', credentials:'same-origin',
    headers:{'Content-Type':'application/json'}, body:JSON.stringify(probe)});
  if (!current() || typeof result?.ticket !== 'string' || !/^[A-Za-z0-9_-]{43}$/.test(result.ticket)) return false;

  // A top-level POST works even when third-party cookies are disabled. Keep
  // the single-use ticket out of history, address bars and referrer headers.
  const form = browser.document.createElement('form');
  form.method = 'post';
  form.action = probe.origin + path;
  form.autocomplete = 'off';
  form.hidden = true;
  const ticket = browser.document.createElement('input');
  ticket.type = 'hidden';
  ticket.name = 'ticket';
  ticket.value = result.ticket;
  form.appendChild(ticket);
  browser.document.body.appendChild(form);
  try {
    form.submit();
    return true;
  } finally {
    form.remove();
  }
}
