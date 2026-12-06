import type {FlashImageArtifact} from './image-inputs';

/* Confirmation and receipt for removing a cached image from the flash workspace. */
export interface FlashImageDeleteView {board: object | null; sequence: number; visible: boolean; locked: boolean; artifact?: FlashImageArtifact}
export type FlashImageDeleteArtifact = FlashImageArtifact;
export interface FlashImageDeleteReceipt {artifact?: {id: string; state: string}}
export interface FlashImageRemoval {
  current(): boolean;
  request(): Promise<FlashImageDeleteReceipt>;
  removed(): void;
  finish(): void;
}

export const deckLabFlashImageDelete = (function (browser: Window) {
  'use strict';
  const {h, Fragment, render} = browser.preact;
  const translate = (text: string) => browser.DeckLabI18n?.translate(text) ?? text;

  type Artifact = FlashImageArtifact;
  type View = FlashImageDeleteView;
  interface Options {
    byId(id: string): HTMLElement;
    format(bytes?: number): string;
    begin(artifact: Artifact): FlashImageRemoval | null;
    status(message: string): void;
  }

  function mountImageDelete({byId: $, format, begin, status}: Options) {
    const field = $('fl-delete-field'), tools = $('fl-image-tools');
    let trigger = $('fl-image-delete-trigger');
    if (!trigger) {
      const existing = $('fl-delete');
      trigger = document.createElement('span');
      trigger.id = 'fl-image-delete-trigger';
      trigger.style.display = 'contents';
      existing.parentNode?.insertBefore(trigger, existing);
      existing.remove();
    }
    // Already-installed Web shells can still contain the original confirmation.
    field.textContent = '';
    const inFlight = new Set<string>();
    let view: View = {board:null, sequence:0, visible:false, locked:true};
    let confirmation: View | null = null;
    const locked = () => view.locked || !view.artifact || inFlight.has(view.artifact.id);
    const unknown = '删除结果未确认，请重新检测镜像列表。';

    function paint() {
      tools.hidden = !view.visible;
      field.hidden = !confirmation;
      render(h('button', {id:'fl-delete', type:'button', 'aria-controls':'fl-delete-field',
        'aria-expanded':String(!!confirmation), hidden:!view.visible, disabled:locked(), onClick:ask},
      translate('删除镜像缓存')), trigger);
      const artifact = confirmation?.artifact;
      render(artifact ? h(Fragment, null,
        h('legend', null, translate('确认删除镜像')),
        h('p', {id:'fl-delete-name', 'data-i18n-ignore':'', style:{overflowWrap:'anywhere'}},
          artifact.name + ' · ' + format(artifact.size) + ' · SHA-256 ' + artifact.sha256),
        h('p', null, translate('仅删除服务端保存的这份镜像，不影响开发板内容；任务占用中的镜像不能删除。')),
        h('button', {id:'fl-delete-confirm', type:'button', onClick:confirm}, translate('确认删除')),
        h('button', {id:'fl-delete-cancel', type:'button', onClick:() => { dismiss(); $('fl-delete').focus(); }},
          translate('保留镜像'))) : null, field);
    }

    function ask() {
      if (locked() || !view.visible || confirmation) return;
      confirmation = view;
      paint();
      field.scrollIntoView?.({block:'nearest'});
      $('fl-delete-cancel').focus();
    }

    function dismiss() {
      if (!confirmation) return;
      confirmation = null;
      paint();
    }

    function show(next: View) {
      view = next;
      if (confirmation && (locked() || !next.visible || confirmation.board !== next.board ||
          confirmation.sequence !== next.sequence || confirmation.artifact?.id !== next.artifact?.id)) confirmation = null;
      paint();
      return locked();
    }

    async function confirm() {
      const artifact = confirmation?.artifact;
      if (!artifact || locked()) return;
      confirmation = null;
      inFlight.add(artifact.id);
      const removal = begin(artifact);
      if (!removal) {
        inFlight.delete(artifact.id);
        paint();
        return;
      }
      status('正在删除镜像…');
      try {
        const {artifact: receipt} = await removal.request();
        const current = removal.current();
        if (receipt?.id !== artifact.id || receipt.state !== 'deleted') {
          if (current) status(unknown);
          return;
        }
        removal.removed();
        if (current) status('镜像已删除：' + artifact.name);
      } catch (error) {
        if (!removal.current()) return;
        if (!(error instanceof Error) || !('result' in error) || !error.result) status(unknown);
        else if (error.message === 'artifact is owned by an active task')
          status('镜像正在被任务使用，任务结束后才能删除。');
        else status(error.message);
      } finally {
        inFlight.delete(artifact.id);
        removal.finish();
        paint();
      }
    }

    paint();
    return {show, dismiss};
  }

  return {mountImageDelete};
})(window);
