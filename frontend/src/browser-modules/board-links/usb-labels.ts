export type Translate = (value: string) => string;

export function describeUsbPath(translate: Translate, path?: string, windows = false) {
  const parts = /^([1-9]\d*)-([1-9]\d*(?:\.[1-9]\d*)*)$/.exec(path || '');
  if (!parts) return '';
  const root = translate(windows ? 'USB 控制器' : 'USB 总线') + ' ' + parts[1];
  return [root, ...parts[2].split('.').map((port, depth) =>
    translate(depth ? '集线器端口' : '主机端口') + ' ' + port)].join(' › ');
}

export function usbRate(translate: Translate, speed: number | null | undefined, title?: string, override?: string) {
  const value = speed ?? 0;
  const [tier, label] = value >= 1000 ? ['super', '超高速'] : value >= 480 ? ['high', '高速'] :
    value >= 12 ? ['full', '全速'] : value > 0 ? ['low', '低速'] : ['unknown', '速率未知'];
  const rate = override || (value >= 1000 ? value / 1000 + ' Gb/s' : value > 0 ? value + ' Mb/s' : '');
  return {tier, text:[translate(label), rate].filter(Boolean).join(' '), title:title ? translate(title) : undefined};
}
