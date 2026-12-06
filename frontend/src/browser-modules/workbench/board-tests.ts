import type {boardTestsUI} from '../board-tests';
import {loadScript} from './load-script';

export function createUseCaseLibraryEntry(browser: Window, options: Parameters<typeof boardTestsUI.create>[0],
    notify: (message: string) => () => void) {
  type Controller = ReturnType<typeof boardTestsUI.create>;
  const station = browser as Window & {DeckLabBoardTests?: typeof boardTestsUI};
  let controller: Controller | undefined;
  let loading: Promise<void> | undefined;
  let latestOpen = 0;

  async function open(task?: {id: string}) {
    const board = options.getView();
    if (!board) return;
    const attempt = ++latestOpen;
    const current = () => {
      const view = options.getView();
      return attempt === latestOpen && view?.key === board.key && view.serial === board.serial &&
        view.connectionId === board.connectionId;
    };
    if (!station.DeckLabBoardTests) {
      const clear = notify('正在加载用例库…');
      loading ??= loadScript(browser.document, '/static/board-tests.js', () => !!station.DeckLabBoardTests)
        .finally(() => { loading = undefined; });
      try {
        await loading;
      } catch {
        clear();
        if (current()) notify('无法加载用例库，请重试。');
        return;
      }
      clear();
    }
    if (current() && station.DeckLabBoardTests) {
      controller ??= station.DeckLabBoardTests.create(options);
      void controller.open(task);
    }
  }

  options.byId('b-board-tests').addEventListener('click', () => { void open(); });
  return {open};
}
