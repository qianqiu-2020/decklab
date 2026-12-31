// Same breakpoint as the compact workspace in app.css, including phones held sideways.
export const compactTerminal = window.matchMedia?.('(max-width: 760px), (max-width: 1000px) and (max-height: 600px)');

// Leave the last row clear of transient horizontal scrollbars on a phone.
export const cursorGutter = 8;

// Some embedded browsers leave the layout viewport unchanged while showing
// the on-screen keyboard. Respect pinch zoom and the browser's native layout
// when it already shrinks the page for us.
export function bindCompactViewport() {
  const viewport = window.visualViewport;
  if (!viewport) return;
  const syncHeight = () => {
    const covered = compactTerminal?.matches && viewport.scale === 1 && viewport.height < window.innerHeight - 80;
    if (covered) document.body.style.setProperty('--keyboard-height-available', viewport.height + 'px');
    else document.body.style.removeProperty('--keyboard-height-available');
    document.body.classList.toggle('keyboard-overlay', !!covered);
  };
  viewport.addEventListener('resize', syncHeight);
  compactTerminal?.addEventListener?.('change', syncHeight);
  syncHeight();
}
