type Provider = 'rdp' | 'vnc';
export type Detection = 'auto' | 'usb';
type Policy = 'accept' | 'system' | 'pin';

export interface SavedConnection {
  provider?: Provider;
  transport?: 'network' | Detection;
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
  auto_detect?: boolean;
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
  transport?: string;
  login_stage?: string;
  auto_usb?: boolean;
  auto_detect?: boolean;
  identified_via?: 'adb' | 'serial-ssh';
  serial?: string;
  connection_id?: string;
  actor?: string;
  client_id?: string;
}
interface Availability {supported: boolean; code?: string; quick_connect?: boolean; setup?: Setup; sessions?: Session[]}
type OpenReply = {manual: true; login_stage?: string} | {manual?: false; session: Session};
interface Discovery {candidates?: Service[]; reason?: string}
export interface OpenError extends Error {
  status?: number;
  result?: {code?: string; login_stage?: string; details?: object; serial_hosts?: string[]; saved_entry?: boolean};
}
export interface Editor {
  draw(): void;
  fill(setup: Setup, networkHost?: string): void;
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
  componentMissing(view: Target): void;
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
  settingsChanged(error: OpenError): void;
  failed(error: OpenError, noSession: boolean): boolean;
  previous(session?: Session): void;
}

function failure(error: unknown): OpenError {
  return error instanceof Error ? error : new Error(String(error));
}

function uncertain(error: OpenError) {
  return !error.status || error.status === 408 || error.status >= 500;
}

function sameMethod(session: Session, method?: Detection) {
  return (session.auto_detect === true) === (method === 'auto') && (session.auto_usb === true) === (method === 'usb');
}

export function createConnection(options: Options) {
  const {editor, request} = options;
  let availability: Availability | null = null;
  let reading: AbortController | null = null;
  let discovering: object | null = null;
  let saving: object | null = null;
  let opening: number | null = null;
  let pendingOpen: AbortController | null = null;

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
    const version = options.version();
    let result: {ok?: boolean};
    try {
      result = await request<{ok?: boolean}>('/api/desktop/close', {...scope(view), sid, ...confirmation});
    } catch (error) {
      const reason = failure(error);
      if (mode === 'owned' && reason.status === 404) return;
      // A dropped close reply is not permission to close a replacement
      // session. Continue only if the same attachment now has no session.
      if (view.connectionId && uncertain(reason) && options.current(view, version)) {
        const state = await request<Availability>(sessions(view)).catch(() => null);
        if (options.current(view, version) && Array.isArray(state?.sessions) && !state.sessions.length) return;
      }
      throw error;
    }
    if (result.ok !== true) throw new Error('未确认原桌面会话已断开，请重新读取连接状态。');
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
    pendingOpen?.abort();
    pendingOpen = null;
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

  function componentMissing(view: Target) {
    // No board probe or saved credentials can fix a missing workstation component.
    // Discard the cached route so reconnect starts with a fresh capability read.
    availability = null;
    hideForm();
    options.componentMissing(view);
  }

  function missingWorker(data: Availability | null) {
    return data?.code === 'desktop-component-missing' && !data.supported && !data.sessions?.length;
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
      if (missingWorker(data)) return componentMissing(view);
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

  function openSettings(networkHost?: string) {
    const view = options.getView(), saved = setup();
    if (!view?.serial) return;
    if (editor.isOpen()) { editor.focus(); return; }
    if (saved) {
      editor.fill(saved, networkHost);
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
      if (!active()) return;
      const error = failure(caught);
      if (!options.sessionId() && error.result?.code === 'desktop-component-missing') return componentMissing(view);
      editor.discoveryMessage(error.message);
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
      const automatic = 'transport' in payload && payload.transport === 'auto';
      const data = await request<{setup: Setup}>('/api/desktop/configure',
        automatic ? {...payload, connection_id:view.connectionId} : payload);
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

  async function openSession(view: Target, version: number, route: 'quick-open' | 'open', actions: OpenActions, method?: Detection) {
    opening = version;
    const revision = setup()?.revision;
    const controller = new AbortController();
    pendingOpen = controller;
    const active = () => pendingOpen === controller && options.current(view, version);
    syncBusy();
    try {
      const payload = {...scope(view),
        ...((route === 'quick-open' || setup()?.usb_recovery || setup()?.auto_detect) && {connection_id:view.connectionId}),
        ...(method === 'usb' && {auto_usb:true}),
        ...(method === 'auto' && {auto_detect:true, revision})};
      const reply = await request<OpenReply>('/api/desktop/' + route, payload, {signal:controller.signal});
      if (!active()) return;
      if (reply.manual) actions.manual(reply.login_stage);
      else await actions.connected(reply.session);
    } catch (caught) {
      if (!active()) return;
      const error = failure(caught);
      // The worker reports a confirmed authentication refusal as HTTP 502.
      // An unrelated older session cannot supersede that receipt.
      const lost = uncertain(error) && error.result?.code !== 'desktop-authentication-failed';
      const conflict = error.status === 409 && !error.result?.code && !!revision;
      const readSessions = () => request<Availability>(sessions(view), undefined, {signal:controller.signal}).catch(() => null);
      const recheck = lost || conflict || error.result?.code === 'desktop-component-missing';
      let data = recheck ? await readSessions() : null;
      if (!active()) return;
      const maintainer = options.maintenanceActor?.();
      const original = lost && view.connectionId && (maintainer || options.clientId) && data?.sessions?.find(session =>
        session.id && session.serial === view.serial && session.connection_id === view.connectionId
        && sameMethod(session, method)
        && (maintainer ? session.actor === maintainer && !session.client_id
          : session.actor === 'web' && session.client_id === options.clientId));
      if (original) {
        await actions.connected(original);
        return;
      }
      if (missingWorker(data)) return componentMissing(view);
      // A revision belongs to the whole workstation. A change can be
      // unrelated to this board, so refresh the choices but never silently
      // submit the old action against the new settings.
      const changed = data?.setup?.revision !== revision || method === 'auto' && !data?.setup?.auto_detect;
      if ((lost || conflict) && !editor.isOpen() && revision && (data?.setup?.revision || conflict) && changed) {
        if (data?.setup?.revision) load(data);
        else availability = null;
        actions.settingsChanged(error);
        return;
      }
      if (actions.failed(error, Array.isArray(data?.sessions) && data.sessions.length === 0)) return;
      if (!recheck) data = await readSessions();
      if (active()) actions.previous(data?.sessions?.[0]);
    } finally {
      if (pendingOpen === controller) {
        pendingOpen = null;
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
