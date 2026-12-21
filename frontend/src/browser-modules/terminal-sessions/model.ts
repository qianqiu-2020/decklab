export type Controller = TerminalInputLease;
export interface TerminalState {controller?: Controller | null; control_revision?: number; release_supported?: boolean}
export interface Session {
  sid: string;
  kind: 'serial' | 'log' | 'ssh' | 'adb';
  actor?: string;
  share_creator?: string;
  collaborator?: {id: string; name: string};
  alive?: boolean;
  ip?: string;
  label?: string;
  log_error?: string;
  persistent?: boolean;
  dedicated?: boolean;
  terminal_state?: TerminalState;
  archive?: ArchiveSource;
}
export interface View {
  key: string;
  serial?: string;
  connectionId?: string;
  sid: string;
  kind: Session['kind'];
  readonly?: boolean;
  canTakeover?: boolean;
  sessionController?: Controller | null;
  returnController?: Controller | null;
  inputOwner?: Controller | null;
  controllerRevision?: number;
  sessionsSeq: number;
  inputQueue: unknown[];
  releaseSupported?: boolean;
  adbConnecting?: boolean;
  connecting?: boolean;
  sshUserHint?: string;
}

export interface ArchiveAnchor {file: string; off: number}
export interface ArchivePayload {data?: string; data_b64?: string}
export interface ArchiveReply extends ArchivePayload {error?: string; start_off?: number; off?: number; size?: number; more?: boolean}
export interface ArchiveSnapshot {target: string; payload: ArchivePayload; status: string}
export interface ArchiveSource {
  name: string;
  url: string;
  anchor?: ArchiveAnchor | null;
  query: string;
  snapshot?: ArchiveSnapshot;
}
export interface ArchiveView extends View {archiveSearchQuery?: string}

export function sessionIdentity(view: View) {
  return JSON.stringify([view.key, view.serial, view.connectionId, view.sid]);
}
