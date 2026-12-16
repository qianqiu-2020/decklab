import type {boardTestsUI} from '../board-tests';

export function createUseCaseLibraryEntry(options: Parameters<typeof boardTestsUI.create>[0],
    notify: (message: string) => () => void) {
  type Controller = ReturnType<typeof boardTestsUI.create>;
  let controller: Controller | undefined;
  let loading: Promise<{boardTestsUI: typeof boardTestsUI}> | undefined;
  let loadFailures = 0;
  let latestOpen = 0;

  function load() {
    // Browsers cache a failed module import for the document's lifetime.
    const url = '/static/board-tests.js' + (loadFailures ? '?retry=' + loadFailures : '');
    loading ??= import(url).catch(error => {
      loadFailures++;
      loading = undefined;
      throw error;
    });
    return loading;
  }

  async function open(task?: {id: string}, station = false) {
    const board = options.getView();
    if (station && !options.getBoards?.()) return;
    if (!station && !board) {
      notify('请选择有板号且连接正常的已登记板卡。');
      return;
    }
    const attempt = ++latestOpen;
    const current = () => {
      if (station) return attempt === latestOpen && !!options.getBoards?.();
      const view = options.getView();
      return attempt === latestOpen && !!board && view?.key === board.key && view.serial === board.serial &&
        view.connectionId === board.connectionId;
    };
    if (!controller) {
      const clear = notify('正在加载用例库…');
      try {
        const module = await load();
        if (current()) controller ??= module.boardTestsUI.create(options);
      } catch {
        clear();
        if (current()) notify('无法加载用例库，请重试。');
        return;
      }
      clear();
    }
    if (!current()) return;
    if (station) controller?.openStation();
    else void controller?.open(task);
  }

  options.byId('b-board-tests').addEventListener('click', () => { void open(); });
  return {open, openStation:() => open(undefined,true), revokeStation:() => { latestOpen++; controller?.revokeStation(); }};
}
