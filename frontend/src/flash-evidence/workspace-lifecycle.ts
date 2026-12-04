/* Open and resume a workspace without carrying a draft to a different connection. */
(function (browser: Window) {
  'use strict';

  type Flow = 'normal' | 'fast' | 'ram';
  interface Board {
    key?: string; serial?: string; connection_id?: string; target_id?: string; target_generation?: string;
    generation?: string; discoveryGeneration?: string; serialIdentity?: string | null;
  }
  interface Task {id: string; state: string; kind?: string; flash?: {operation?: string}}
  interface Artifact {id: string; name: string; firmware?: Artifact}
  interface View {
    board: Board | null; page: Board | null; flow: Flow; task: Task | null; sequence: number; workspace: object;
    busy: boolean; preparing: boolean; transferring: boolean; uncertain: boolean;
    hasPlan: boolean; hasPreview: boolean; hasPreparation: boolean;
    reviewingDownload: boolean; unresolvedDownload: boolean;
  }
  interface Options {
    byId(id: string): HTMLElement;
    pageHidden(): boolean;
    view(): View;
    setFlow(flow: Flow): void;
    retained(task: Task): boolean;
    streamPreparation(task: Task): boolean;
    begin(selected: Board, page: Board | null, preserveDownload: boolean, flow: Flow): number;
    recoverableDownload(): boolean;
    resumeDownload(): Promise<unknown>;
    loadTarget(selected: Board, sequence: number, task: Task | null, detect: boolean): Promise<unknown>;
    image(): Artifact | undefined;
    firmware(): Artifact | undefined;
    ramImage(artifact: Artifact): boolean;
    chooseImage(artifact: Artifact): void;
    openImageWorkspace?(artifact: Artifact | null | undefined, choose: (artifact: Artifact) => void, options: {archiveOnly: boolean}): void;
    translate(message: string): string;
  }

  const identity = (board: Board | null) => board?.target_id || board?.serial || board?.key;
  const generation = (board: Board | null) => board?.target_generation || board?.generation;
  const titles: Record<Flow, string> = {ram:'内存启动', fast:'URL 极速刷机', normal:'刷机工作区'};

  function sameEntry(view: View, requested: Board | null) {
    if (!requested) return !view.page;
    if (!view.board) return false;
    const requestedId = identity(requested), requestedGeneration = generation(requested), currentGeneration = generation(view.board);
    if (identity(view.board) !== requestedId
        && (requested.target_id || !view.board.serialIdentity || view.board.serialIdentity !== requestedId)) return false;
    if (requestedGeneration && currentGeneration && requestedGeneration !== currentGeneration) return false;
    const currentConnection = requested.target_id ? view.board.connection_id : view.page?.connection_id || view.board.connection_id;
    return !requested.connection_id || !currentConnection || requested.connection_id === currentConnection;
  }

  function createWorkspaceLifecycle(options: Options) {
    const {byId, translate} = options;
    const dialog = byId('flash-dialog') as HTMLDialogElement;
    let opening: object | null = null;

    function setFlow(flow: Flow) {
      options.setFlow(flow);
      dialog.dataset.flow = flow;
      byId('fl-title').textContent = translate(titles[flow]);
      byId('fl-image-title').textContent = translate(flow === 'ram' ? '启动镜像' : '待刷镜像');
    }

    async function open(requested: Board | null = null, task: Task | null = null, detect = false, requestedFlow?: Flow) {
      const token = {};
      opening = token;
      try {
        const view = options.view();
        if (view.transferring || view.preparing || !task && view.board && (!requestedFlow || requestedFlow === view.flow)
            && sameEntry(view, requested) && (view.task?.state !== 'completed' || options.retained(view.task))
            && (view.busy || view.task || view.hasPlan || view.uncertain || view.hasPreparation)) {
          dialog.show();
          return;
        }
        const flow = requestedFlow || (task?.kind === 'ram-boot' ? 'ram'
          : task && (task.flash?.operation === 'stream' || options.streamPreparation(task)) ? 'fast' : 'normal');
        // Task recovery can replace the attachment without changing the caller's device row.
        const selected = {...requested};
        if (selected.target_id) selected.discoveryGeneration = generation(selected);
        const page = selected.key && !selected.target_id ? {...selected} : null;
        const preserveDownload = !!page && !!view.page && identity(page) === identity(view.page)
          && page.connection_id === view.page.connection_id;
        const sequence = options.begin(selected, page, preserveDownload, flow);
        if (options.recoverableDownload()) {
          await options.resumeDownload();
          const current = options.view();
          if (options.recoverableDownload() || current.board !== selected || current.sequence !== sequence) return;
        }
        await options.loadTarget(selected, sequence, task, detect);
      } finally {
        if (opening === token) opening = null;
      }
    }

    function canWatchUSB() {
      const view = options.view();
      return dialog.open && !options.pageHidden() && dialog.dataset.stage === 'setup' && !opening
        && !view.busy && !view.preparing && !view.transferring && !view.uncertain
        && !view.reviewingDownload && !view.unresolvedDownload && !view.task && !view.hasPlan && !view.hasPreview;
    }

    function openImageWorkspace(empty: boolean) {
      const view = options.view(), firmware = options.firmware();
      const taskId = view.task?.id, openedGeneration = generation(view.board), target = view.board?.target_id;
      const source = empty ? null : options.image();
      let selectedImage = source?.id;
      options.openImageWorkspace?.(source, artifact => {
        const current = options.view();
        const sameWorkspace = dialog.open && current.workspace === view.workspace && current.page === view.page
          && current.flow === view.flow && current.task?.id === taskId;
        // A new import may finish after automatic discovery replaces its provisional board.
        const sameSelection = empty ? !!view.page || !target || target === current.board?.target_id
          : current.board === view.board && current.sequence === view.sequence && generation(current.board) === openedGeneration
            && options.image()?.id === selectedImage;
        if (!sameWorkspace || !sameSelection) throw new Error(translate('板卡已变化，请从已下载重新选择镜像。'));
        if (current.flow === 'ram' && !options.ramImage(artifact))
          throw new Error(translate('请选择一个原始系统镜像包（tar.gz、tgz、tar 或 zip）。'));
        if (firmware) artifact.firmware = firmware;
        options.chooseImage(artifact);
        selectedImage = options.image()?.id;
      }, {archiveOnly:view.flow === 'ram'});
    }

    return {open, setFlow, canWatchUSB, openImageWorkspace};
  }

  Object.assign((browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence, {createWorkspaceLifecycle});
})(window);
