import type {View} from './model';
import {compactTerminal, cursorGutter} from './compact';

// xterm scrolls through complete logical rows. At a readable zoom level the
// phone has a second viewport onto the last screen, below that scrollback.
function followLiveScreen(host: HTMLElement, ctx: View, isCurrent: (view: View) => boolean) {
  let expectedTop = host.scrollTop, expectedLeft = host.scrollLeft, following = true;
  function onScroll() {
    expectedLeft = host.scrollLeft;
    if (host.scrollTop === expectedTop) return;
    following = host.scrollTop + host.clientHeight >= host.scrollHeight - 1;
    expectedTop = host.scrollTop;
  }
  // Mobile browsers can scroll the offscreen helper textarea into view
  // before focusin, even when xterm asked for focus without scrolling.
  function keepReadingPosition() {
    if (!isCurrent(ctx) || !compactTerminal?.matches || !host.classList.contains('terminal-fixed-zoom')) return;
    const buffer = ctx.term.buffer.active;
    if (!following || buffer.viewportY < buffer.baseY) {
      host.scrollTop = expectedTop;
      host.scrollLeft = expectedLeft;
    }
  }
  function revealCursor() {
    if (!compactTerminal?.matches || !isCurrent(ctx) || !following
        || !host.classList.contains('terminal-fixed-zoom')) return;
    const {viewportY, baseY, cursorY} = ctx.term.buffer.active;
    if (viewportY !== baseY || ctx.term.getSelection() || !host.clientHeight) return;
    const screen = ctx.term.element?.querySelector<HTMLElement>('.xterm-screen');
    if (!screen?.offsetHeight) return;
    const height = screen.offsetHeight / ctx.term.rows;
    const top = Math.floor(cursorY * height), bottom = Math.ceil((cursorY + 1) * height) + cursorGutter;
    if (top < host.scrollTop) host.scrollTop = top;
    else if (bottom > host.scrollTop + host.clientHeight) host.scrollTop = bottom - host.clientHeight;
    expectedTop = host.scrollTop;
  }
  const writes = ctx.term.onWriteParsed?.(revealCursor);
  const observer = window.ResizeObserver && new window.ResizeObserver(revealCursor);
  observer?.observe(host);
  host.addEventListener('scroll', onScroll);
  host.addEventListener('focusin', keepReadingPosition);
  return () => {
    writes?.dispose();
    observer?.disconnect();
    host.removeEventListener('scroll', onScroll);
    host.removeEventListener('focusin', keepReadingPosition);
  };
}

interface TouchGesture {
  id: number; x: number; y: number; lastY: number; rowHeight: number; remainder: number; row: number;
  scrolling: boolean; scrollHost: HTMLElement | null;
}

