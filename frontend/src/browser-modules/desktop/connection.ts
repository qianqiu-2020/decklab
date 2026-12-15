type Provider = 'rdp' | 'vnc';
type Policy = 'accept' | 'system' | 'pin';

export interface SavedConnection {
  provider?: Provider;
  transport?: 'network' | 'usb';
  host?: string;
  port?: number;
  username?: string;
  password_saved?: boolean;
  certificate_policy?: Policy;
  certificate_sha256?: string;
  allow_agent?: boolean;
}
export interface Setup {
  revision: string;
  connection?: SavedConnection;
  hosts?: string[];
  os_family?: string;
  suggested_user?: string;
  quick_connect?: boolean;
  usb_recovery?: boolean;
}
export interface Service {
  id: string;
  provider: Provider;
  host: string;
  port: number;
  certificate_sha256?: string;
  error?: string;
}
export interface Scope {key: string; serial: string; client_id: string}
export interface Target {key: string; serial: string; connectionId?: string}
interface Session {
  id: string;
  login_stage?: string;
  auto_usb?: boolean;
  serial?: string;
  connection_id?: string;
  actor?: string;
  client_id?: string;
}
interface Availability {supported: boolean; quick_connect?: boolean; setup?: Setup; sessions?: Session[]}
type OpenReply = {manual: true; login_stage?: string} | {manual?: false; session: Session};
interface Discovery {candidates?: Service[]; reason?: string}
interface OpenError extends Error {
  status?: number;
  result?: {code?: string; login_stage?: string; details?: object};
}
export interface Editor {
  draw(): void;
  fill(setup: Setup): void;
  makeRequest(scope: Scope): object | undefined;
  show(hasSession: boolean): void;
  hide(): void;
  reset(): void;
  isOpen(): boolean;
  focus(): void;
  setSession(available: boolean): void;
  busy(opening: boolean, detecting: boolean, saving: boolean): void;
  unpin(): void;
  message(text: string): void;
  discover(manual: boolean): {endpoint: object; edited(): boolean} | null;
  discoveryMessage(text: string): void;
  offered(services: Service[], reason: string, autoChoose: boolean): void;
}
interface Options {
  editor: Editor;
  request<T extends object>(url: string, payload?: object, init?: RequestInit): Promise<T>;
  getView(): Target | null;
  version(): number;
  current(view: Target, version: number): boolean;
  clientId?: string;
  maintenanceActor?(): string;
  settingsTimeout?: number;
  canQuickConnect(): boolean;
  sessionId(): string;
  enterSettings(): void;
  closePanel(): void;
  sessionClosed(id: string): void;
  open(force?: boolean, manual?: boolean): void;
  showScreen(): void;
  status(message: string): void;
}
interface OpenActions {
  manual(stage?: string): void;
  connected(session: Session): Promise<void> | void;
  failed(error: OpenError): boolean;
  previous(session?: Session): void;
}

function failure(error: unknown): OpenError {
  return error instanceof Error ? error : new Error(String(error));
}

