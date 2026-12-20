import {createCommandReceipt} from '../tasks/command-receipt';
import {createTaskDrawer} from '../tasks/drawer';
import type {Task, TaskContext} from '../tasks/model';
import type {createWorkbenchFlashEntry} from './flashing';

type FlashEntry = ReturnType<typeof createWorkbenchFlashEntry>;
type FlashBoard = Parameters<FlashEntry['open']>[1];

interface TaskNavigationOptions {
  byId(id: string): HTMLElement;
  fetch: typeof window.fetch;
  age(seconds?: number): string;
  current(): TaskContext | null;
  managedPort?(key:string, connectionId:string):boolean;
  visible(): boolean;
  boardLabel(context: TaskContext): string;
  selectedFlashBoard(): {board: FlashBoard; current(): boolean} | null;
  openFlash: FlashEntry['open'];
  observeSession(sid: string, connection: string): Promise<void>;
  retryADB(task: Task): void;
  retrySSH(user?: string): void;
  openBoardTest(task: Task): void;
  openTransfer(context: TaskContext, task: Task): void;
  openDetails(context: TaskContext, id: string): void;
  openLogs(): void;
  notice: typeof window.DeckLabUI.showTerminalStatus;
  canRecover(): boolean;
}

export function mountWorkbenchTasks(options: TaskNavigationOptions) {
  const receipt = createCommandReceipt({
    byId:options.byId, fetch:options.fetch, getView:options.current,
    managedPort:options.managedPort,
    boardLabel:options.boardLabel, notice:options.notice, refresh:() => drawer.refresh(),
    openLogs:options.openLogs, canRecover:options.canRecover,
  });
  const drawer = createTaskDrawer({
    byId:options.byId, fetch:options.fetch, age:options.age, getView:options.current,
    visible:options.visible, openCommandReceipt:receipt.open,
    retryADB:options.retryADB, retrySSH:task => options.retrySSH(task.result?.ssh_user),
    openBoardTest:options.openBoardTest, openTransfer:options.openTransfer,
    openDetails:options.openDetails, openSession, openFlash,
  });

  function openSession(task: Task) {
    const current = options.current();
    const sid = task.result?.sid;
    if (!sid || !current?.connectionId || (task.targets?.some(target => target.connection_id)
        && !task.targets.some(target => target.connection_id === current.connectionId))) {
      options.notice('原终端当前不可用。');
      return;
    }
    void options.observeSession(sid, current.connectionId);
  }

  function openFlash(task: Task) {
    const target = task.flash_targets?.[0];
    if (target) {
      options.openFlash(() => true, {target_id:target.target_id,
        target_generation:target.generation || target.target_generation, label:'刷机任务 · ' + task.id}, task);
      return;
    }
    const selected = options.selectedFlashBoard();
    if (selected) options.openFlash(selected.current, selected.board, task);
  }

  return {...drawer, openCommandReceipt:receipt.open, openFlash};
}
