import {same, targets, type StationDevice, type Target} from './station-runs';
import {readTeamScript, type Script} from './team-author-model';

const {h, Fragment} = window.preact;
type Change<T extends HTMLElement> = import('preact').TargetedEvent<T>;
const validCode = /^[A-Za-z0-9_-]{1,100}$/;

async function hostDigest(script:string) {
  const bytes = new TextEncoder().encode(script);
  if (!bytes.length || bytes.length > 60 * 1024) throw new Error('请选择不超过 60 KiB 的非空 Shell 脚本。');
  try {
    return Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',bytes)),
      byte => byte.toString(16).padStart(2,'0')).join('');
  } catch (_) { throw new Error('无法核对脚本摘要，请重新选择文件。'); }
}

export function debugAccess(getBoards:()=>readonly StationDevice[] | undefined, paint:()=>void,
    readMain:(code:string) => Promise<Script>) {
  const boards = () => targets(getBoards() || []);
  let board:Target | undefined, code = '', confirmed = false;
  let digest = '', preview = '', warning = '', reading = false, selection = 0, fileKey = 0;
  const live = () => !!board && same(board,boards());
  const valid = () => live() && (!code || validCode.test(code)) && !reading && !warning && (!digest || !!code);
  const ready = () => confirmed && valid();

  function clearScript(resetFile = true) {
    selection++;
    if (resetFile) fileKey++;
    reading = confirmed = false;
    digest = preview = warning = '';
  }

  async function choose(file?:File | 'main') {
    clearScript(file === 'main');
    if (!file) { paint(); return; }
    const id = selection;
    reading = true;
    paint();
    try {
      if (file === 'main') {
        const item = await readMain(code);
        if (id !== selection) return;
        if (!item.found) throw new Error('尚无主分支脚本。');
        if (item.case_code !== code || item.engine !== 'shell' || item.target !== 'pc' || !item.content?.trim())
          throw new Error('请核对用例编号，主分支须为上位机 Shell 脚本。');
        // Hash the exact text shown, including trailing whitespace. The server
        // checks the published version again when a run starts.
        const hash = await hostDigest(item.content);
        if (id !== selection) return;
        if (hash !== item.content_sha) throw new Error('脚本摘要不符，请重新载入。');
        preview = item.content;
        digest = hash;
      } else {
        const {script,target} = await readTeamScript(file);
        if (target !== 'pc') throw new Error('上位机脚本须在前 20 行声明 # @case.target pc。');
        // TitanX stores exactly one final LF for new submissions.
        const hash = await hostDigest(script.replace(/\n+$/,'') + '\n');
        if (id === selection) digest = hash;
      }
    } catch (error) {
      if (id === selection) warning = (error as Error)?.message || '未能读取脚本，请重试。';
    } finally {
      if (id === selection) { reading = false; paint(); }
    }
  }

  function request() {
    if (!board || !ready()) return;
    const {key,serial,connection_id} = board;
    return {role:'debugger' as const,name:'TitanX · AI 单板调试',confirmed:true,key,serial,connection_id,
      ...(code && {case_code:code}),...(digest && {pc_script_sha256:digest})};
  }

  function render(busy:boolean) {
    const list = boards();
    return h(Fragment,null,
      h('p',null,'可创建用例、修改本次新建的用例并送验板端脚本。可在所选板卡运行已发布的板端和图形用例。无终端和评审权限。'),
      h('div',{class:'team-ai-target'},
        h('label',{class:'ft-field'},'调试板卡',
          h('select',{id:'team-ai-board',value:live() ? board?.serial : '',disabled:busy,
            onChange:(e:Change<HTMLSelectElement>) => {
              board = list.find(b => b.serial === e.currentTarget.value);
              confirmed = false;
              paint();
            }},
          h('option',{value:''},list.length ? '选择在线板卡' : '没有已识别的在线板卡'),
          list.map(b => h('option',{key:b.connection_id,value:b.serial,'data-i18n-ignore':''},
            (b.label || b.key) + ' · ' + b.serial)))),
        h('button',{type:'button',disabled:busy,onClick:() => {board = undefined; confirmed = false; paint();}},'刷新板卡')),
      board && !live() && h('p',{role:'alert'},'板卡连接已变化，请刷新板卡后重新选择。'),
      h('label',{class:'ft-field'},'另允许修改的已有用例编号（可选）',
        h('input',{id:'team-ai-code',value:code,maxLength:100,disabled:busy,autoComplete:'off',spellcheck:false,
          onInput:(e:Change<HTMLInputElement>) => {code = e.currentTarget.value; clearScript(); paint();}})),
      code && !validCode.test(code) && h('p',{role:'alert'},'用例编号只能包含英文字母、数字、下划线和短横线。'),
      h('div',{class:'ft-field'},
        h('label',{htmlFor:'team-ai-script'},'上位机脚本（可选，不选则不授权）'),
        h('div',{class:'team-ai-sources'},
          h('button',{type:'button',id:'team-ai-main',disabled:busy || reading || !validCode.test(code),
            onClick:() => {void choose('main');}},'载入主分支脚本'),
          h('input',{id:'team-ai-script',key:fileKey,type:'file',accept:'.sh',disabled:busy || !validCode.test(code),
            onChange:(e:Change<HTMLInputElement>) => {void choose(e.currentTarget.files?.[0]);}}))),
      h('small',null,'先填用例编号，再核对主分支脚本或选择本地 .sh 文件。授权只提交摘要。'),
      reading && h('p',{role:'status'},'正在读取脚本文件…'),
      warning && h('p',{role:'alert'},warning),
      digest && h(Fragment,null,
        preview && h('pre',{id:'team-ai-preview',tabIndex:0,'data-i18n-ignore':'',dir:'ltr'},preview),
        h('code',{'data-i18n-ignore':''},'SHA-256 ' + digest),
        h('p',null,'仅授权该编号的这份脚本在本工位送验和运行。脚本直接在工位执行，没有沙箱隔离。')),
      (reading || warning || digest) && h('button',{type:'button',disabled:busy,onClick:() => {
        clearScript();
        paint();
      }},'清除上位机脚本'),
      h('label',{class:'ft-check'},h('input',{id:'team-ai-confirm',type:'checkbox',disabled:busy || !valid(),checked:confirmed,
        onChange:(e:Change<HTMLInputElement>) => { confirmed = e.currentTarget.checked; paint(); }}),
        h('span',null,h('strong',null,'确认授权 1 小时',board && live() && h('span',{'data-i18n-ignore':''},' · SN ' + board.serial)),
          h('br',null),'用例可能立即生效。送验可能重启板卡，通过后脚本可能自动合入团队仓库。')));
  }
  return {request,render,ready,live,clearScript};
}
