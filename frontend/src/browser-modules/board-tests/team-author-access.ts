import type {Grant} from '../sharing/model';

const {h, Fragment} = window.preact;

type Request = <T>(path:string, body?:object) => Promise<T>;
type Issued = {grant:Grant; token:string};

// The credential belongs in the local MCP client configuration, never in
// the prompt, the DOM, browser storage or an execution receipt.
function download({token,grant}:Issued) {
  if (!token || grant?.scope !== 'team-cases' || grant.role !== 'author' ||
      !/^[a-f0-9]{16}$/.test(grant.id) || !grant.expires || grant.expires - grant.created !== 3600)
    throw new Error('请在授权列表核对本次授权。');
  const config = {mcpServers:{decklab_cases:{type:'http',url:location.origin + '/mcp',
    headers:{Authorization:'Bearer ' + token}}}};
  const file = new Blob([JSON.stringify(config,null,2) + '\n'], {type:'application/json'});
  const url = URL.createObjectURL(file);
  try {
    const link = document.createElement('a');
    link.href = url;
    link.download = 'decklab-cases-' + grant.id + '.json';
    link.click();
  } finally {
    setTimeout(() => URL.revokeObjectURL(url), 30000);
  }
}

export function caseAuthorAccess(request:Request, allowed:()=>boolean, paint:()=>void) {
  let expanded = false, busy = false, status = '', current:Grant | undefined;
  async function change() {
    if (busy || !allowed() || location.protocol !== 'https:') return;
    const existing = current;
    status = '';
    busy = true;
    paint();
    try {
      if (existing) {
        const result = await request<{ok:boolean;id:string}>('/api/agent-revoke',{id:existing.id});
        if (!result.ok || result.id !== existing.id) throw new Error();
        current = undefined;
        status = '已撤销授权，请删除下载的配置文件。';
      } else {
        const issued = await request<Issued>('/api/agent-share',
          {scope:'team-cases',role:'author',name:'TitanX · AI 编写用例'});
        if (issued.grant?.scope === 'team-cases' && issued.grant.id) current = issued.grant;
        if (!allowed()) {
          if (current) {
            const result = await request<{ok:boolean;id:string}>('/api/agent-revoke',{id:current.id});
            if (result.ok && result.id === current.id) current = undefined;
          }
          status = '请在授权列表核对本次授权。';
          return;
        }
        download(issued);
        status = '已请求下载。用 Claude Code 加载配置，用完请撤销并删除文件。';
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
          h('p',null,'配置文件含临时密钥，仅供可信的本地客户端使用。不要粘贴到聊天中。'),
          h('button',{type:'button',class:current ? '' : 'pri',disabled:busy,id:'team-ai-grant',onClick:change},
            busy ? '处理中…' : current ? '撤销此次授权' : '授权 1 小时并下载配置'),
          current?.expires && h('small',null,'到期时间 ',new Date(current.expires*1000).toLocaleString()),
          status && h('p',{role:'status'},status)) :
          h('p',{role:'status'},'请用主用户登录工位 HTTPS 页面后授权编写用例。')));
  };
}
