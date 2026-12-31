import type {Access as UpdateAccess} from '../package-update/model';
import type {Access as SharingAccess} from '../sharing/model';

export interface StationAccess extends UpdateAccess, SharingAccess {
  station_name?: string;
  support?: import('../diagnostics/report-model').SupportState;
  setup_https_origins?: string[];
  setup_https_check?: boolean;
  managed_https_origins?: string[];
  grant_actor?: string | null;
  fleet_allocation_id?: string | null;
  board_recovery_authorized?: boolean;
  image_storage_authorized?: boolean;
  extension_channels_authorized?: boolean;
  maintainer_recovery_authorized?: boolean;
  desktop_preview_enabled?: boolean;
  desktop_quick_connect_enabled?: boolean;
  usb_topology_enabled?: boolean;
  collector_capabilities_pending?: boolean;
  flashing_enabled?: boolean;
  adb_enabled?: boolean;
  internal_image_catalog?: boolean;
  prefer_internal_images?: boolean;
}

export function stationAccess(fetch: typeof window.fetch, observe: (access: StationAccess) => void) {
  let pending = false;
  // A transient failure of the first access request can recover on the
  // first healthy directory, just like a collector reload.
  let recovery: 'idle' | 'waiting' | 'retried' = 'waiting';

  async function refresh() {
    if (pending) return;
    pending = true;
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), 8000);
    try {
      const response = await fetch('/api/access', {cache:'no-store', signal:controller.signal});
      if (response.ok) {
        const access: StationAccess = await response.json();
        if (!access || typeof access !== 'object' || Array.isArray(access)) return;
        if (!access.collector_capabilities_pending) recovery = 'idle';
        else if (recovery === 'idle') recovery = 'waiting';
        observe(access);
      } else if (response.status >= 400 && response.status < 500) {
        recovery = 'idle';
      }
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

  // One extra access check per outage. The ordinary access poll takes
  // over if the collector still cannot confirm its capabilities.
  function devicesReady() {
    if (pending || recovery !== 'waiting' || document.visibilityState !== 'visible') return;
    recovery = 'retried';
    void refresh();
  }

  return {refresh, start, devicesReady};
}
