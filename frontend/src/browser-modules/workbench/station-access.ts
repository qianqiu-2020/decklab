import type {Access as UpdateAccess} from '../package-update/model';
import type {Access as SharingAccess} from '../sharing/model';

export interface StationAccess extends UpdateAccess, SharingAccess {
  grant_actor?: string | null;
  fleet_allocation_id?: string | null;
  board_recovery_authorized?: boolean;
  maintainer_recovery_authorized?: boolean;
  desktop_preview_enabled?: boolean;
  desktop_quick_connect_enabled?: boolean;
  usb_topology_enabled?: boolean;
  flashing_enabled?: boolean;
  adb_enabled?: boolean;
  internal_image_catalog?: boolean;
  prefer_internal_images?: boolean;
}

export function stationAccess(fetch: typeof window.fetch, observe: (access: StationAccess) => void) {
  let pending = false;

  async function refresh() {
    if (pending) return;
    pending = true;
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), 8000);
    try {
      const response = await fetch('/api/access', {cache:'no-store', signal:controller.signal});
      if (response.ok) observe(await response.json());
    } catch (_) {
      // Retain the last successful response during temporary loss of the Web service.
    } finally {
      clearTimeout(timeout);
      pending = false;
    }
  }

  function refreshWhenVisible() {
    if (document.visibilityState === 'visible') void refresh();
  }

  function start() {
    void refresh();
    setInterval(refreshWhenVisible, 20000);
    document.addEventListener('visibilitychange', refreshWhenVisible);
  }

  return {refresh, start};
}
