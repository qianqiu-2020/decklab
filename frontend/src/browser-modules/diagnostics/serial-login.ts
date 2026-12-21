// A hint belongs to one submission, never to the USB location or browser.
export function loginSelector(label: string, value: string, change: (value: string) => void, id?: string) {
  const {h} = window.preact;
  return h('select', {class:'probe-login-system', id, value, 'aria-label':label,
    onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) => change(event.currentTarget.value)},
    h('option', {value:''}, '自动判断系统'),
    ...['Bianbu', 'Debian', 'Ubuntu', 'Buildroot'].map(os => h('option', {value:os.toLowerCase()}, os)));
}
