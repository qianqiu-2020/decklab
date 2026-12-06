export function errorText(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}

export async function reply<T>(response: Response, error: string) {
  let result: unknown;
  try { result = await response.json(); }
  catch (_) { throw new Error(error); }
  if (!result || typeof result !== 'object' || Array.isArray(result)) throw new Error(error);
  const data = result as T & {error?: string};
  if (!response.ok) throw new Error(data.error || error);
  return data;
}

export async function copyShareText(text: string, current: ()=>boolean, source?: HTMLInputElement | HTMLTextAreaElement | null) {
  if (!current()) return;
  if (window.navigator.clipboard?.writeText) {
    try { await window.navigator.clipboard.writeText(text); return; }
    catch (_) { /* HTTP and denied browser permissions use native selection. */ }
  }
  // A rejected Clipboard API call may outlive its original grant or dialog.
  if (!current()) return;
  const target = source || window.document.createElement('textarea');
  if (!source) {
    target.value = text;
    Object.assign(target.style, {position:'fixed', left:'0', top:'0'});
    window.document.body.appendChild(target);
  }
  try {
    target.focus();
    target.select();
    if (!window.document.execCommand('copy')) throw new Error('clipboard unavailable');
  } finally {
    if (!source) { target.value = ''; target.remove(); }
  }
}
