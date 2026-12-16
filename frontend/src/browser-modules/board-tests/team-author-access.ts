import type {Grant} from '../sharing/model';

const {h, Fragment} = window.preact;

type Request = <T>(path:string, body?:object) => Promise<T>;
type Issued = {grant:Grant; token:string};
type Picker = (options:{suggestedName:string; startIn:'documents'; id:string}) => Promise<FileSystemFileHandle>;

function configuration({token,grant}:Issued) {
  if (!token || grant?.scope !== 'team-cases' || grant.role !== 'author' ||
      !/^[a-f0-9]{16}$/.test(grant.id) || !grant.expires || grant.expires - grant.created !== 3600)
    throw new Error('请在授权列表核对本次授权。');
  return JSON.stringify({mcpServers:{decklab_cases:{type:'http',url:location.origin + '/mcp',
    headers:{Authorization:'Bearer ' + token}}}},null,2) + '\n';
}

export function caseAuthorAccess(request:Request, allowed:()=>boolean, paint:()=>void) {
  const picker = (window as Window & {showSaveFilePicker?:Picker}).showSaveFilePicker;
  let expanded = false, busy = false, status = '', current:Grant | undefined;

  async function revoke(grant:Grant) {
    const result = await request<{ok:boolean;id:string}>('/api/agent-revoke',{id:grant.id});
    if (!result.ok || result.id !== grant.id) throw new Error();
    current = undefined;
  }

  // A browser's default Downloads folder can be shared. Select a new file
  // before issuing the grant. Never render the key or use a download fallback.
  async function issue() {
    let file:FileSystemFileHandle | undefined;
    if (picker) {
      try {
        file = await picker.call(window,{suggestedName:'decklab-cases.json',startIn:'documents',id:'decklab-cases'});
        if ((await file.getFile()).size) {
          status = '请选择新文件，未签发授权。';
          return;
        }
      } catch (error) {
        status = (error as Error)?.name === 'AbortError' ? '已取消，未签发授权。' : '无法选择文件，未签发授权。';
        return;
      }
    }
    if (!allowed() || !expanded) return;
    const issued = await request<Issued>('/api/agent-share',
      {scope:'team-cases',role:'author',name:'TitanX · AI 编写用例'});
    if (issued.grant?.scope === 'team-cases' && issued.grant.role === 'author' &&
        /^[a-f0-9]{16}$/.test(issued.grant.id)) current = issued.grant;
    try {
      const data = configuration(issued);
      if (!allowed() || !expanded) throw new Error();
      if (file) {
        const stream = await file.createWritable();
        try {
          if (!allowed() || !expanded) throw new Error();
          await stream.write(data);
          if (!allowed() || !expanded) throw new Error();
          await stream.close();
        } catch (error) {
          await stream.abort().catch(() => {});
          throw error;
        }
        status = '已保存配置。用 Claude Code 加载，用完请撤销授权并删除文件。';
      } else {
        await navigator.clipboard.writeText(data);
        status = '已复制配置。请保存到私有文件，清空剪贴板，用完后撤销授权。';
      }
      if (!allowed() || !expanded) throw new Error();
    } catch (error) {
      if (!current) throw error;
      await revoke(current);
      status = '配置交付未完成，已撤销授权。请删除残留文件或剪贴板内容。';
    }
  }

  async function change() {
    if (busy || !expanded || !allowed() || location.protocol !== 'https:') return;
    status = '';
    busy = true;
    paint();
    try {
      if (current) {
        await revoke(current);
        status = '已撤销授权，请删除配置文件。';
      } else {
        await issue();
      }
    } catch (_) {
      status = '操作未确认，请先到「AI 接入」的授权列表核对。';
    } finally {
      busy = false;
      if (allowed()) paint();
    }
  }

  return function CaseAuthorAccess() {
    const secure = location.protocol === 'https:';
    return h(Fragment,null,
      h('button',{type:'button',id:'team-ai-access','aria-expanded':expanded,
        onClick:() => { expanded = !expanded; paint(); }},'AI 编写'),
      expanded && h('section',{class:'team-ai-access','aria-label':'AI 编写用例'},
        h('strong',null,'授权 AI 编写团队用例'),
        h('p',null,'可查找和创建用例、读取脚本规范。定义可能立即生效。不能评审、提交脚本或操作设备。'),
        secure ? h(Fragment,null,
          h('p',null,picker ? '配置含临时密钥。请选择仅本人可读的目录，不要放在共享目录。' :
            '配置含临时密钥。请关闭剪贴板同步，仅粘贴到私有文件，切勿发到聊天中。'),
          h('button',{type:'button',class:current ? '' : 'pri',disabled:busy || (!current && !picker && !navigator.clipboard?.writeText),
            id:'team-ai-grant',onClick:change},busy ? '处理中…' : current ? '撤销此次授权' :
              picker ? '选择文件并授权 1 小时' : '授权 1 小时并复制配置'),
          current?.expires && h('small',null,'到期时间 ',new Date(current.expires*1000).toLocaleString()),
          status && h('p',{role:'status'},status)) :
          h('p',{role:'status'},'请用主用户登录工位 HTTPS 页面后授权编写用例。')));
  };
}
