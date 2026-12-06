import type {ArchiveAnchor, ArchivePayload, ArchiveReply, ArchiveSnapshot, ArchiveSource, ArchiveView, Session} from './model';

const {showTerminalStatus} = window.DeckLabUI;

interface ArchiveTabOptions {
  isCurrent(view: ArchiveView): boolean;
  find(sid: string): Session | undefined;
  sessions(): Session[];
  open(sid: string, reopen?: boolean): void;
  preview(view: ArchiveView, url: string, anchor: ArchiveSource['anchor'], fallback: (reply: ArchiveReply) => void, query: string): void;
  write(view: ArchiveView, payload: ArchivePayload): void;
}

export function createArchiveTabs(options: ArchiveTabOptions) {
  const renderedLegacy = new WeakMap<ArchiveView, ArchiveSnapshot>();

  function sourceURL(view: ArchiveView, source: ArchiveSource) {
    return source.url || ('/api/log?key=' + encodeURIComponent(view.key)
      + '&serial=' + encodeURIComponent(view.serial || '') + '&file=' + encodeURIComponent(source.name));
  }

  function target(view: ArchiveView, source: ArchiveSource) {
    return JSON.stringify([sourceURL(view, source), source.anchor?.file, source.anchor?.off, source.query]);
  }

  function make(name: string, label?: string, url?: string, anchor?: ArchiveAnchor | null, query = '') {
    const sid = 'log:' + name;
    const existing = options.find(sid);
    if (existing?.archive) {
      if (url !== undefined) existing.archive.url = url;
      existing.archive.anchor = anchor;
      existing.archive.query = query;
      return existing;
    }
    const session: Session = {sid, kind:'log', label:label || name, archive:{name,url:url || '',anchor,query}};
    options.sessions().push(session);
    return session;
  }

  function showLegacy(view: ArchiveView, snapshot: ArchiveSnapshot, query: string) {
    if (renderedLegacy.get(view) === snapshot) return;
    renderedLegacy.set(view, snapshot);
    view.archiveSearchQuery = query;
    options.write(view, snapshot.payload);
    showTerminalStatus(snapshot.status);
  }

  function read(view: ArchiveView, session: Session) {
    const source = session.archive;
    if (!source || !options.isCurrent(view) || view.sid !== session.sid) return;
    const selectedTarget = target(view, source), query = source.query;
    if (source.snapshot?.target === selectedTarget) {
      showLegacy(view, source.snapshot, query);
      return;
    }
    options.preview(view, sourceURL(view, source), source.anchor, reply => {
      if (!options.isCurrent(view) || view.sid !== session.sid || target(view, source) !== selectedTarget) return;
      if (reply.error) throw new Error(reply.error);
      // The preview owns paged rows. Only older raw responses need a local terminal snapshot.
      source.snapshot = {
        target:selectedTarget, payload:{data_b64:reply.data_b64, data:reply.data},
        status:' 只读归档 · 字节 ' + reply.start_off + '–' + reply.off + ' / ' + reply.size
          + (reply.more ? '（内容未读完）' : '（完整文件）'),
      };
      showLegacy(view, source.snapshot, query);
    }, query);
  }

  function open(view: ArchiveView, name: string, label?: string, url?: string, anchor?: ArchiveAnchor | null, query = '') {
    if (!options.isCurrent(view)) return;
    const previous = options.find('log:' + name)?.archive;
    const previousTarget = previous && target(view, previous);
    const session = make(name, label, url, anchor, query);
    const changed = previousTarget !== target(view, session.archive!);
    if (view.sid !== session.sid) options.open(session.sid);
    // Replacing legacy text needs a fresh xterm so two archive slices never append to one another.
    else if (changed && renderedLegacy.has(view)) options.open(session.sid, true);
    else if (anchor || query || changed) read(view, session);
    else options.open(session.sid);
  }

  return {make, read, open};
}
