export interface Account {
  source?: string; saved_account?: Account;
  username?: string; password_saved: boolean; allow_mcp: boolean; revision?: string; can_edit?: boolean; can_start_login?: boolean;
}
interface Target {key: string; serial: string; connection_id: string}
interface Scope {target: Target; current(): boolean}
interface Options {
  request(path: string, body?: object): Promise<Account>;
  selectedScope(): Scope | undefined;
  testUser(): string | undefined;
  changed(): void;
}
type Submit = import('preact').TargetedSubmitEvent<HTMLFormElement>;

export function matchesTestUser(account: Account, name?: string) {
  return name ? account.source === 'titanx' && account.username === name && account.can_start_login === true &&
    !!account.revision && account.password_saved === true : account.source !== 'titanx';
}

export function testUserNotice(name: string) {
  return ['通过 USB 自动登录 ', window.preact.h('strong', null, name),
    '。仅在 Debian GNOME 首次设置中创建管理员。已手动安装的系统会停止。'];
}

export function create({request, selectedScope, testUser, changed}: Options) {
  const {h, createRef} = window.preact;
  const password = createRef<HTMLInputElement>();
  let account: Account | undefined;
  let username = '', allowMcp = false, open = true, status = '';
  let pending = false;

  function clearPassword() {
    if (password.current) password.current.value = '';
  }

  const fixed = () => account?.source === 'titanx';
  const manual = () => fixed() ? account?.saved_account : account;

  function setAccount(next?: Account) {
    account = next;
    username = manual()?.username || '';
    allowMcp = manual()?.allow_mcp || false;
    open = !next?.password_saved;
    status = '';
    clearPassword();
  }

  async function update(change?: {action: 'save'; username: string; password: string; allow_mcp: boolean}
      | {action: 'remove'; expected_username: string}) {
    const binding = selectedScope();
    if (!binding || pending) return;
    clearPassword();
    pending = true;
    status = '';
    changed();
    const path = '/api/visual-login-account';
    try {
      const next = change ? await request(path, {...binding.target, ...change, expected_revision:manual()?.revision ?? ''})
        : await request(path + '?' + new URLSearchParams({...binding.target}));
      if (!binding.current()) return;
      if (!change && !matchesTestUser(next, testUser())) {
        setAccount();
        status = '测试账号已变化，请刷新目录后重试。';
      } else {
        setAccount(change && fixed() ? {...account!, saved_account:next} : next);
      }
    } catch (error) {
      if (binding.current()) {
        open = true;
        status = error instanceof Error ? error.message : String(error);
      }
    } finally {
      if (binding.current()) {
        pending = false;
        changed();
      }
    }
  }

  function Form({visible, locked, readOnly}: {visible: boolean; locked: boolean; readOnly?: boolean}) {
    if (testUser() && !fixed()) return visible ? h('p', {role:'status'}, status || '正在核对本板测试用户…') : null;
    const saved = Boolean(manual()?.password_saved);
    const disabled = locked || pending;
    const info = fixed() && visible && account?.username && h('p', {class:'log-note'}, testUserNotice(account.username));
    if (readOnly || account?.can_edit === false) {
      if (info) return info;
      if (!visible) return null;
      const label = status || (pending ? '正在核对登录用例权限…' : account?.allow_mcp && saved
        ? '已允许使用板卡的专用账号运行登录用例'
        : '请让工位管理员允许使用专用账号运行登录用例');
      return h('p', {role:'status'}, label);
    }
    function save(event: Submit) {
      event.preventDefault();
      if (disabled || !visible) return;
      const fields = new FormData(event.currentTarget);
      void update({action:'save', username:String(fields.get('username') ?? '').trim(),
        password:String(fields.get('password') ?? ''), allow_mcp:fields.has('allow_mcp')});
    }
    if (fixed() && !saved) return visible ? h('div',null,info,status && h('p',{role:'status'},status)) : null;
    const settings = h('details', {id:'board-tests-visual-login', hidden:!visible, open,
      onToggle:(event: import('preact').TargetedEvent<HTMLDetailsElement>) => { open = event.currentTarget.open; }},
      h('summary', {id:'board-tests-visual-login-summary'}, fixed() ? '管理旧版专用账号' : saved ? '专用登录账号已保存' : '配置专用登录账号'),
      h('p', null, fixed() ? '此账号仅供旧的指定账号调用使用，不参与自动建号或默认登录。' : 'GNOME 登录页须只列出这个测试账号。运行前退出板上已有的图形用户会话。'),
      h('form', {id:'board-tests-visual-login-form', class:'board-tests-form', onSubmit:save},
        h('label', {class:'ft-field'}, '测试用户名', h('input', {id:'board-tests-visual-login-user', name:'username',
          value:username, autoComplete:'off', maxLength:32, required:true, disabled,
          onInput:event => { username = event.currentTarget.value; }})),
        h('label', {class:'ft-field'}, '板端口令', h('input', {id:'board-tests-visual-login-password', name:'password',
          ref:password, type:'password', autoComplete:'new-password', maxLength:256,
          placeholder:saved ? '已保存，留空沿用' : '', required:!saved, disabled})),
        h('label', {class:'ft-check'}, h('input', {id:'board-tests-visual-login-mcp', 'aria-describedby':'board-tests-visual-login-access', name:'allow_mcp', type:'checkbox',
          checked:allowMcp, disabled, onChange:event => { allowMcp = event.currentTarget.checked; }}),
          '允许设备助手、单板维护者和已授权的 MCP 客户端运行此板的登录用例'),
        h('small', {id:'board-tests-visual-login-access'}, '只影响所保存账号的登录。仅运行向导检查不会建号。'),
        h('div', {class:'visual-login-actions'},
          h('button', {type:'submit', id:'board-tests-visual-login-save', disabled}, '保存账号'),
          h('button', {type:'button', id:'board-tests-visual-login-remove', hidden:!saved, disabled,
            onClick:() => {
              const current = manual();
              if (visible && !disabled && current?.password_saved && current.username) {
                void update({action:'remove', expected_username:current.username});
              }
            }},
            '移除账号'))),
      h('p', {id:'board-tests-visual-login-status', role:'status'}, status));
    return info ? h('div',null,info,settings) : settings;
  }

  return {Form, clearPassword, revision:() => account?.revision, load:() => update(), ready:() => !!account?.password_saved && !pending && !status
      && (account.can_edit !== false || account.allow_mcp),
    reset() { pending = false; setAccount(); }};
}
