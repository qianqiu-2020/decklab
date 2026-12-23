import {boardTypes, type RackLayout} from './station-plan';

const key = 'decklab.u4f.layout.v1';

export interface RackPreferences {
  rack_revision?: string;
  rack_layout?: RackLayout;
  rack_unavailable?: boolean;
}

function layoutOf(value: unknown): RackLayout | undefined {
  if (!value || typeof value !== 'object') return;
  const {bays, acrylic, slot0} = value as RackLayout;
  if (Array.isArray(bays) && bays.length === 4 && bays.every(b => boardTypes.includes(b)) &&
      Array.isArray(acrylic) && acrylic.length === 4 && acrylic.every(v => typeof v === 'boolean') &&
      Number.isInteger(slot0) && slot0 >= 0 && slot0 <= 4 && bays[slot0-1] !== 'empty') {
    return {bays, acrylic, slot0};
  }
}

// A browser draft from an older station is a starting point only. Simply
// opening the viewer must never promote it to the station's layout.
export function readRack(snapshot?: RackPreferences): RackLayout | undefined {
  if (snapshot?.rack_layout !== undefined) return layoutOf(snapshot.rack_layout);
  try { return layoutOf(JSON.parse(localStorage.getItem(key) || 'null')); }
  catch { return; }
}

type SaveState = 'new' | 'saving' | 'saved' | 'changed' | 'conflict' | 'unconfirmed' | 'local' | 'temporary' | 'unavailable';
type Request = (data: object) => Promise<RackPreferences>;

// One writer per dialog. Coalesce edits during a save and never write a newer
// draft against another browser's revision, including after a lost response.
export class RackStorage {
  state: SaveState;
  pending?: Promise<void>;
  private version?: string;
  private next?: RackLayout;

  constructor(snapshot: RackPreferences, private request: Request, private redraw: () => void) {
    this.version = snapshot.rack_revision;
    this.state = snapshot.rack_unavailable || snapshot.rack_layout !== undefined && !layoutOf(snapshot.rack_layout)
      ? 'unavailable' : this.version ? snapshot.rack_layout ? 'saved' : 'new' : 'local';
  }

  async checkVersion() {
    if (!this.version || !['saved', 'new'].includes(this.state)) return;
    const version = this.version;
    try {
      const latest = await this.request({action:'list'});
      if (latest.rack_revision && latest.rack_revision !== version &&
          version === this.version && !this.pending && ['saved', 'new'].includes(this.state)) {
        this.state = 'changed';
        this.redraw();
      }
    } catch { /* A later save still requires the original revision. */ }
  }

  save(plan: RackLayout) {
    const layout = layoutOf(plan);
    if (!layout || ['conflict', 'unconfirmed', 'unavailable'].includes(this.state)) return;
    if (this.state === 'changed') {
      this.state = 'conflict';
      this.redraw();
      return;
    }
    if (!this.version) {
      try {
        localStorage.setItem(key, JSON.stringify(layout));
        this.state = 'local';
      } catch { this.state = 'temporary'; }
    } else {
      this.next = layout;
      if (this.pending) return;
      this.state = 'saving';
      this.pending = this.flush();
    }
    this.redraw();
  }

  private async flush() {
    while (this.next) {
      const layout = this.next;
      this.next = undefined;
      let result: RackPreferences | undefined;
      try {
        result = await this.request({action:'save-rack-layout', rack_layout:layout, rack_revision:this.version});
      } catch {
        // Resolve a lost acknowledgement by reading. Never repeat a write.
        try { result = await this.request({action:'list'}); } catch { /* unconfirmed */ }
      }
      if (!result?.rack_revision || JSON.stringify(layoutOf(result.rack_layout)) !== JSON.stringify(layout)) {
        this.state = result?.rack_revision && result.rack_revision !== this.version ? 'conflict' : 'unconfirmed';
        this.next = undefined;
        break;
      }
      this.version = result.rack_revision;
      if (!this.next) this.state = 'saved';
    }
    this.pending = undefined;
    this.redraw();
  }
}
