export interface Station {
  enrolled: boolean;
  self_enrolled?: boolean;
  station_origin_retired?: boolean;
  name: string;
  center_url: string;
  paused: boolean;
  share_all: boolean;
  shared_serials: string[];
  maintenance_serials?: string[];
  revision: number;
  last_sync: number;
  synced_revision?: number | null;
  error: string;
}

export interface EnrollRequest {
  action: 'enroll';
  center_url: string;
  name: string;
  registration_code: string;
}

export interface ConfigureRequest {
  action: 'configure';
  revision: number;
  paused: boolean;
  share_all: boolean;
  shared_serials: string[];
  maintenance_serials?: string[];
}

interface UnenrollRequest {
  action: 'unenroll';
  revision: number;
}

export type StationRequest = EnrollRequest | ConfigureRequest | UnenrollRequest;
interface BoardInventory {
  devices: {serial?: string; identity_error?: string; info?: {identity_status?: string}; label?: string; key: string}[];
}

export interface BoardChoices {
  devices: Map<string, string>;
  inventoryError: boolean;
}

export function maintenanceSupported(station: Station) {
  return station.maintenance_serials !== undefined && station.center_url.startsWith('https://');
}

export async function stationRequest(payload: StationRequest | undefined, signal: AbortSignal): Promise<Station> {
  // The administrative API has a strict schema; terminal client IDs do not belong in it.
  const response = await window.fetch('/api/fleet-node', payload ? {
    method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(payload)
  } : {cache: 'no-store', signal});
  const result: Station = await response.json();
  if (!response.ok) {
    if (payload?.action === 'enroll' && response.status === 401) {
      throw new Error('注册码无效或已过期，请从中心获取新的注册码。');
    }
    throw new Error(result.error || '无法读取资源共享设置');
  }
  return result;
}

export async function sharedBoards(station: Station, signal: AbortSignal): Promise<BoardChoices> {
  const devices = new Map<string, string>(station.shared_serials.map(serial => [serial, serial]));
  try {
    const response = await window.DeckLabUI.fetch('/api/devices', {cache: 'no-store', signal});
    if (!response.ok) throw new Error();
    const inventory: BoardInventory = await response.json();
    for (const board of inventory.devices) {
      if (!board.serial || board.identity_error || board.info?.identity_status !== 'confirmed') continue;
      const name = board.label || board.key;
      devices.set(board.serial, name && name !== board.serial ? name + ' · ' + board.serial : board.serial);
    }
    return {devices, inventoryError: false};
  } catch (error) {
    if (signal.aborted) throw error;
    return {devices, inventoryError: true};
  }
}
