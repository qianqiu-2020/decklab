// Use the same task identity in flash history and the support log chooser.
export const runningStates: Record<string, string> = {
  queued:'排队中', running:'运行中', completed:'已完成', failed:'失败', cancelled:'已取消', interrupted:'已中断',
};
const historyStates: Record<string, string> = {...runningStates, queued:'等待执行', running:'执行中'};
const historyKinds: Record<string, string> = {'ram-boot':'内存启动', 'flash-inspect':'刷机预检', 'flash-preview':'预览写入范围', flash:'刷机'};

export function finiteTime(seconds: number | undefined) {
  return seconds && Number.isFinite(Number(seconds)) ? new Date(Number(seconds) * 1000).toLocaleString() : '';
}

export function boardSerials(task: FlashTaskReceipt) {
  return (task.board_targets || []).map(value => typeof value === 'string' ? value : value.serial).filter(Boolean).join(', ');
}

export function historyTitle(record: FlashTaskReceipt, translate: (s:string) => string, awaitingLayout = false) {
  const operation = record.flash?.operation;
  return [finiteTime(record.created), translate(operation === 'fastboot-sequence' ? '自定义 Fastboot'
    : operation === 'eeprom-read' ? '读取板载身份' : historyKinds[record.kind] || ''),
    translate(awaitingLayout ? '等待确认分区表' : historyStates[record.state] || record.state),
    boardSerials(record)].filter(Boolean).join(' · ');
}
