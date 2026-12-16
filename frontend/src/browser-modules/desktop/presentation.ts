import {mountObservation, type Target as ObservationTarget, type Transport} from './observation';

const {h, render, Fragment} = window.preact;
function translate(text: string) { return window.DeckLabI18n?.translate(text) ?? text; }

interface PanelVisibility {
  observing: boolean;
  screen: boolean;
  input: boolean;
}

function DesktopPanelLayout({observing, screen, input}: PanelVisibility) {
  // Each anchor's children are rendered by the component that owns its state.
  return h(Fragment, null,
    h('div', {className:'desktop-toolbar'},
      h('div', {id:'desktop-drag-handle', className:'desktop-heading'}),
      h('div', {id:'desktop-window-actions', className:'desktop-actions'})),
    h('div', {id:'desktop-control-bar', className:'desktop-control-bar', hidden:observing},
      h('div', {id:'desktop-controls', className:'desktop-actions'})),
    h('div', {id:'desktop-login-guide', className:'log-note', hidden:true}),
    h('section', {id:'desktop-component', className:'desktop-component', 'aria-label':'桌面组件', hidden:true}),
    h('section', {id:'desktop-recovery', className:'desktop-recovery', hidden:true, 'aria-labelledby':'desktop-recovery-title'}),
    h('details', {id:'desktop-error', className:'desktop-error', hidden:true}),
    h('div', {id:'desktop-screen', className:'desktop-screen', hidden:observing || !screen}),
    h('div', {id:'desktop-preview', className:'desktop-preview', hidden:!observing}),
    h('div', {id:'desktop-input-tools', className:'desktop-input-tools', hidden:observing || !input}),
    h('div', {id:'desktop-clipboard', className:'desktop-clipboard', hidden:true}));
}

export function mountPanel(panel: HTMLElement) {
  let previous: PanelVisibility | undefined;
  function update(state: PanelVisibility) {
    if (previous?.observing === state.observing && previous.screen === state.screen && previous.input === state.input) return;
    render(h(DesktopPanelLayout, state), panel);
    previous = state;
  }
  update({observing:false, screen:true, input:true});
  return update;
}

interface PresentationOptions {
  request<T extends object>(url: string, payload?: object, init?: RequestInit): Promise<T>;
  getView(): ObservationTarget | null;
  canPreview(): boolean;
  close(): void;
  onLayout(active: boolean, observing: boolean): void;
  updateVisibility(state: PanelVisibility): void;
  inputStatus(text: string): void;
}
interface Position {x: number; y: number}
interface Drag {id: number; start: Position; panel: Position}

export function transportLabel(session?: Transport) {
  if (session?.transport !== 'usb' && session?.transport !== 'network') return '';
  if (session.provider === 'vnc') return session.transport === 'usb' ? 'WayVNC（USB）' : 'VNC（网络）';
  if (session.provider === 'rdp') return session.transport === 'usb' ? 'RDP（USB）' : 'RDP（网络）';
  return '';
}
function DesktopHeading({observing, metadata}: {observing: boolean; metadata: string[]}) {
  return h(Fragment, null,
    h('strong', {id:'desktop-title'}, translate(observing ? '旁观桌面' : '远程桌面')),
    h('span', {id:'desktop-meta', 'data-i18n-ignore':''},
      [metadata[0], metadata[1] && translate(metadata[1]), metadata[2]].filter(Boolean).join(' · ')));
}
function DesktopWindowActions({floating, toggle, close}: {floating: boolean; toggle(): void; close(): void}) {
  return h(Fragment, null,
    h('button', {id:'desktop-float', type:'button', 'aria-pressed':String(floating), onClick:toggle},
      translate(floating ? '展开桌面' : '悬浮')),
    h('button', {id:'desktop-close', type:'button', onClick:close}, translate('收起桌面')));
}

function DesktopScreen({generation, overlay, readOnly, bindCanvas}: {
  generation: number; overlay: string; readOnly: boolean; bindCanvas(canvas: HTMLCanvasElement | null): void;
}) {
  return h(Fragment, null,
    h('canvas', {key:generation, id:'desktop-image', width:640, height:480, tabIndex:0,
      role:'application', 'aria-label':translate(readOnly ? '只读远程桌面' : '远程桌面，点击画面后使用鼠标和键盘'),
      ref:bindCanvas}),
    h('div', {id:'desktop-overlay', className:'desktop-overlay', hidden:!overlay}, translate(overlay)));
}