export function createConnection(options: Options) {
  const {editor, request} = options;
  let availability: Availability | null = null;
  let reading: AbortController | null = null;
  let discovering: object | null = null;
  let saving: object | null = null;
  let opening: number | null = null;

  const setup = () => availability?.setup;
  const isOpening = () => opening === options.version();
  const scope = ({key, serial}: Target): Scope => ({key, serial, client_id:options.clientId || ''});
  const sessions = (view: Target) => {
    const {key, serial, client_id} = scope(view);
    return '/api/desktop/sessions?' + new URLSearchParams({key, serial, sid:options.sessionId(), client_id});
  };
  const syncBusy = () => editor.busy(isOpening(), !!discovering, !!saving);

  async function closeSession(view: Target, sid: string, mode: 'owned' | 'previous' = 'owned') {
    const confirmation = mode === 'previous' ? {takeover:true, connection_id:view.connectionId} : {};
    try {
      const result = await request<{ok?: boolean}>('/api/desktop/close', {...scope(view), sid, ...confirmation});
      if (result.ok !== true) throw new Error('未确认原桌面会话已断开，请重新读取连接状态。');
    } catch (error) {
      if (mode === 'previous' || failure(error).status !== 404) throw error;
    }
  }

  function load(data: Availability) {
    availability = data;
    if (data.setup) editor.fill(data.setup);
  }

  function cancelRead() {
    reading?.abort();
    reading = null;
  }

  function hideForm() {
    discovering = null;
    editor.hide();
    syncBusy();
  }

  function closeOperations() {
    cancelRead();
    discovering = null;
    saving = null;
    opening = null;
    syncBusy();
  }

  function reset() {
    closeOperations();
    availability = null;
    editor.reset();
  }

  async function read(view: Target, ready: () => void, error: (message: string) => void) {
    if (reading) return;
    const version = options.version(), controller = new AbortController();
    reading = controller;
    const timer = setTimeout(() => controller.abort(), options.settingsTimeout || 10000);
    const active = () => reading === controller && options.current(view, version);
    try {
      const data = await request<Availability>(sessions(view), undefined, {signal:controller.signal});
      if (!active()) return;
      load(data);
      ready();
    } catch (caught) {
      if (active()) error(controller.signal.aborted
        ? '读取桌面设置超时，请点击「重新连接画面」重试。' : failure(caught).message);
    } finally {
      clearTimeout(timer);
      if (reading === controller) reading = null;
    }
  }

  function show(automatic = false) {
    const saved = setup();
    if (!saved) return;
    options.enterSettings();
    editor.show(!!options.sessionId());
    syncBusy();
    if (automatic && saved.os_family !== 'buildroot') void discover(false);
  }

  function openSettings() {
    const view = options.getView(), saved = setup();
    if (!view?.serial) return;
    if (editor.isOpen()) { editor.focus(); return; }
    if (saved) {
      editor.fill(saved);
      show();
    } else {
      void read(view, show, options.status);
    }
  }

  async function discover(manual = true) {
    const view = options.getView(), form = editor.discover(manual);
    if (!view?.serial || !form || !editor.isOpen() || discovering || saving) return;
    const version = options.version(), marker = {};
    discovering = marker;
    const active = () => discovering === marker && options.current(view, version) && editor.isOpen();
    syncBusy();
    editor.discoveryMessage('正在检测 VNC／RDP…');
    try {
      const data = await request<Discovery>('/api/desktop/discover', {...scope(view), ...form.endpoint});
      if (active()) editor.offered(data.candidates || [], data.reason || '',
        !form.edited() && (manual || !setup()?.connection?.provider));
    } catch (caught) {
      if (active()) editor.discoveryMessage(failure(caught).message);
    } finally {
      if (discovering === marker) {
        discovering = null;
        if (options.current(view, version)) syncBusy();
      }
    }
  }

  async function save() {
    const view = options.getView();
    if (!view?.serial || !setup() || !editor.isOpen() || saving || discovering || isOpening()) return;
    const payload = editor.makeRequest(scope(view));
    if (!payload) return;
    const version = options.version(), marker = {};
    const active = () => saving === marker && options.current(view, version) && editor.isOpen();
    const closing = options.sessionId();
    saving = marker;
    syncBusy();
    editor.message('正在保存连接设置…');
    try {
      if (closing) {
        await closeSession(view, closing);
        if (!active()) return;
        options.sessionClosed(closing);
      }
      const data = await request<{setup: Setup}>('/api/desktop/configure', payload);
      if (!active()) return;
      load({supported:true, setup:data.setup});
      editor.message('连接设置已保存');
      options.open(true, true);
    } catch (caught) {
      if (active()) editor.message(failure(caught).message);
    } finally {
      if (saving === marker) {
        saving = null;
        syncBusy();
      }
    }
  }

  function dismiss(resume?: boolean) {
    if (!editor.isOpen()) return;
    if (resume && options.sessionId() && !saving) {
      hideForm();
      options.showScreen();
      options.open();
      return;
    }
    options.closePanel();
    availability = null;
  }

  function openRoute(manual: boolean): 'read' | 'setup' | 'quick-open' | 'open' {
    if (!availability) return 'read';
    if (!manual && (setup()?.quick_connect || availability.quick_connect) && options.canQuickConnect()) return 'quick-open';
    return !availability.supported && setup() ? 'setup' : 'open';
  }

  async function openSession(view: Target, version: number, route: 'quick-open' | 'open', actions: OpenActions, autoUSB = false) {
    opening = version;
    syncBusy();
    try {
      const payload = {...scope(view),
        ...((route === 'quick-open' || setup()?.usb_recovery) && {connection_id:view.connectionId}),
        ...(autoUSB && {auto_usb:true})};
      const reply = await request<OpenReply>('/api/desktop/' + route, payload);
      if (!options.current(view, version)) return;
      if (reply.manual) actions.manual(reply.login_stage);
      else await actions.connected(reply.session);
    } catch (caught) {
      if (!options.current(view, version)) return;
      const error = failure(caught);
      const uncertain = !error.status || error.status === 408 || error.status >= 500;
      const readSessions = () => request<Availability>(sessions(view)).catch(() => null);
      let data = uncertain ? await readSessions() : null;
      if (!options.current(view, version)) return;
      const maintainer = options.maintenanceActor?.();
      const original = uncertain && view.connectionId && (maintainer || options.clientId) && data?.sessions?.find(session =>
        session.id && session.serial === view.serial && session.connection_id === view.connectionId
        && (maintainer ? session.actor === maintainer && !session.client_id
          : session.actor === 'web' && session.client_id === options.clientId));
      if (original) {
        await actions.connected(original);
        return;
      }
      if (actions.failed(error)) return;
      if (!uncertain) data = await readSessions();
      if (options.current(view, version)) actions.previous(data?.sessions?.[0]);
    } finally {
      if (opening === version) {
        opening = null;
        syncBusy();
      }
    }
  }

  return {openSettings, openRoute, openSession, read, show, discover, save, dismiss, reset,
    cancelRead, hideForm, closeOperations, closeSession, isOpening, setup,
    invalidate:() => { availability = null; },
    reconnectWithoutPin() {
      const saved = setup();
      if (!saved || saving) return;
      editor.fill(saved);
      editor.unpin();
      show();
      void save();
    }};
}
