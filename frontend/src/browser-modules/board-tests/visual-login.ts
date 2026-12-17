export interface Account {username?: string; password_saved: boolean; allow_mcp: boolean; revision?: string; can_edit?: boolean}
interface Target {key: string; serial: string; connection_id: string}
interface Scope {target: Target; current(): boolean}
interface Options {
  request(path: string, body?: object): Promise<Account>;
  selectedScope(): Scope | undefined;
  changed(): void;
}
type Submit = import('preact').TargetedSubmitEvent<HTMLFormElement>;

export function create({request, selectedScope, changed}: Options) {
  const {h, createRef} = window.preact;
  const password = createRef<HTMLInputElement>();
  let account: Account | undefined;
  let username = '', allowMcp = false, open = true, status = '';
  let pending = false;

  function clearPassword() {
    if (password.current) password.current.value = '';
  }

  function setAccount(next?: Account) {
    account = next;
    username = next?.username || '';
    allowMcp = next?.allow_mcp || false;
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
      const next = change ? await request(path, {...binding.target, ...change, expected_revision:account?.revision})
        : await request(path + '?' + new URLSearchParams({...binding.target}));
      if (binding.current()) setAccount(next);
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
    const saved = Boolean(account?.password_saved);
    const disabled = locked || pending;
    if (readOnly || account?.can_edit === false) {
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
    return h('details', {id:'board-tests-visual-login', hidden:!visible, open,
      onToggle:(event: import('preact').TargetedEvent<HTMLDetailsElement>) => { open = event.currentTarget.open; }},
      h('summary', {id:'board-tests-visual-login-summary'}, saved ? '专用登录账号已保存' : '配置专用登录账号'),
      h('p', null, 'GNOME 登录页须只列出这个测试账号。运行前退出板上已有的图形用户会话。'),
      h('form', {id:'board-tests-visual-login-form', class:'board-tests-form', onSubmit:save},
        h('label', {class:'ft-field'}, '测试用户名', h('input', {id:'board-tests-visual-login-user', name:'username',
          value:username, autoComplete:'off', maxLength:32, required:true, disabled,
          onInput:event => { username = event.currentTarget.value; }})),
        h('label', {class:'ft-field'}, '板端口令', h('input', {id:'board-tests-visual-login-password', name:'password',
          ref:password, type:'password', autoComplete:'new-password', maxLength:256,
          placeholder:saved ? '已保存，留空沿用' : '', required:!saved, disabled})),
        h('label', {class:'ft-check'}, h('input', {id:'board-tests-visual-login-mcp', name:'allow_mcp', type:'checkbox',
          checked:allowMcp, disabled, onChange:event => { allowMcp = event.currentTarget.checked; }}),
          '允许设备助手、单板维护者和已授权的 MCP 客户端运行此板的登录用例'),
        h('div', {class:'visual-login-actions'},
          h('button', {type:'submit', id:'board-tests-visual-login-save', disabled}, '保存账号'),
          h('button', {type:'button', id:'board-tests-visual-login-remove', hidden:!saved, disabled,
            onClick:() => {
              if (visible && !disabled && account?.password_saved && account.username) {
                void update({action:'remove', expected_username:account.username});
              }
            }},
            '移除账号'))),
      h('p', {id:'board-tests-visual-login-status', role:'status'}, status));
  }

  return {Form, clearPassword, revision:() => account?.revision, load:() => update(), ready:() => !!account?.password_saved && !pending && !status
      && (account.can_edit !== false || account.allow_mcp),
    reset() { pending = false; setAccount(); }};
}
