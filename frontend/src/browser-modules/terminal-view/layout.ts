import type {Geometry, View} from './model';
import {compactTerminal, cursorGutter} from './compact';

export function createTerminalLayout(host: HTMLElement, archive: HTMLElement, terminalVisible: (view: View) => boolean) {
  var DEFAULT_TERMINAL_FONT_SIZE = 14.5;
  var fontSizes = [10, 12, 14.5, 16, 18, 20, 22, 24];
  var autoFontSize = true;
  var preferredFontSize = DEFAULT_TERMINAL_FONT_SIZE;
  var fontPreferenceKey = 'decklab-terminal-font-size';
  try {
    var storedFont = Number(window.localStorage.getItem(fontPreferenceKey));
    if (fontSizes.includes(storedFont)) {
      preferredFontSize = storedFont;
      autoFontSize = false;
    }
  } catch (_) {}
  function updateArchiveFontSize() {
    archive.style?.setProperty?.('--terminal-font-size', preferredFontSize + 'px');
  }
  updateArchiveFontSize();

  function setFontSize(value: string | number) {
    var auto = value === 'auto';
    var size = auto ? DEFAULT_TERMINAL_FONT_SIZE : Number(value);
    if (!fontSizes.includes(size) || (autoFontSize === auto && preferredFontSize === size)) return false;
    autoFontSize = auto;
    preferredFontSize = size;
    updateArchiveFontSize();
    try { window.localStorage.setItem(fontPreferenceKey, String(value)); } catch (_) {}
    return true;
  }

  function rememberLayout() {
    // Sidebar layouts clip this measured host in a separate scroll container.
    // FitAddon continues to measure the same terminal area during a drag.
    const bounds = host.getBoundingClientRect?.();
    if (bounds && bounds.width > 0 && bounds.height > 0) {
      host.style.setProperty('--terminal-layout-width', bounds.width + 'px');
      host.style.setProperty('--terminal-layout-height', bounds.height + 'px');
    }
  }
  document.addEventListener('decklab:before-sidebar-open', rememberLayout);

  function visibleTerminalRows(ctx: View, dimensions?: Geometry | null) {
    var proposed = dimensions && dimensions.rows ? dimensions.rows : ctx.term.rows;
    var element = ctx.term.element;
    if (!element || !element.querySelector) return proposed;
    var viewport = element.querySelector<HTMLElement>('.xterm-viewport');
    var screen = element.querySelector<HTMLElement>('.xterm-screen');
    var cellHeight = screen && ctx.term.rows
      ? screen.getBoundingClientRect().height / ctx.term.rows : 0;
    return viewport && viewport.clientHeight && cellHeight > 0
      ? Math.min(proposed, Math.floor(viewport.clientHeight / cellHeight)) : proposed;
  }
  function cellDimensions(ctx: View) {
    var render = ctx.term._core && ctx.term._core._renderService;
    var cell = render && render.dimensions.css && render.dimensions.css.cell;
    // CharSizeService measures synchronously when fontSize changes. Renderer
    // dimensions can still describe the previous font until the next frame;
    // using those in the fitting loop repeatedly shrinks an already-fit grid.
    var chars = ctx.term._core && ctx.term._core._charSizeService;
    if (chars && chars.width > 0 && chars.height > 0) {
      var dpr = window.devicePixelRatio || 1;
      cell = {width: chars.width + Math.round(ctx.term.options.letterSpacing || 0) / dpr,
        height: Math.floor(Math.ceil(chars.height * dpr) * (ctx.term.options.lineHeight || 1)) / dpr};
    }
    return cell;
  }
  function serialCapacity(ctx: View, dimensions?: Geometry | null) {
    var viewport = host.classList.contains('terminal-fixed-zoom') ? host
      : ctx.term.element && ctx.term.element.querySelector<HTMLElement>('.xterm-viewport');
    var cell = cellDimensions(ctx);
    if (viewport && cell && cell.width && cell.height) return {
      cols: Math.floor((viewport.clientWidth - 17) / cell.width),
      rows: Math.floor((viewport.clientHeight - 2) / cell.height)
    };
    return {cols: dimensions?.cols ?? ctx.term.cols, rows: visibleTerminalRows(ctx, dimensions)};
  }
  function viewSizeKey(ctx: View) {
    let measured: HTMLElement | null | undefined = host;
    const font = ctx.term.options;
    if (!measured.clientWidth || !measured.clientHeight) {
      measured = ctx.term.element && ctx.term.element.querySelector<HTMLElement>('.xterm-viewport');
    }
    if (!measured || !measured.clientWidth || !measured.clientHeight) return '';
    return [measured.clientWidth, measured.clientHeight, font.fontFamily, font.lineHeight, font.letterSpacing,
      preferredFontSize, autoFontSize, window.devicePixelRatio || 1].join(':');
  }
  function preferredGrid(ctx: View) {
    var viewSize = viewSizeKey(ctx);
    if (viewSize && viewSize === ctx.preferredGridKey) return ctx.preferredGrid;
    var proposed = ctx.fit.proposeDimensions();
    if (!proposed) return null;
    var capacity = serialCapacity(ctx, proposed);
    const cell = cellDimensions(ctx);
    // Measure the available host, independent of xterm's current shared grid.
    if (host.clientHeight && cell && cell.height) capacity.rows = (host.clientHeight - 2) / cell.height;
    var ratio = ctx.term.options.fontSize / preferredFontSize;
    // A shared grid can change the renderer font and scrollbar measurements.
    // Keep the requested grid stable until the browser container changes.
    var grid = {cols: Math.max(20, Math.min(500, Math.floor(capacity.cols * ratio))),
      rows: Math.max(2, Math.min(200, Math.floor(capacity.rows * ratio)))};
    // A collapsed pane can temporarily measure just one or two rows.
    // Never publish that measurement to the board or cache it across layout.
    if (ctx.sid === 'serial' && grid.rows < 5) return null;
    ctx.preferredGridKey = viewSize;
    ctx.preferredGrid = grid;
    return grid;
  }
  function fitTerminal(ctx: View) {
    if (!terminalVisible(ctx)) return;
    // UART has no PTY window-size negotiation. Linux serial consoles,
    // readline, EDK2 and GRUB normally lay out against 80 columns; fitting
    // xterm to a wide browser makes wrapped input and cursor-left disagree
    // about the visual row. Use 80 columns until explicit shell size sync.
    var fixedGrid = ctx.screenManaged || ctx.sid === 'serial' && ctx.serialMode !== 'text';
    // A phone can only show part of a shared 80x50 screen at a readable
    // size. Pan that screen locally without asking the board to reflow it.
    const panGrid = !autoFontSize || compactTerminal?.matches;
    if ((!panGrid || !fixedGrid) && host.classList.contains('terminal-fixed-zoom')) {
      host.classList.remove('terminal-fixed-zoom');
      if (ctx.term.element) {
        ctx.term.element.style.minWidth = '';
        ctx.term.element.style.minHeight = '';
      }
    }
    if (fixedGrid) {
      var required = ctx.screenGeometry && ctx.screenManaged ? ctx.screenGeometry.rows : ctx.serialRows || 24;
      var cap = !ctx.linuxConsole && required >= 40 && document.body.classList.contains('terminal-max')
        ? Math.min(preferredFontSize, 10) : preferredFontSize;
      var requiredCols = ctx.screenGeometry && ctx.screenManaged ? ctx.screenGeometry.cols : ctx.serialCols || 80;
      if (panGrid) {
        if (ctx.term.options.fontSize !== preferredFontSize) ctx.term.options.fontSize = preferredFontSize;
        if (ctx.term.cols !== requiredCols || ctx.term.rows !== required) ctx.term.resize(requiredCols, required);
        // Observers and firmware retain the shared grid. Let the browser pan
        // across it at the requested font size when it exceeds the viewport.
        var cell = cellDimensions(ctx), element = ctx.term.element;
        if (cell && cell.width && cell.height && element) {
          element.style.minWidth = Math.ceil(requiredCols * cell.width + 17) + 'px';
          element.style.minHeight = Math.ceil(required * cell.height) + (compactTerminal?.matches ? cursorGutter : 0) + 'px';
          host.classList.toggle('terminal-fixed-zoom', true);
        }
        ctx.fixedFitSignature = '';
        return;
      }
      var viewSize = viewSizeKey(ctx);
      var signature = viewSize ? [viewSize, requiredCols, required, cap].join(':') : '';
      if (signature && signature === ctx.fixedFitSignature) {
        if (ctx.term.cols !== requiredCols || ctx.term.rows !== required) ctx.term.resize(requiredCols, required);
        return;
      }
      if (ctx.term.options.fontSize !== cap) ctx.term.options.fontSize = cap;
      var dimensions = ctx.fit.proposeDimensions ? ctx.fit.proposeDimensions() : null;
      var capacity = serialCapacity(ctx, dimensions);
      var visibleRows = capacity.rows;
      // Shared UART has one logical grid. Fit the same grid in a smaller
      // viewer by changing only pixels, never terminal rows/columns.
      var fontSize = cap;
      while (dimensions && dimensions.rows && dimensions.cols
          && (visibleRows < required || capacity.cols < requiredCols) && fontSize > 1) {
        var scale = Math.min(visibleRows / required, capacity.cols / requiredCols);
        fontSize = Math.max(1, Math.min(fontSize - .5, Math.floor(fontSize * scale * 2) / 2));
        ctx.term.options.fontSize = fontSize;
        dimensions = ctx.fit.proposeDimensions();
        if (!dimensions) break;
        capacity = serialCapacity(ctx, dimensions);
        visibleRows = capacity.rows;
      }
      var rows = required;
      var cols = requiredCols;
      if (ctx.term.cols !== cols || ctx.term.rows !== rows) ctx.term.resize(cols, rows);
      ctx.fixedFitSignature = signature;
      return;
    }
    ctx.fixedFitSignature = '';
    if (ctx.term.options.fontSize !== preferredFontSize)
      ctx.term.options.fontSize = preferredFontSize;
    // FitAddon calculates width from the host and subtracts a scrollbar even
    // when Chromium uses overlay scrollbars. Measure the actual viewport so
    // the PTY column count matches the pixels xterm can paint.
    var viewport = ctx.term.element && ctx.term.element.querySelector
      ? ctx.term.element.querySelector<HTMLElement>('.xterm-viewport') : null;
    var renderDimensions = ctx.term._core && ctx.term._core._renderService
      && ctx.term._core._renderService.dimensions;
    const cellWidth = renderDimensions?.css?.cell?.width;
    if (!viewport || !viewport.clientWidth || !cellWidth) {
      var fallback = ctx.fit.proposeDimensions();
      if (ctx.sid === 'serial' && fallback) ctx.term.resize(fallback.cols, fallback.rows);
      else ctx.fit.fit();
      return;
    }
    var proposed = ctx.fit.proposeDimensions();
    var cols = Math.max(2, Math.floor((viewport.clientWidth - (ctx.sid === 'serial' ? 17 : 1)) / cellWidth));
    var rows = Math.max(1, visibleTerminalRows(ctx, proposed));
    if (ctx.term.cols !== cols || ctx.term.rows !== rows) ctx.term.resize(cols, rows);
  }
  function syncTerminalLayers(ctx: View) {
    if (!ctx || !ctx.term || !ctx.term.element || !ctx.term.element.querySelector) return;
    var viewport = ctx.term.element.querySelector<HTMLElement>('.xterm-viewport');
    var screen = ctx.term.element?.querySelector<HTMLElement>('.xterm-screen');
    if (!viewport || !screen || !viewport.clientWidth) return;
    if (ctx.sid !== 'serial') {
      // Columns already fit the measured viewport; clip only xterm's spare
      // pixels beyond that width, never a rendered character cell.
      screen.style.width = viewport.clientWidth + 'px';
      screen.style.maxWidth = viewport.clientWidth + 'px';
      screen.style.overflow = 'hidden';
      return;
    }
    // The 80-column serial canvas can be wider than a narrow viewport. Leave
    // an explicit hit area for the scrollbar, including overlay scrollbars.
    var screenWidth = Math.max(0, viewport.clientWidth - 16) + 'px';
    screen.style.width = screenWidth;
    screen.style.maxWidth = screenWidth;
    screen.style.overflow = 'hidden';
  }

  return {
    fontSizes, rememberLayout, setFontSize, preferredGrid, fitTerminal, syncTerminalLayers,
    get initialFontSize() { return preferredFontSize; },
    get fontSize() { return autoFontSize ? 'auto' : preferredFontSize; },
  };
}
