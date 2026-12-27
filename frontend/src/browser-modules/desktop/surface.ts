/* Render and interact with a remote desktop frame on one live canvas. */
interface Position {x: number; y: number}
interface PointerInput extends Position {type: 'pointer'; buttons: number}
type Input = PointerInput | {type: 'wheel'; x: number; y: number; steps: number}
  | {type: 'key'; keysym: number; code: string; down: boolean}
  | {type: 'release'; reason: string};
interface Display {
  resize(width: number, height: number): void;
  autoscale(width: number, height: number): void;
  scale: number;
  imageRect(x: number, y: number, width: number, height: number, mime: string, bytes: Uint8Array): void;
  blitImage(x: number, y: number, width: number, height: number, bytes: Uint8Array, offset: number): void;
  flip(): void;
  flush(): Promise<void> | void;
}
interface Keyboard {
  grab(): void;
  ungrab(): void;
  onkeyevent(keysym: number, code: string, down: boolean): void;
}
interface KeyboardCapture {
  lock(keys: string[]): Promise<void>;
  unlock(): void;
}
interface SurfaceOptions {
  canvas: HTMLCanvasElement;
  viewport: HTMLElement;
  Display: new (canvas: HTMLCanvasElement) => Display;
  Keyboard: new (canvas: HTMLCanvasElement) => Keyboard;
  send(input: Input, motion: boolean): boolean | void;
  requestAnimationFrame?: typeof requestAnimationFrame;
  cancelAnimationFrame?: typeof cancelAnimationFrame;
  onKeyLockUnavailable?(unavailable: boolean): void;
  useF8?(): boolean;
  copyDragEnabled?(): boolean;
  copy?(): void;
  paste?(text: string, codes: string[]): void;
}
interface Rectangle extends Position {
  width: number;
  height: number;
  frame_width: number;
  frame_height: number;
  mime: string;
}

const keysyms: Readonly<Record<string, number | undefined>> = {
  ControlLeft: 0xffe3, AltLeft: 0xffe9, ShiftLeft: 0xffe1,
  MetaLeft: 0xffeb, MetaRight: 0xffec, ArrowRight: 0xff53, Delete: 0xffff, Tab: 0xff09, Escape: 0xff1b, KeyC: 0x63, KeyV: 0x76
};
const buttonMasks = [1, 2, 4];