export function mountPresentation(byId: (id: string) => HTMLElement, options: PresentationOptions) {
  const panel = byId('desktop-panel'), detail = byId('detail'), handle = byId('desktop-drag-handle');
  const windowActions = byId('desktop-window-actions'), preview = byId('desktop-preview'), screen = byId('desktop-screen');
  let live = false, floating = false, liveScreen = true, inputTools = true;
  let position: Position | null = null, drag: Drag | null = null;
  let metadata: string[] = [], status = '点击画面后控制桌面', overlay = '连接后显示远程桌面';
  let canvas: HTMLCanvasElement | null = null, canvasGeneration = 0;
  let readOnly = false;
  const bindCanvas = (next: HTMLCanvasElement | null) => { canvas = next; };
  const observation = mountObservation(preview, {
    request:options.request, getView:options.getView, canPreview:options.canPreview,
    onUnavailable:options.close,
    onFrame:(serial, transport) => setMetadata(serial, transportLabel(transport)),
  }, translate);

  function setMetadata(serial: string, label = '', dimensions = '') {
    metadata = [serial, label, dimensions];
    drawHeading();
  }
  function drawHeading() {
    render(h(DesktopHeading, {observing:observation.active(), metadata}), handle);
  }
  function drawScreen() {
    render(h(DesktopScreen, {generation:canvasGeneration, overlay, readOnly, bindCanvas}), screen);
  }
  function renewCanvas() {
    // Decode callbacks from an old stream can paint only its detached canvas.
    canvasGeneration++;
    readOnly = false;
    drawScreen();
    if (!canvas) throw new Error(translate('无法打开远程桌面画面'));
    return canvas;
  }
  function place() {
    if (!position || !floating || panel.hidden || panel.matches(':fullscreen')) return;
    const bounds = detail.getBoundingClientRect(), box = panel.getBoundingClientRect();
    const {borderLeftWidth, borderRightWidth, borderTopWidth, borderBottomWidth} = window.getComputedStyle(detail);
    // Grid tracks can have fractional dimensions. Integer DOM metrics can
    // place the viewer just outside its track, on top of the Agent sidebar.
    const width = bounds.width - parseFloat(borderLeftWidth) - parseFloat(borderRightWidth);
    const height = bounds.height - parseFloat(borderTopWidth) - parseFloat(borderBottomWidth);
    const x = Math.max(0, Math.min(position.x, width - box.width));
    const y = Math.max(0, Math.min(position.y, height - box.height));
    panel.style.setProperty('--desktop-left', x + 'px');
    panel.style.setProperty('--desktop-top', y + 'px');
    panel.classList.add('desktop-positioned');
  }
  function toggle() {
    floating = !floating;
    layout();
  }
  function updateVisibility() {
    options.updateVisibility({observing:observation.active(), screen:liveScreen, input:inputTools});
  }
  function layout() {
    const observing = observation.active(), show = live || observing;
    panel.hidden = !show;
    detail.classList.toggle('desktop-active', show && !floating);
    detail.classList.toggle('desktop-floating', show && floating);
    updateVisibility();
    render(h(DesktopWindowActions, {floating, toggle, close:options.close}), windowActions);
    options.onLayout(live, observing);
    place();
  }
  function redraw() {
    drawHeading();
    observation.draw();
    options.inputStatus(status);
    drawScreen();
    layout();
  }
  function stopObservation() {
    if (!observation.stop()) return false;
    liveScreen = inputTools = true;
    updateVisibility();
    drawHeading();
    return true;
  }
  function observe(target: ObservationTarget) {
    if (!observation.start(target)) return;
    floating = true;
    setMetadata(target.serial || '');
    layout();
    byId('desktop-close').focus();
  }

  // Keep the drag target across toolbar updates, including while it holds the pointer.
  handle.addEventListener('pointerdown', event => {
    if (!floating || event.button !== 0 || drag || panel.matches(':fullscreen')) return;
    const bounds = detail.getBoundingClientRect(), box = panel.getBoundingClientRect();
    drag = {id:event.pointerId, start:{x:event.clientX, y:event.clientY},
      panel:{x:box.left - bounds.left - detail.clientLeft, y:box.top - bounds.top - detail.clientTop}};
    handle.setPointerCapture(event.pointerId);
    panel.classList.add('desktop-dragging');
    event.preventDefault();
  });
  handle.addEventListener('pointermove', event => {
    if (drag?.id !== event.pointerId) return;
    position = {x:drag.panel.x + event.clientX - drag.start.x, y:drag.panel.y + event.clientY - drag.start.y};
    place();
  });
  handle.addEventListener('lostpointercapture', () => {
    drag = null;
    panel.classList.remove('desktop-dragging');
  });
  if (window.ResizeObserver) new window.ResizeObserver(place).observe(detail);
  panel.addEventListener('fullscreenchange', place);

  redraw();
  return {
    setMetadata, redraw, observe, stopObservation, renewCanvas,
    status(text: string) { status = text; options.inputStatus(status); },
    overlay(text: string) { overlay = text || ''; drawScreen(); },
    setReadOnly(value: boolean) { readOnly = value; drawScreen(); },
    live(active: boolean) { live = active; layout(); },
    windowOpen() { return live || observation.active(); },
    isFloating() { return floating; },
    observing:observation.active, matches:observation.matches,
    screen(show: boolean) { liveScreen = show; updateVisibility(); },
    inputTools(show: boolean) { inputTools = show; updateVisibility(); },
  };
}
