/* Pointer, touch and keyboard sorting for the device directory. */
(function (global: Window) {
  'use strict';

  interface Point {clientX: number; clientY: number}
  interface Press {kind: 'pointer' | 'touch'; id: number; start: Point; timer: number}
  interface Directory {
    order(): readonly string[];
    card(id: string): HTMLElement | undefined;
    paint(): void;
    commit(order: readonly string[], id: string): void;
    refresh(focus: string): void;
  }

  function inside(point: Point, rect: DOMRect) {
    return point.clientX >= rect.left && point.clientX <= rect.right &&
      point.clientY >= rect.top && point.clientY <= rect.bottom;
  }

  function stepAtEdge(position: number, start: number, end: number) {
    const band = Math.min(48, (end - start) / 4);
    const depth = position < start + band ? position - start - band : Math.max(0, position - end + band);
    return band > 0 ? Math.round(24 * Math.max(-1, Math.min(1, depth / band))) : 0;
  }

  function sameOrder(a: readonly string[], b: readonly string[]) {
    return a.length === b.length && a.every((id, index) => id === b[index]);
  }

  function mountOrder(grid: HTMLElement, directory: Directory) {
    const doc = grid.ownerDocument || global.document;
    const {h, render} = global.preact;
    let press: Press | null = null;
    let moving = '', label = '', deferred = false, swallowClick = false;
    let preview: string[] | null = null;
    let labelHost: HTMLElement | null = null;
    let animations: Animation[] = [];
    let edge: {timer: number; point: Point} | null = null;
    const order = () => preview || directory.order();

    function paintLabel(point: Point) {
      const props = {className:'device-drag-preview', 'data-i18n-ignore':'', 'aria-hidden':'true'};
      if (!labelHost) {
        labelHost = doc.createElement('div');
        doc.body.appendChild(labelHost);
        render(h('div', props, label), labelHost);
      }
      const node = labelHost.firstChild as HTMLElement;
      const left = Math.max(4, Math.min(point.clientX + 12, global.innerWidth - node.offsetWidth - 4));
      const top = Math.max(4, Math.min(point.clientY + 16, global.innerHeight - node.offsetHeight - 4));
      render(h('div', {...props, style:{left, top}}, label), labelHost);
    }

    function stopEdgeScroll() {
      if (edge) global.clearInterval(edge.timer);
      edge = null;
    }

    function nearEdge({clientX:x, clientY:y}: Point, rect: DOMRect) {
      return (grid.scrollHeight > grid.clientHeight && x >= rect.left && x <= rect.right &&
          y >= rect.top - 32 && y <= rect.bottom + 32) ||
        (grid.scrollWidth > grid.clientWidth && y >= rect.top && y <= rect.bottom &&
          x >= rect.left - 32 && x <= rect.right + 32);
    }

    function scrollAtEdge() {
      if (!moving || !edge) return stopEdgeScroll();
      const rect = grid.getBoundingClientRect(), left = grid.scrollLeft, top = grid.scrollTop;
      const {clientX:x, clientY:y} = edge.point;
      const dx = grid.scrollWidth > grid.clientWidth ? stepAtEdge(x, rect.left, rect.left + grid.clientWidth) : 0;
      const dy = grid.scrollHeight > grid.clientHeight ? stepAtEdge(y, rect.top, rect.top + grid.clientHeight) : 0;
      grid.scrollBy(dx, dy);
      if (dx || dy) previewAt(edge.point, false);
      if (grid.scrollLeft === left && grid.scrollTop === top) stopEdgeScroll();
    }

    function stopAnimations() {
      for (const animation of animations) animation.cancel();
      animations = [];
    }

    function previewAt(point: Point, animate = true) {
      const source = directory.card(moving);
      if (!source || inside(point, source.getBoundingClientRect())) return;

      // Collected geometry belongs to the current paint, including a preview.
      const positions = new Map<string, DOMRect>();
      for (const id of directory.order()) {
        const rect = directory.card(id)?.getBoundingClientRect();
        if (rect) positions.set(id, rect);
      }
      let target = '', distance = Infinity;
      for (const [id, rect] of positions) {
        if (id === moving) continue;
        const dx = Math.max(rect.left - point.clientX, 0, point.clientX - rect.right);
        const dy = Math.max(rect.top - point.clientY, 0, point.clientY - rect.bottom);
        if (dx * dx + dy * dy < distance) {target = id; distance = dx * dx + dy * dy;}
      }
      const rect = positions.get(target);
      if (!rect) return;
      const horizontal = [...positions].some(([id, other]) => id !== target &&
        Math.abs(other.top - rect.top) < 2 && Math.abs(other.left - rect.left) > 2);
      const sameRow = point.clientY >= rect.top && point.clientY <= rect.bottom;
      const after = horizontal && sameRow ? point.clientX > rect.left + rect.width / 2 :
        point.clientY > rect.top + rect.height / 2;
      const next = order().filter(id => id !== moving);
      next.splice(next.indexOf(target) + (after ? 1 : 0), 0, moving);
      if (sameOrder(next, order())) return;
      stopAnimations();
      preview = next;
      directory.paint();

      if (!animate || global.matchMedia?.('(prefers-reduced-motion: reduce)').matches) return;
      for (const [id, start] of positions) {
        const node = directory.card(id);
        if (id === moving || !node?.animate) continue;
        const end = node.getBoundingClientRect();
        if (start.left === end.left && start.top === end.top) continue;
        animations.push(node.animate([
          {transform:`translate(${start.left - end.left}px,${start.top - end.top}px)`},
          {transform:'translate(0,0)'},
        ], {duration:140, easing:'cubic-bezier(.2,.7,.2,1)'}));
      }
    }

    function start(card: HTMLElement, point: Point, kind: Press['kind'], id: number) {
      if (press) return;
      swallowClick = false;
      const source = card.dataset.orderId;
      if (!source || directory.order().length < 2) return;
      const start = {clientX:point.clientX, clientY:point.clientY};
      const timer = global.setTimeout(() => {
        if (press?.timer !== timer) return;
        moving = source;
        label = card.dataset.dragLabel || '';
        swallowClick = true;
        grid.classList.toggle('reordering', true);
        directory.paint();
        paintLabel(start);
      }, 350);
      press = {kind, id, start, timer};
    }

    function finish(point?: Point) {
      if (!press) return;
      global.clearTimeout(press.timer);
      press = null;
      if (moving) {
        if (labelHost) {
          render(null, labelHost);
          labelHost.remove();
          labelHost = null;
        }
        const id = moving, next = preview;
        moving = ''; preview = null; deferred = false;
        stopEdgeScroll();
        stopAnimations();
        grid.classList.remove('reordering');
        const rect = grid.getBoundingClientRect();
        if (point && next && !sameOrder(next, directory.order()) && (inside(point, rect) || nearEdge(point, rect))) {
          directory.commit(next, id);
        } else {
          directory.refresh(id);
        }
      } else if (deferred) {
        // Preserve the original card until the browser delivers the tap's click.
        global.setTimeout(() => {
          if (!press && deferred) {deferred = false; directory.refresh('');}
        }, 0);
      }
    }

    function move(point: Point, event: Event) {
      if (!press) return;
      if (!moving) {
        if (Math.hypot(point.clientX - press.start.clientX, point.clientY - press.start.clientY) > 8) finish();
        return;
      }
      event.preventDefault();
      paintLabel(point);
      const rect = grid.getBoundingClientRect(), near = nearEdge(point, rect);
      if (!inside(point, rect) && !near) return stopEdgeScroll();
      previewAt(point);
      const current = {clientX:point.clientX, clientY:point.clientY};
      if (edge) edge.point = current;
      else if (near) edge = {timer:global.setInterval(scrollAtEdge, 24), point:current};
    }

    function trackedPointer(event: PointerEvent) {
      return press?.kind === 'pointer' && press.id === event.pointerId;
    }
    doc.addEventListener('pointermove', event => {if (trackedPointer(event)) move(event, event);});
    doc.addEventListener('pointerup', event => {if (trackedPointer(event)) finish(event);});
    doc.addEventListener('pointercancel', event => {if (trackedPointer(event)) finish();});

    function trackedTouch(event: TouchEvent) {
      return press?.kind === 'touch' ? Array.from(event.changedTouches).find(touch => touch.identifier === press?.id) : undefined;
    }
    grid.addEventListener('touchmove', event => {
      if (press?.kind === 'touch' && event.touches.length !== 1) return finish();
      const touch = trackedTouch(event);
      if (touch) move(touch, event);
    }, {passive:false});
    grid.addEventListener('touchend', event => {
      const touch = trackedTouch(event);
      if (!touch) return;
      if (moving) event.preventDefault();
      finish(touch);
    }, {passive:false});
    grid.addEventListener('touchcancel', event => {if (trackedTouch(event)) finish();});
    doc.addEventListener('keydown', event => {
      if (press && event.key === 'Escape') {finish(); event.preventDefault();}
    });
    global.addEventListener('blur', () => finish());

    function bind(card: HTMLElement) {
      card.addEventListener('pointerdown', event => {
        if ((event.target as Element | null)?.closest?.('button, .device-output-line span')) return;
        if (event.isPrimary && event.button === 0 && event.pointerType !== 'touch') start(card, event, 'pointer', event.pointerId);
      });
      card.addEventListener('touchstart', event => {
        if ((event.target as Element | null)?.closest?.('button, .device-output-line span')) return;
        if (event.touches.length !== 1) return finish();
        const touch = event.changedTouches[0];
        start(card, touch, 'touch', touch.identifier);
      }, {passive:true});
      card.addEventListener('contextmenu', event => {
        if (press?.kind === 'touch' || moving) event.preventDefault();
      });
    }

    function handleKey(event: KeyboardEvent, id: string) {
      if (!event.altKey || (event.key !== 'ArrowUp' && event.key !== 'ArrowDown')) return false;
      event.preventDefault();
      event.stopPropagation();
      const next = directory.order().slice(), index = next.indexOf(id);
      const target = index + (event.key === 'ArrowUp' ? -1 : 1);
      if (index >= 0 && target >= 0 && target < next.length) {
        [next[index], next[target]] = [next[target], next[index]];
        directory.commit(next, id);
      }
      return true;
    }

    function ignoreClick(event: MouseEvent) {
      if (!swallowClick || event.detail === 0) return false;
      swallowClick = false;
      event.preventDefault();
      return true;
    }

    return {bind, handleKey, ignoreClick, order, pressed:() => !!press, dragging:() => moving,
      deferRefresh() {deferred = !!press; return deferred;}};
  }

  Object.assign(global, {DeckLabDeviceOrder:{mount:mountOrder}});
})(window);