function installTouchScroll(host: HTMLElement, ctx: View, isCurrent: (view: View) => boolean) {
  if (!window.PointerEvent || ctx.sid !== 'serial' && ctx.kind !== 'log') return;
  const viewport = host.parentElement;
  let gesture: TouchGesture | null = null, suppressTap = false;
  let frame = 0, nextRow = 0;
  function canScroll() {
    return isCurrent(ctx) && ctx.term.modes.mouseTrackingMode === 'none'
      && (ctx.term.buffer.active.type === 'normal' || (compactTerminal?.matches
        && host.classList.contains('terminal-fixed-zoom') && host.scrollHeight > host.clientHeight + 1));
  }
  function down(event: PointerEvent) {
    gesture = null;
    suppressTap = false;
    if (event.pointerType !== 'touch' || !event.isPrimary || !canScroll()) return;
    const scrollHost = host.scrollHeight > host.clientHeight + 1 ? host :
      viewport && viewport.scrollHeight > viewport.clientHeight + 1 ? viewport : null;
    var screen = ctx.term.element?.querySelector<HTMLElement>('.xterm-screen');
    var rowHeight = screen ? screen.getBoundingClientRect().height / ctx.term.rows : 0;
    if (rowHeight > 0) gesture = {id:event.pointerId, x:event.clientX, y:event.clientY, lastY:event.clientY,
      rowHeight, remainder:0, row:ctx.term.buffer.active.viewportY, scrolling:false, scrollHost};
  }
  function move(event: PointerEvent) {
    if (!gesture || event.pointerId !== gesture.id || !canScroll()) return;
    if (!gesture.scrolling) {
      var dx = Math.abs(event.clientX - gesture.x), dy = Math.abs(event.clientY - gesture.y);
      if (dx > dy && dx >= 3) { gesture = null; return; }
      if (dy < 3) return;
      gesture.scrolling = true;
      suppressTap = true;
      // xterm can replace the original row while scrolling. Keep the
      // remaining pointer events attached to the stable terminal host.
      host.setPointerCapture?.(event.pointerId);
    }
    let distance = gesture.lastY - event.clientY;
    gesture.lastY = event.clientY;
    var buffer = ctx.term.buffer.active;
    if (buffer.type !== 'normal') {
      if (gesture.scrollHost) gesture.scrollHost.scrollTop += distance;
      return;
    }
    if (gesture.scrollHost && (gesture.row === buffer.baseY || gesture.scrollHost.scrollTop > 0)) {
      const outer = gesture.scrollHost, before = outer.scrollTop;
      outer.scrollTop += distance;
      distance -= outer.scrollTop - before;
      if (Math.abs(distance) < 1) return;
    }
    // The renderer and new output can synchronize the viewport later.
    // Accumulate every touch sample against the gesture's own row.
    gesture.remainder += distance;
    var lines = Math.sign(gesture.remainder) * Math.round(Math.abs(gesture.remainder) / gesture.rowHeight);
    var next = Math.max(0, Math.min(buffer.baseY, gesture.row + lines));
    var moved = next - gesture.row;
    gesture.row = next;
    gesture.remainder -= moved * gesture.rowHeight;
    if (next === buffer.baseY && gesture.remainder > 0) {
      if (gesture.scrollHost) gesture.scrollHost.scrollTop += gesture.remainder;
      gesture.remainder = 0;
    } else if (next === 0 && gesture.remainder < 0) gesture.remainder = 0;
    if (!moved) return;
    nextRow = next;
    if (!frame) frame = window.requestAnimationFrame(() => {
      frame = 0;
      if (isCurrent(ctx) && ctx.term.buffer.active.type === 'normal') ctx.term.scrollToLine(nextRow);
    });
  }
  function end(event: PointerEvent) {
    if (event.type === 'lostpointercapture' && event.target !== host) return;
    if (gesture && event.pointerId === gesture.id) gesture = null;
  }
  function skipLegacyTouch(event: TouchEvent) {
    if (canScroll()) event.stopPropagation();
  }
  function ignoreDragTap(event: MouseEvent) {
    // Short drags can still be classified as taps by the browser.
    // Keep them from focusing xterm and opening the mobile keyboard.
    if (!suppressTap || event.detail === 0 || (event as PointerEvent).pointerType === 'mouse') return;
    event.preventDefault();
    event.stopImmediatePropagation();
    if (event.type === 'click') suppressTap = false;
  }
  var handlers = {pointerdown:down,pointermove:move,pointerup:end,pointercancel:end,
    lostpointercapture:end,touchmove:skipLegacyTouch};
  host.classList.toggle('terminal-touch-scroll', true);
  Object.entries(handlers).forEach(function (entry) {
    host.addEventListener(entry[0], entry[1] as EventListener, {capture:true, passive:true});
  });
  host.addEventListener('mousedown', ignoreDragTap, true);
  host.addEventListener('click', ignoreDragTap, true);
  return function () {
    host.classList.toggle('terminal-touch-scroll', false);
    if (frame) window.cancelAnimationFrame(frame);
    Object.entries(handlers).forEach(function (entry) { host.removeEventListener(entry[0], entry[1] as EventListener, true); });
    host.removeEventListener('mousedown', ignoreDragTap, true);
    host.removeEventListener('click', ignoreDragTap, true);
  };
}

export function bindTerminalScrolling(host: HTMLElement, ctx: View, isCurrent: (view: View) => boolean) {
  const stopTouch = installTouchScroll(host, ctx, isCurrent);
  const stopFollow = followLiveScreen(host, ctx, isCurrent);
  // Some Chromium/Linux themes expose an overlay scrollbar whose track
  // accepts wheel input but ignores a track click.  Keep native dragging,
  // and provide the expected page jump when the click lands on xterm's
  // viewport edge.
  const scrollHandler = function (event: MouseEvent) {
    const viewport = event.target as HTMLElement | null;
    const pointerEvent = event as PointerEvent & {sourceCapabilities?: {firesTouchEvents?: boolean}};
    if (!isCurrent(ctx) || !viewport?.classList || pointerEvent.pointerType === 'touch'
        || pointerEvent.sourceCapabilities?.firesTouchEvents || !viewport.classList.contains('xterm-viewport')) return;
    var rect = viewport.getBoundingClientRect && viewport.getBoundingClientRect();
    if (!rect || event.clientX < rect.right - 24 || !viewport.scrollHeight) return;
    var ratio = Math.max(0, Math.min(1, (event.clientY - rect.top) / rect.height));
    viewport.scrollTop = Math.max(0, ratio * viewport.scrollHeight - viewport.clientHeight / 2);
  };
  host.addEventListener('click', scrollHandler, true);
  // xterm consumes wheel input, but at the first/last line some browsers
  // chain the unused delta to the page.  Stop that chain while preserving
  // xterm's own target listener and scrollbar behavior.
  const wheelHandler = function (event: WheelEvent) {
    if (!isCurrent(ctx) || !event) return;
    var viewport = ctx.term.element && ctx.term.element.querySelector
      ? ctx.term.element.querySelector<HTMLElement>('.xterm-viewport') : null;
    if (!viewport) return;
    var atTop = viewport.scrollTop <= 0;
    var atBottom = viewport.scrollTop + viewport.clientHeight >= viewport.scrollHeight - 1;
    if ((event.deltaY < 0 && atTop) || (event.deltaY > 0 && atBottom)) {
      if (event.preventDefault) event.preventDefault();
    }
    if (event.stopPropagation) event.stopPropagation();
  };
  host.addEventListener('wheel', wheelHandler, { passive: false });
  return () => {
    host.removeEventListener('click', scrollHandler, true);
    host.removeEventListener('wheel', wheelHandler);
    stopTouch?.();
    stopFollow();
  };
}
