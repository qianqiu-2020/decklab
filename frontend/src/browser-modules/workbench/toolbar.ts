/* Workbench launchers share the existing page toolbar and native share popover. */
const {h, Fragment, render} = window.preact;
const {byId} = window.DeckLabUI;

interface Actions {
  openImages(): void;
  stationCases(): boolean;
  openCases(): void;
  openShortcuts(): void;
  openSettings(): Promise<void> | void;
}

function icon(name: string) {
  return h('svg', {class:'icon', 'aria-hidden':'true'}, h('use', {href:'/static/icons.svg#i-' + name}));
}

function Launchers({actions, settingsOpening, settings}: {
  actions: Actions; settingsOpening: boolean; settings(): void;
}) {
  return h(Fragment, null,
    h('button', {id:'b-image-store', type:'button', 'aria-haspopup':'dialog', onClick:actions.openImages},
      icon('building-store'), '镜像商店'),
    actions.stationCases() && h('button', {id:'b-station-cases', type:'button', 'aria-haspopup':'dialog',
      onClick:actions.openCases}, icon('test-pipe'), '用例库'),
    h('button', {type:'button', class:'menu-trigger', popovertarget:'platform-menu',
      'aria-controls':'platform-menu', 'aria-expanded':'false'}, icon('share'), '协作与授权'),
    h('button', {id:'b-shortcuts', type:'button', 'aria-haspopup':'dialog', 'aria-controls':'device-shortcuts',
      onClick:actions.openShortcuts}, icon('keyboard'), '快捷键'),
    h('button', {id:'b-settings', type:'button', 'aria-haspopup':'dialog',
      'aria-disabled':String(settingsOpening), onClick:settings},
      icon('settings'), '系统配置'));
}

function Language({locale}: {locale: DeckLabLocale}) {
  const label = 'Language / 语言';
  return h('select', {id:'language-select', 'aria-label':label, title:label, 'data-language-select':'',
    'data-i18n-ignore':'', value:locale,
    onChange:(event: import('preact').TargetedEvent<HTMLSelectElement>) =>
      window.DeckLabI18n.setLocale(event.currentTarget.value)},
    h('option', {value:'zh-CN'}, '中文'), h('option', {value:'en'}, 'English'));
}

export function mountWorkbenchToolbar(actions: Actions) {
  const launchers = byId('workbench-actions'), language = byId('workbench-language');
  let settingsOpening = false;
  const paintActions = () => {
    render(h(Launchers, {actions, settingsOpening, settings:openSettings}), launchers);
  };
  async function openSettings() {
    if (settingsOpening) return;
    settingsOpening = true;
    paintActions();
    try { await actions.openSettings(); }
    finally {
      settingsOpening = false;
      paintActions();
    }
  }
  const paintLanguage = () => {
    if (window.DeckLabI18n) render(h(Language, {locale:window.DeckLabI18n.locale}), language);
  };
  window.addEventListener('decklab-language-change', paintLanguage);
  paintActions();
  paintLanguage();
  return paintActions;
}
