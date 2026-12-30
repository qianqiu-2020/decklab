type Scope = {actor?: string; key?: string; serial?: string; target_id?: string; target_generation?: string};

export function scope(selected: FlashBoard) {
  var value: Scope = {actor: 'web'};
  if (selected.target_id) {
    value.target_id = selected.target_id;
    value.target_generation = selected.target_generation || selected.generation;
    if (selected.serial) value.serial = selected.serial;
  } else { value.key = selected.key; value.serial = selected.serial; }
  return value;
}
export function query(selected: FlashBoard) {
  var value = scope(selected);
  delete value.actor;
  return Object.entries(value).map(function ([key, entry]) { return '&' + key + '=' + encodeURIComponent(String(entry)); }).join('');
}
export function taskQuery(selected: FlashBoard, limit: number) {
  return '/api/tasks?limit=' + limit + '&offset=0'
    + (selected.target_id ? '' : '&target_serial=' + encodeURIComponent(String(selected.serial))) + query(selected);
}
export function pairingHint(error: string) {
  switch (error) {
    case "USB board serial does not match the paired console's board serial":
      return 'USB 板号与串口记录不一致。请核对两根线是否接在同一块板上。若已换板，请在对应串口点「换板」，再重新检测 USB。';
    case 'USB pairing echo was received on multiple serial ports':
      return '多个串口收到了同一条 USB 配对信号。请检查目标板的串口接线，再重新检测 USB。';
    case 'USB probe could not confirm the selected board console link':
      return '未能确认 USB 与串口的配对。请核对接线和板号。若已换板，请在对应串口点「换板」，再重新检测 USB。';
    default:
      return '';
  }
}
