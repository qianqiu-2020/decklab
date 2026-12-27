// Serial text archives retain the order of writes but not the cursor moves.
// Keep each source row intact for links, downloads and searching. Only reflow
// the recognizable parts of a menu, even if its title is on another page.
export function grubPreview(file: string, text: string) {
  if (!file.startsWith('serial-') || text.length > 8192) return;
  const row = /^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d  ) *(.*)$/.exec(text);
  if (!row) return;
  const [, stamp, body] = row;
  const border = /^\/(-{16,})\\\|{4,}\\\1\/ *(?=Use .*keys to select )/.exec(body);
  if (border) return {stamp, content:body.slice(border[0].length)};

  if (body.includes('*')) {
    let entries = body.split(/ {8,}/);
    // Some loaders draw adjacent entries using only cursor moves. Split a
    // compact menu only when the advanced entry repeats the same OS name.
    if (entries.length === 1 && body.indexOf('*') === body.lastIndexOf('*')) {
      const compact = /^(\*?([^*]{1,160}))(\*?Advanced options for \2)(\*?UEFI Firmware Settings)? *$/.exec(body);
      if (compact) entries = [compact[1], compact[3], compact[4] || ''].filter(Boolean);
    }
    if (entries.some(entry => entry.startsWith('*')) &&
        entries.slice(1).some(entry => /^\*?(?:Advanced options for |UEFI Firmware Settings)/.test(entry))) {
      return {stamp, content:entries.map(entry => entry.startsWith('*') ? entry : ' ' + entry).join('\n')};
    }
  }

  if (!body.startsWith('The highlighted entry')) return;
  const tick = /(The highlighted entry will be executed automatically in )(\d{1,4})s\. */y;
  const first = tick.exec(body);
  if (!first) return;
  let last = Number(first[2]), end = tick.lastIndex, match;
  while ((match = tick.exec(body))) {
    if (Number(match[2]) !== last - 1) return;
    last--;
    end = tick.lastIndex;
  }
  // A reset, error or other interleaved output must remain visible in full.
  const rest = body.slice(end);
  const single = Number(first[2]) === last;
  if (rest && !rest.startsWith('Booting ')) return;
  if (single && !rest) return;
  const timer = first[1] + first[2] + 's' + (single ? '' : ' → ' + last + 's') + '.';
  return {stamp, content:timer + (rest ? '\n' + rest : '')};
}