export function integer(value: unknown, low: number, high: number) { return typeof value === 'number' && Number.isInteger(value) && value >= low && value <= high; }
export function createSurface(options: SurfaceOptions) {
  const {canvas, viewport} = options;
  const display = new options.Display(canvas), keyboard = new options.Keyboard(canvas);
  let width = 0, height = 0, writable = false, disposed = false, grabbed = false;
  const keys = new Map<string, number>(), clipboardKeys = new Set<string>();
  let buttons = 0, pointer: Position = {x: 0, y: 0}, scale = 'fit';
  let pasteWithShift = false, superFromF8 = false, wheelRemainder = 0;
  let copyDrag: (Position & {id: number}) | null = null;
  let pendingMove: PointerInput | null = null, moveTimer: number | null = null;
  const raf = options.requestAnimationFrame || window.requestAnimationFrame || function (fn) { return setTimeout(fn, 16); };
  const caf = options.cancelAnimationFrame || window.cancelAnimationFrame || clearTimeout;
  function send(event: Input, motion = false) {
    if (disposed || !writable) return false;
    return options.send(event, !!motion) !== false;
  }
  function flushMove() {
    if (moveTimer !== null) { caf(moveTimer); moveTimer = null; }
    if (pendingMove) { const event = pendingMove; pendingMove = null; send(event, true); }
  }
  function position(event: Pick<MouseEvent, 'clientX' | 'clientY'>) {
    const rect = canvas.getBoundingClientRect();
    if (!width || !height || !rect.width || !rect.height) return null;
    return {x: Math.max(0, Math.min(width - 1, Math.floor((event.clientX - rect.left) * width / rect.width))),
            y: Math.max(0, Math.min(height - 1, Math.floor((event.clientY - rect.top) * height / rect.height)))};
  }
  function emitKey(keysym: number, code: string, down: boolean) {
    if (!writable || disposed || !integer(keysym, 0, 0xffffffff)) return;
    flushMove();
    if (down) keys.set(code, keysym); else keys.delete(code);
    send({type: 'key', keysym: keysym, code: code, down: !!down});
  }
  keyboard.onkeyevent = emitKey;
  let keyboardLock: {api: KeyboardCapture; active?: boolean} | null = null;
  function keyHint(unavailable: boolean) {
    if (options.onKeyLockUnavailable) options.onKeyLockUnavailable(unavailable);
  }
  // A Super tap opens the remote overview. Defer captured Command until we
  // know whether it belongs to local copy/paste. Track each side until keyup
  // so a second chord can reuse a held Command even after pasting.
  const commandKeys = new Map<string, boolean>();
  function commandChord(clipboard: boolean) {
    commandKeys.forEach((_, code) => {
      commandKeys.set(code, false);
      if (!clipboard && !keys.has(code)) emitKey(keysyms[code]!, code, true);
    });
  }
  function unlockSystemKeys() {
    commandKeys.clear();
    if (keyboardLock) {
      ['MetaLeft','MetaRight'].forEach(code => {
        const keysym = keys.get(code);
        if (keysym !== undefined) emitKey(keysym, code, false);
      });
      keyboardLock.api.unlock(); keyboardLock = null;
    }
    keyHint(false);
  }
  function systemKeys() {
    const api = (window.navigator as Navigator & {keyboard?: KeyboardCapture} | undefined)?.keyboard;
    const doc = window.document;
    if (!grabbed || !doc || doc.activeElement !== canvas || !doc.fullscreenElement ||
        !doc.fullscreenElement.contains(canvas)) { unlockSystemKeys(); return; }
    if (!api || !api.lock) { keyHint(true); return; }
    if (keyboardLock) return;
    const request: {api: KeyboardCapture; active?: boolean} = {api};
    keyboardLock = request;
    // A denied request is retried only after the user refocuses the viewer.
    api.lock(['MetaLeft', 'MetaRight', 'Tab']).then(function () {
      if (keyboardLock === request) { request.active = true; keyHint(false); }
    }).catch(function () { if (keyboardLock === request) keyHint(true); });
  }
  function grab() { if (!disposed && writable && !grabbed) { keyboard.grab(); grabbed = true; systemKeys(); } }
  function release(reason?: string) {
    clipboardKeys.clear(); pasteWithShift = false; copyDrag = null; superFromF8 = false;
    unlockSystemKeys(); flushMove();
    if (grabbed) { keyboard.ungrab(); grabbed = false; }
    keys.forEach(function (keysym, code) { send({type: 'key', keysym: keysym, code: code, down: false}); });
    keys.clear();
    if (buttons) send({type: 'pointer', x: pointer.x, y: pointer.y, buttons: 0});
    buttons = 0; wheelRemainder = 0;
    send({type: 'release', reason: reason || 'focus-lost'});
  }
  function pointerDown(event: PointerEvent) {
    if (!writable || event.button > 2 || event.button < 0) return;
    event.preventDefault(); canvas.focus({preventScroll: true}); grab();
    if (event.metaKey) commandChord(false);
    const point = position(event); if (!point) return;
    flushMove(); pointer = point;
    buttons |= buttonMasks[event.button];
    if (canvas.setPointerCapture && event.pointerId != null) canvas.setPointerCapture(event.pointerId);
    const accepted = send({type: 'pointer', x: point.x, y: point.y, buttons: buttons});
    copyDrag = accepted && buttons === 1 && event.isPrimary !== false && options.copyDragEnabled && options.copyDragEnabled()
      ? {id:event.pointerId, x:event.clientX, y:event.clientY} : null;
  }
  function pointerMove(event: PointerEvent) {
    if (!writable) return;
    const point = position(event); if (!point) return;
    pointer = point;
    pendingMove = {type: 'pointer', x: point.x, y: point.y, buttons: buttons};
    if (moveTimer === null) moveTimer = raf(function () { moveTimer = null; flushMove(); });
  }
  function pointerUp(event: PointerEvent) {
    if (event.button > 2 || event.button < 0) return;
    event.preventDefault(); flushMove();
    pointer = position(event) || pointer;
    buttons &= ~buttonMasks[event.button];
    const accepted = send({type: 'pointer', x: pointer.x, y: pointer.y, buttons: buttons});
    const drag = copyDrag; copyDrag = null;
    if (accepted && drag && drag.id === event.pointerId && event.button === 0 && !buttons &&
        Math.hypot(event.clientX - drag.x, event.clientY - drag.y) >= 4 && options.copyDragEnabled?.() &&
        combination(pasteCodes('KeyC', true), true)) options.copy?.();
    if (!buttons && canvas.releasePointerCapture && event.pointerId != null &&
        (!canvas.hasPointerCapture || canvas.hasPointerCapture(event.pointerId))) canvas.releasePointerCapture(event.pointerId);
  }
  function wheel(event: WheelEvent) {
    if (!writable) return;
    event.preventDefault(); flushMove();
    const point = position(event); if (!point) return;
    wheelRemainder = Math.max(-20, Math.min(20, wheelRemainder +
      event.deltaY * (event.deltaMode === 1 ? 1 : event.deltaMode === 2 ? 12 : 1 / 40)));
    let steps = Math.trunc(wheelRemainder);
    if (!steps) return;
    steps = Math.max(-20, Math.min(20, steps)); wheelRemainder -= steps;
    send({type: 'wheel', x: point.x, y: point.y, steps: steps});
  }
  function layout() {
    if (!width || !height || disposed) return;
    if (scale === 'fit') display.autoscale(Math.max(1, viewport.clientWidth), Math.max(1, viewport.clientHeight));
    else display.scale = Number(scale);
  }
  function combination(codes: string[], clipboard = false) {
    if (!writable || codes.some(function (code) { return !keysyms[code]; })) return false;
    if (clipboard) ['MetaLeft','MetaRight'].forEach(function (code) {
      const keysym = keys.get(code);
      if (keysym !== undefined) emitKey(keysym, code, false);
    });
    const pressed = codes.filter(function (code) { return !keys.has(code); });
    pressed.forEach(function (code) { emitKey(keysyms[code]!, code, true); });
    pressed.reverse().forEach(function (code) { emitKey(keysyms[code]!, code, false); });
    return true;
  }
  function clipboardKey(event: KeyboardEvent) {
    const meta = event.code === 'MetaLeft' || event.code === 'MetaRight';
    const captured = keyboardLock && keyboardLock.active;
    const apple = /Mac|iPhone|iPad/.test(window.navigator?.platform || '');
    const commandClipboard = apple && event.metaKey && ['KeyC','KeyV'].includes(event.code);
    if (captured && event.metaKey && event.type === 'keydown' && !meta &&
        event.code !== 'ShiftLeft' && event.code !== 'ShiftRight') commandChord(commandClipboard && !event.altKey);
    if (event.code === 'F8' && (superFromF8 || event.type === 'keydown' && !event.repeat &&
        writable && options.useF8 && options.useF8() && !keys.has('MetaLeft'))) {
      event.preventDefault(); event.stopImmediatePropagation();
      if (!event.repeat) {
        superFromF8 = event.type === 'keydown';
        emitKey(0xffeb, 'MetaLeft', superFromF8);
      }
      return;
    }
    if (meta) {
      event.preventDefault(); event.stopImmediatePropagation();
      if (writable && captured && !(superFromF8 && event.code === 'MetaLeft')) {
        if (apple && event.type === 'keydown') {
          if (!event.repeat) commandKeys.set(event.code, true);
          return;
        }
        if (commandKeys.get(event.code)) emitKey(keysyms[event.code]!, event.code, true);
        commandKeys.delete(event.code);
        if (event.type === 'keydown' && !event.repeat || event.type === 'keyup' && keys.has(event.code))
          emitKey(keysyms[event.code]!, event.code, event.type === 'keydown');
      } else if (writable) keyHint(true);
      return;
    }
    // macOS may omit keyup for a Command chord. Never consume the release
    // of a later, independently pressed key.
    if (event.type === 'keydown' && !event.repeat) clipboardKeys.delete(event.code);
    if (event.type === 'keydown' && event.metaKey && !captured && !commandClipboard) {
      event.preventDefault(); event.stopImmediatePropagation();
      if (!keys.has(event.code)) clipboardKeys.add(event.code);
      return;
    }
    if (event.type === 'keyup') {
      if (clipboardKeys.delete(event.code)) { event.preventDefault(); event.stopImmediatePropagation(); }
      return;
    }
    if (!writable || event.altKey || !(event.ctrlKey || commandClipboard)
        || !['KeyC','KeyV'].includes(event.code)) return;
    event.stopImmediatePropagation();
    clipboardKeys.add(event.code);
    if (event.code === 'KeyV') {
      if (event.repeat) { event.preventDefault(); return; }
      pasteWithShift = event.shiftKey;
      // Let the browser fire its native paste event, including on HTTP.
      return;
    }
    event.preventDefault();
    if (!event.repeat && options.copy && combination(pasteCodes('KeyC', event.shiftKey), true)) options.copy();
  }
  function pasteCodes(key: string, shift: boolean) { return shift ? ['ControlLeft','ShiftLeft',key] : ['ControlLeft',key]; }
  function paste(event: ClipboardEvent) {
    if (!writable || !options.paste || !event.clipboardData) return;
    event.preventDefault();
    const codes = pasteCodes('KeyV', pasteWithShift);
    pasteWithShift = false;
    options.paste(event.clipboardData.getData('text/plain'), codes);
  }
  canvas.addEventListener('keydown', clipboardKey, true);
  canvas.addEventListener('keyup', clipboardKey, true);
  canvas.addEventListener('paste', paste);
  const handlers: {[K in keyof HTMLElementEventMap]?: (event: HTMLElementEventMap[K]) => void} = {pointerdown: pointerDown, pointermove: pointerMove, pointerup: pointerUp,
    pointercancel: function () { release('pointer-cancelled'); },
    lostpointercapture: function () { if (buttons) release('pointer-capture-lost'); },
    wheel: wheel, contextmenu: function (event) { event.preventDefault(); },
    focus: grab, blur: function () { release('focus-lost'); }};
  (Object.keys(handlers) as (keyof HTMLElementEventMap)[]).forEach(name => {
    const handler = handlers[name] as EventListener;
    canvas.addEventListener(name, handler, name === 'wheel' ? {passive: false} : false);
  });
  const observer = window.ResizeObserver ? new window.ResizeObserver(layout) : null;
  if (observer) observer.observe(viewport);
  return {
    draw: function (rectangle: Rectangle, bytes: Uint8Array) {
      if (disposed) return Promise.resolve(false);
      const w = rectangle.frame_width, h = rectangle.frame_height;
      if (!integer(w, 1, 8192) || !integer(h, 1, 8192) || w * h > 32 * 1024 * 1024 ||
          !integer(rectangle.x, 0, w - 1) || !integer(rectangle.y, 0, h - 1) ||
          !integer(rectangle.width, 1, w - rectangle.x) || !integer(rectangle.height, 1, h - rectangle.y)) {
        return Promise.reject(new Error('桌面画面尺寸无效，请重新连接'));
      }
      if (width !== w || height !== h) {
        release('display-resized'); width = w; height = h; display.resize(w, h); layout();
      }
      if (rectangle.mime === 'image/png' || rectangle.mime === 'image/jpeg') {
        display.imageRect(rectangle.x, rectangle.y, rectangle.width, rectangle.height, rectangle.mime, bytes);
      } else if (rectangle.mime === 'application/x-rgba' && bytes.byteLength === rectangle.width * rectangle.height * 4) {
        display.blitImage(rectangle.x, rectangle.y, rectangle.width, rectangle.height, bytes, 0);
      } else return Promise.reject(new Error('桌面画面格式不受支持'));
      display.flip();
      return Promise.resolve(display.flush()).then(function () { return !disposed; });
    },
    setWritable: function (value: boolean, localOnly = false) {
      if (!value && writable) {
        if (localOnly) writable = false;
        release('input-disabled');
      }
      writable = !!value;
      if (writable && window.document && window.document.activeElement === canvas) grab();
    },
    scale: function (value: string) { scale = value; layout(); },
    resize: layout,
    systemKeys: systemKeys,
    flush: function () { return Promise.resolve(display.flush()).then(function () { return !disposed; }); },
    focus: function () { canvas.focus({preventScroll: true}); grab(); },
    release: release,
    combination: combination,
    dispose: function () {
      if (disposed) return;
      release('viewer-closed'); writable = false; disposed = true;
      if (moveTimer !== null) caf(moveTimer);
      pendingMove = null;
      if (observer) observer.disconnect();
      canvas.removeEventListener('keydown', clipboardKey, true);
      canvas.removeEventListener('keyup', clipboardKey, true);
      canvas.removeEventListener('paste', paste);
      (Object.keys(handlers) as (keyof HTMLElementEventMap)[]).forEach(name => {
        canvas.removeEventListener(name, handlers[name] as EventListener);
      });
    }
  };
}
