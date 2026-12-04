/* Keep the primary image, partition overrides and optional firmware bound to one draft. */
(function (browser: Window) {
  'use strict';

  type Mode = 'full' | 'partitions';
  interface Preparation extends FlashFirmwareJob {
    result?: {preparation?: {catalogue?: FlashFirmwareTable[]}};
  }
  interface Artifact extends FlashFirmwareArtifact {firmware?: Artifact | null; preparation_task?: Preparation}
  interface SavedImage {
    id?: string; mode?: Mode; firmware?: string; loader_source?: string;
    write_options?: {verify?: string; reset_after?: boolean};
  }
  interface Target {serial?: string; target_generation?: string; generation?: string}
  interface Partition {storage: string; partition: string}
  interface View {
    board: Target | null; sequence: number; flow: FlashWorkspaceFlow; task: FlashWorkspaceTaskView | null;
    selecting: boolean; reading: boolean; busy: boolean; transferring: boolean; submissionUnknown: boolean;
  }
  interface Options {
    view(): View;
    artifacts(): Artifact[];
    replaceArtifacts(items: Artifact[]): void;
    image: {artifactId: string; mode(): Mode; setMode(value: Mode): void; setArtifacts(items: Artifact[], id?: string): void};
    firmware: {choice: string; loader: string; table: string; accepts(name: string): boolean;
      sources(primary: string, files: Artifact[], catalogue: FlashFirmwareTable[], selected?: string): void};
    preparation: {get(id: string): Preparation | undefined; isCancelling(job: Preparation): boolean;
      active(task: FlashWorkspaceTaskView | null): boolean; prepare(item: Artifact, receipt?: Preparation | null, retry?: boolean): void};
    preparationView(view: {artifactId: string; job: Preparation; directory: boolean; cancelling: boolean} | null): void;
    catalogueView: {clear(): void; show(sources: {id: string; name?: string; job?: Preparation}[], mode: Mode, table: string, locked: boolean): void};
    inspectedCatalogue(): FlashFirmwareTable[] | undefined;
    showInspectedCatalogue(catalogue?: FlashFirmwareTable[]): void;
    isPackage(artifact?: Artifact): boolean;
    isNorOnly(artifact?: Artifact, tables?: FlashFirmwareTable[]): boolean;
    clearPackage(): void;
    clearInspection(): void;
    restoreTaskInspection(): void;
    clearDestination(): void;
    hasPartitionOverrides(): boolean;
    assignPartition(id: string, packaged: boolean, target?: Partition): void;
    canAutoRead(): boolean;
    read(): void;
    inspect(): void;
    normalFlow(): void;
    renderPartitions(): void;
    clearReplacement(): void;
    invalidatePlan(): void;
    busy(value: boolean): void;
    paint(): void;
    translate(message: string): string;
    status(message: string): void;
  }

  const storageKey = 'decklab-flash-image';
  const running = (task: View['task']) => task?.state === 'queued' || task?.state === 'running';
  const generation = (board: Target | null) => board?.target_generation || board?.generation;

  function createImageSelection(options: Options) {
    const {image, firmware, preparation, catalogueView} = options;
    const find = (id: string) => options.artifacts().find(item => item.id === id);
    const selectedPreparation = () => preparation.get(image.artifactId);
    const preparationSelected = (id: string) => id === image.artifactId || id === firmware.choice;
    const isNorOnly = (artifact?: Artifact) => options.isNorOnly(artifact, artifact && preparation.get(artifact.id)?.result?.preparation?.catalogue);
    let saved: SavedImage | null = null, firmwareCatalogue = '';
    try { saved = JSON.parse(browser.sessionStorage?.getItem(storageKey) || 'null'); } catch { /* Storage is optional. */ }

    function remember() {
      const id = image.artifactId;
      if (!find(id)) return;
      saved = {id, mode:image.mode(), firmware:firmware.choice, loader_source:firmware.loader};
      try { browser.sessionStorage?.setItem(storageKey, JSON.stringify(saved)); } catch { /* Keep the in-page draft. */ }
    }

    function renderFirmwareOptions(selected?: string) {
      const tables = selectedPreparation()?.result?.preparation?.catalogue || [];
      firmware.sources(image.artifactId, options.artifacts(), tables, selected);
    }

    function preparationLocked({busy, transferring, submissionUnknown, task}: View) {
      return busy || transferring || submissionUnknown || preparation.active(task);
    }

    function renderPreparation() {
      const current = selectedPreparation(), artifactId = image.artifactId;
      const view = options.view();
      // The executor can report a catalogue when the cached image has no preparation metadata.
      options.showInspectedCatalogue(view.selecting && !current?.result?.preparation?.catalogue?.length
        ? options.inspectedCatalogue() : undefined);
      const directory = /\.directory$/i.test(find(artifactId)?.name || '');
      options.preparationView(current ? {artifactId, job:current, directory, cancelling:preparation.isCancelling(current)} : null);
      if (!current) { catalogueView.clear(); return; }
      const catalogueKey = JSON.stringify([artifactId, current.id, current.state]);
      if (firmwareCatalogue !== catalogueKey) {
        firmwareCatalogue = catalogueKey;
        const remembered = saved?.id === artifactId ? saved.firmware : '';
        renderFirmwareOptions(firmware.choice || remembered || '');
        if (firmware.table) remember();
      }
      const mode = image.mode(), sources = [artifactId];
      if (mode === 'full' && !firmware.table && firmware.choice) sources.push(firmware.choice);
      catalogueView.show(sources.map(id => ({id, name:find(id)?.name, job:preparation.get(id)})), mode,
        firmware.table, preparationLocked(view));
    }

    function beginTableRevision() {
      const view = options.view();
      if (preparationLocked(view)) return;
      const primary = image.artifactId, companion = firmware.choice, mode = image.mode();
      options.busy(true);
      options.invalidatePlan();
      return {
        current: () => view.sequence === options.view().sequence && primary === image.artifactId && companion === firmware.choice
          && mode === image.mode(),
        finish: () => {
          if (view.sequence !== options.view().sequence) return;
          options.busy(false);
          options.paint();
        }
      };
    }

    function replaceArtifact(item: Artifact) {
      const next = options.artifacts().filter(existing => existing.id !== item.id).concat(item);
      options.replaceArtifacts(next);
      return next;
    }

    function useTableRevision(previousId: string, revised: Artifact, receipt?: Preparation) {
      const primary = image.artifactId, companion = firmware.choice;
      options.invalidatePlan();
      const artifacts = replaceArtifact(revised);
      if (previousId === primary) {
        options.clearPackage();
        image.setArtifacts(artifacts, revised.id);
      }
      renderFirmwareOptions(previousId === companion ? revised.id : companion);
      remember();
      options.renderPartitions();
      preparation.prepare(revised, receipt);
      options.paint();
      options.status('分区表已选择，请重新预览写入范围');
    }

    function selectPayloadMode(artifact?: Artifact) {
      if (/\.(itb|ext[234]|f2fs|squashfs|ubifs|dtb)$/i.test(artifact?.name || '') && !running(options.view().task))
        image.setMode('partitions');
    }

    function addSource(artifact: Artifact, target?: Partition) {
      const source = find(image.artifactId), replacingPartition = !!target || options.hasPartitionOverrides();
      const artifacts = replaceArtifact(artifact), packaged = options.isPackage(artifact);
      selectPayloadMode(artifact);
      // A partition override keeps the package supplying the other rows and loader materials.
      const anchor = replacingPartition && source && options.isPackage(source) && !packaged && image.mode() === 'partitions'
        ? source.id : artifact.id;
      if (source && anchor !== source.id) {
        options.clearPackage();
        if (options.view().selecting) options.restoreTaskInspection();
      }
      image.setArtifacts(artifacts, anchor);
      options.renderPartitions();
      options.assignPartition(artifact.id, packaged, target);
      const companion = artifact.firmware;
      if (companion) replaceArtifact(companion);
      renderFirmwareOptions(companion ? companion.id : source && source.id !== anchor ? '' : undefined);
      options.invalidatePlan();
      options.clearReplacement();
      remember();
      preparation.prepare(artifact, artifact.preparation_task);
      if (companion) preparation.prepare(companion, companion.preparation_task);
      if (!options.view().task && options.canAutoRead()) options.read();
    }

    function clearSource() {
      saved = null;
      try { browser.sessionStorage?.removeItem(storageKey); } catch { /* Storage is optional. */ }
      options.clearPackage();
      options.clearInspection();
      image.setArtifacts(options.artifacts());
      renderFirmwareOptions('');
      options.renderPartitions();
      options.invalidatePlan();
    }

    function setFirmware(companion?: Artifact) {
      const primary = find(image.artifactId);
      if (!primary || companion && (!firmware.accepts(companion.name) || companion.id === primary.id))
        throw new Error(options.translate('请选择与主镜像不同的固件包。'));
      if (companion) {
        replaceArtifact(companion);
        primary.firmware = companion;
      } else delete primary.firmware;
      renderFirmwareOptions(companion?.id || '');
      options.invalidatePlan();
      remember();
      if (companion) preparation.prepare(companion, companion.preparation_task);
      options.paint();
    }

    function selectFirmwareTable() {
      const primary = find(image.artifactId);
      if (primary) delete primary.firmware;
      remember();
      options.invalidatePlan();
      if (options.view().selecting) options.inspect();
    }

    function selectFirmwareOnly(artifact: Artifact) {
      if (options.view().flow === 'fast') options.normalFlow();
      image.setMode('full');
      options.clearDestination();
      renderFirmwareOptions('');
      addSource({...artifact, firmware:null});
      if (options.view().selecting) options.inspect();
      options.status('已选择固件包。请预览并确认 NOR 写入范围。');
    }

    function firmwarePickScope() {
      const {board, sequence} = options.view(), primary = image.artifactId, attachment = generation(board);
      return {primary, serial:board?.serial || '', current() {
        const state = options.view();
        return board === state.board && sequence === state.sequence && attachment === generation(state.board) && primary === image.artifactId
          && state.flow === 'normal' && image.mode() === 'full' && (!running(state.task) || state.selecting || state.reading);
      }};
    }

    function selectArtifact(id: string) {
      const artifact = find(id);
      if (artifact) addSource(artifact);
      else { options.renderPartitions(); options.invalidatePlan(); }
    }

    return {get saved() { return saved; }, restoreSaved(value: SavedImage) { saved = value; }, remember, renderFirmwareOptions,
      selectedPreparation, preparationSelected, renderPreparation, beginTableRevision, useTableRevision,
      isNorOnly, currentNorOnly: () => isNorOnly(find(image.artifactId)), addSource, clearSource, setFirmware, selectFirmwareTable,
      selectFirmwareOnly, firmwarePickScope, selectArtifact};
  }

  Object.assign((browser as Window & {DeckLabFlashEvidence: object}).DeckLabFlashEvidence, {createImageSelection});
})(window);
