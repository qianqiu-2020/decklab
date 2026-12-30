import {continueSetupHTTPS, isDomainOrigin, managedOrigins, probeSetupHTTPS, verifySetupHTTPS} from '../control-slots/setup-https';
import type {StationAccess} from './station-access';

// An existing workbench can outlive enrollment, a DNS change or a rename.
// Reuse the access poll. Never navigate away from a terminal on a timer.
export function stationIdentity(browser: Window, notice: HTMLElement) {
  const doc = browser.document, title = doc.title;
  let target = '', dismissed = '', generation = 0, checking = false, switching = false;

  function show(origin: string) {
    if (!notice.hidden && target === origin) return;
    const label = doc.createElement('span'), name = doc.createElement('strong');
    label.textContent = '工位域名已就绪';
    name.setAttribute('data-i18n-ignore', '');
    name.textContent = new URL(origin).host;
    const go = doc.createElement('button'), stay = doc.createElement('button');
    go.type = stay.type = 'button';
    go.textContent = '切换到工位 HTTPS';
    stay.textContent = '留在本机';
    go.addEventListener('click', async () => {
      if (switching || target !== origin || dismissed === origin) return;
      switching = go.disabled = true;
      const id = ++generation;
      const current = () => id === generation && target === origin;
      const proof = await probeSetupHTTPS(browser, origin);
      if (proof && await continueSetupHTTPS(browser, proof, current)) return;
      if (!current()) return;
      switching = go.disabled = false;
      label.textContent = '切换失败，请检查域名和证书后重试。';
    });
    stay.addEventListener('click', () => {
      if (target !== origin) return;
      generation++;
      dismissed = origin;
      switching = false;
      notice.hidden = true;
    });
    notice.replaceChildren(label, name, go, stay);
    notice.hidden = false;
  }

  return async (access: StationAccess) => {
    const name = typeof access.station_name === 'string' ? access.station_name.trim() : '';
    const next = name ? name + ' · DeckLab' : title;
    if (doc.title !== next) doc.title = next;
    const local = browser.location.protocol === 'http:' &&
      ['127.0.0.1', 'localhost', '[::1]'].includes(browser.location.hostname);
    const managed = managedOrigins(access.managed_https_origins);
    const origin = local && access.admin_browser_session && access.setup_https_check &&
      managedOrigins(access.setup_https_origins).find(value => isDomainOrigin(value) && managed.includes(value)) || '';
    if (origin !== target) {
      target = origin;
      generation++;
      checking = switching = false;
      notice.hidden = true;
    }
    if (!target || target === dismissed || checking || switching || !notice.hidden) return;
    const id = generation;
    checking = true;
    const proof = await probeSetupHTTPS(browser, origin);
    const ready = proof && generation === id && await verifySetupHTTPS(browser, proof);
    if (generation !== id) return;
    checking = false;
    if (ready) show(origin);
  };
}
