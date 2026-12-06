import type {BootLog} from './model';

export interface ArchiveFile {name: string; size: number; date?: string; alias?: string; kind?: string}
export interface SelectedBoot {id: string; date: string; reveal: boolean}
interface ArchiveDay {files: ArchiveFile[]; boots: BootLog[]}
export interface CatalogDay extends ArchiveDay {date: string; open: boolean; populated: boolean}
export interface CatalogSnapshot extends ArchiveDay {
  location: string;
  currentBoot?: string;
  currentSerialLog?: string;
}

export function archiveDate(file: ArchiveFile) {
  if (file.date) return file.date;
  const match = /(\d{4})(\d\d)(\d\d)\.log$/.exec(file.name);
  return match ? match[1] + '-' + match[2] + '-' + match[3] : '日期未知';
}

export function bootStartDate(boot: BootLog) {
  return (boot.started || '').slice(0, 10) || boot.dates?.[0] || '';
}

export function catalogDays(snapshot: CatalogSnapshot, filter: string,
                            expandedDates: ReadonlyMap<string, boolean>, selected?: SelectedBoot): CatalogDay[] {
  const entries = new Map<string, ArchiveDay>();

  function matches(fields: (string | undefined)[]) {
    return !filter || fields.join(' ').toLowerCase().includes(filter);
  }

  function archiveDay(date: string) {
    let day = entries.get(date);
    if (!day) {
      day = {files: [], boots: []};
      entries.set(date, day);
    }
    return day;
  }

  for (const file of snapshot.files) {
    const date = archiveDate(file);
    if (matches([file.alias, file.name, date])) archiveDay(date).files.push(file);
  }
  for (const boot of snapshot.boots) {
    const dates = boot.dates?.length ? boot.dates : [bootStartDate(boot) || '日期未知'];
    for (const date of new Set(dates)) {
      if ((selected?.id === boot.id && selected.date === date)
          || matches([boot.alias, boot.started, boot.marker, date])) archiveDay(date).boots.push(boot);
    }
  }
  return Array.from(entries.keys()).sort().reverse().map((date, index) => {
    const open = !!(selected?.reveal && selected.date === date) || !!filter || (expandedDates.get(date) ?? index === 0);
    return {date, open, populated:open, ...archiveDay(date)};
  });
}
