/* Workbench launchers share the existing page toolbar and native share popover. */
const deckLabWorkbenchActions = (function (browser: Window) {
  'use strict';
  const {h, Fragment, render} = browser.preact;
  const byId = (id: string) => document.getElementById(id);

  interface Actions {
    openImages(): void;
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
      h('button', {type:'button', class:'menu-trigger', popovertarget:'platform-menu',
        'aria-controls':'platform-menu', 'aria-expanded':'false'}, icon('share'), '全站分享'),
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
        browser.DeckLabI18n.setLocale(event.currentTarget.value)},
      h('option', {value:'zh-CN'}, '中文'), h('option', {value:'en'}, 'English'));
  }

  function slot(id: string, findLegacy: () => (HTMLElement | null)[]) {
    const current = byId(id);
    if (current) return current;
    const legacy = findLegacy(), anchor = legacy[0];
    const parent = anchor?.parentNode;
    if (!parent) return null;
    const node = document.createElement('span');
    node.id = id;
    node.style.display = 'contents';
    parent.insertBefore(node, anchor);
    for (const child of legacy) child?.remove();
    return node;
  }

  function mount(actions: Actions) {
    // Older installed pages still ship the original buttons. Leave the share
    // popover host in place because its permission-scoped actions own that DOM.
    const launchers = slot('workbench-actions', () => [byId('b-image-store'),
      document.querySelector<HTMLElement>('[popovertarget="platform-menu"]'), byId('b-shortcuts'), byId('b-settings')]);
    const language = slot('workbench-language', () => [byId('language-select')]);
    let settingsOpening = false;
    const paintActions = () => {
      if (launchers) render(h(Launchers, {actions, settingsOpening, settings:openSettings}), launchers);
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
      if (language && browser.DeckLabI18n) render(h(Language, {locale:browser.DeckLabI18n.locale}), language);
    };
    browser.addEventListener('decklab-language-change', paintLanguage);
    paintActions();
    paintLanguage();
  }

  const registered = {mount};
  Object.assign(browser, {DeckLabWorkbenchActions:registered});
  return registered;
})(window);
