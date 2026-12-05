// Controller-side directory browsing and submission of the selected image.
namespace deckLabImageSources {
  interface Entry {name: string; path: string; size?: number}
  export interface Directory {
    directory: string;
    parent: string;
    directories?: Entry[];
    archives?: Entry[];
    files?: {name: string; size: number}[];
  }
  interface BrowserProps {
    result: Directory;
    busy: boolean;
    canChooseDirectory: boolean;
    showArchives: boolean;
    formatBytes(bytes: number): string;
    browse(path: string): void;
    choose(path: string): void;
  }

  export function DirectoryBrowser({result, busy, canChooseDirectory, showArchives, formatBytes, browse, choose}: BrowserProps) {
    const {h, Fragment} = window.preact;
    const atRoot = result.parent === result.directory;
    const directories = result.directories || [], archives = showArchives ? result.archives || [] : [];
    const files = result.files || [];
    function row(item: Entry, folder: boolean) {
      return h('div', {class:'iw-source-row', key:item.path},
        h('button', {type:'button', class:'iw-directory-row ' + (folder ? 'iw-directory-folder' : 'iw-directory-archive'),
          title:item.path, disabled:busy, onClick:() => { if (!busy) (folder ? browse : choose)(item.path); }},
          h('span', {'data-i18n-ignore':''}, item.name),
          h('small', null, folder ? '›' : item.size === undefined ? '' : formatBytes(item.size)),
          !folder && h('span', {class:'iw-source-action'}, '选择文件')),
        folder && canChooseDirectory && h('button', {type:'button', class:'iw-source-action',
          disabled:busy, onClick:() => { if (!busy) choose(item.path); }}, '选择目录'));
    }
    return h(Fragment, null,
      h('div', {class:'iw-directory-head'},
        h('button', {type:'button', disabled:busy || atRoot, 'data-at-root':String(atRoot),
          onClick:() => { if (!busy && !atRoot) browse(result.parent); }}, '↑ 上一级'),
        h('span', {title:result.directory, 'data-i18n-ignore':''}, result.directory),
        canChooseDirectory && h('button', {type:'button', class:'pri iw-use-directory',
          disabled:busy, onClick:() => { if (!busy) choose(result.directory); }}, '选择当前目录')),
      h('div', {class:'iw-directory-list'},
        directories.map(item => row(item, true)), archives.map(item => row(item, false)),
        files.map(item => h('div', {key:'file:' + item.name, class:'iw-directory-row iw-directory-file'},
          h('span', {title:item.name, 'data-i18n-ignore':''}, item.name),
          h('small', null, formatBytes(item.size)))),
        !directories.length && !archives.length && !files.length && h('p', {class:'iw-placeholder'}, '此目录为空。')));
  }

  interface Client {request<T>(endpoint: string, payload: object): Promise<T>}
  interface Submission {action: string; path: string; request_id: string}
  interface ImportResult {task?: {id: string; request_id?: string}}

  export function definitiveError(error: unknown) {
    if (!(error instanceof Error)) return false;
    if ('permanent' in error && error.permanent === true) return true;
    const status = 'status' in error ? error.status : undefined;
    return typeof status === 'number' && status >= 400 && status < 500 && status !== 408;
  }

  export async function submit<T extends ImportResult>(client: Client, endpoint: string, request: Submission) {
    try {
      return await client.request<T>(endpoint, request);
    } catch (error) {
      if (definitiveError(error)) throw error;
      // The lookup validates the path against the saved request without queueing another import.
      const original = await client.request<T>(endpoint, {...request, action:'import-status'}).catch(() => null);
      if (original?.task?.id && original.task.request_id === request.request_id) return original;
      throw error;
    }
  }
}
