import {merged, personalIssue, verifying, waitingForScript, type Verification} from './team-author-model';
import type {Panel} from './team-author-view';

const {h, Fragment} = window.preact;
const statuses:Record<string,string> = {queued:'排队中',running:'运行中',passed:'脚本有效',failed:'验证失败',error:'验证异常'};
const merges:Record<string,string> = {pending:'待合入',merging:'合入中',merged:'已合入',conflict:'合入冲突',skipped:'已跳过',failed:'合入失败'};

function VerificationResult({result:v}:{result:Verification}) {
  if (!v.verify_id) return h('p',{role:'status'},v.verification_error || '没有验证记录。');
  return h('div',{class:'ta-result'},
    h('div',{class:'ta-state'},'脚本验证',h('strong',{'data-state':v.status},statuses[v.status] || v.status)),
    h('div',{class:'ta-state'},'GitLab',h('strong',{'data-state':v.merge_status === 'merged' ? 'completed' :
      ['failed','conflict'].includes(v.merge_status || '') ? 'failed' : undefined},
      v.merge_status ? merges[v.merge_status] || v.merge_status : '未确认合入')),
    h('p',{'data-i18n-ignore':''},[v.stage,v.device_id].filter(Boolean).join(' · ')),
    v.runner && h('small',null,'平台默认通道 ',h('code',{'data-i18n-ignore':''},v.runner)),
    h('small',null,'验证编号 ',h('code',{'data-i18n-ignore':''},v.verify_id)),
    v.merge_commit && h('small',null,'合入提交 ',h('code',{'data-i18n-ignore':''},v.merge_commit)),
    v.merge_status === 'merged' && v.script_sync && h('div',{role:'status',class:'ta-hint'},
      v.script_sync === 'ready' ? 'TitanX 已同步本次脚本。' :
      v.script_sync === 'different' ? 'TitanX 当前脚本与本次送验版本不同。可能仍在同步，也可能已有更新版本。请先核对，勿重复送验。' :
      v.script_sync === 'missing' ? 'TitanX 尚未查到该脚本，请等待同步，勿重复送验。' :
      '暂时无法核对 TitanX 脚本版本，请稍后刷新，勿重复送验。',
      v.script_sync !== 'ready' && v.submitted_sha256 && h('small',{'data-i18n-ignore':''},
        '送验 ',v.submitted_sha256.slice(0,12),v.published_sha256 && ' · 平台 ' + v.published_sha256.slice(0,12))),
    v.status === 'passed' && h('p',{class:'ta-hint'},'脚本有效表示符合 TitanX 的脚本验证条件。实际测试是否通过，请查看执行日志。'),
    [v.verification_error,v.merge_error].map((text,i) => text && h('p',{key:i,role:'alert','data-i18n-ignore':''},text)),
    v.output && h('details',null,h('summary',null,'查看验证输出'),h('pre',{'data-i18n-ignore':''},v.output)));
}

function VerificationDevices({a,actions}:Panel) {
  const page = a.devices;
  const personal = a.source === 'personal';
  const placeholder = personal ? '板号、型号或节点名称' : '机房设备编号';
  return h(Fragment,null,
    h('h3',null,'验证设备'),
    a.boardScope ? h('p',{class:'ta-hint'},'仅可送验到授权板卡 ',h('code',null,a.boardScope)) : h('div',{class:'ta-modes',role:'group','aria-label':'设备来源'},
      h('button',{type:'button','aria-pressed':personal,onClick:() => actions.source('personal')},'个人板卡'),
      h('button',{type:'button','aria-pressed':!personal,onClick:() => actions.source('room')},'机房设备')),
    h('p',{class:'ta-hint'},personal ? (a.target === 'pc'
      ? '脚本将在当前 DeckLab 工位执行，通过 case-cli 操作所选板卡。' : '脚本将在所选个人板卡上执行。')
      : '自动调度只会使用机房设备。'),
    personal && a.target === 'pc' && h('p',{class:'ta-hint'},'请使用 POSIX sh 语法。Windows 工位需安装带有 sh 的 TitanX 组件。'),
    h('div',{class:'ta-row'},
      h('input',{type:'search',maxLength:200,value:a.query,placeholder,'aria-label':placeholder,
        onInput:e => actions.search(e.currentTarget.value),
        onKeyDown:e => { if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); actions.devices(1); } }}),
      h('button',{type:'button',onClick:() => actions.devices(1)},'查设备')),
    a.loadingDevices && h('p',{role:'status'},'正在查询设备…'),
    a.deviceError && h('p',{role:'alert'},a.deviceError),
    personal ? page && (page.devices.length ? h('div',{class:'ta-boards',role:'radiogroup','aria-label':'个人板卡'},
      page.devices.map(d => {
        const issue = personalIssue(d,a.target);
        return h('label',{key:d.code,'data-selected':a.device === d.code,'data-unavailable':!!issue},
          h('input',{type:'radio',name:'device_code',value:d.code,required:true,disabled:!!issue,checked:a.device === d.code,
            onChange:() => { a.device = d.code; actions.paint(); }}),
          h('span',null,
            h('strong',{'data-i18n-ignore':''},['#' + d.code.split(':').pop(),d.board_model || d.chip,d.name].filter(Boolean).join(' · ')),
            d.board_sn && h('code',{'data-i18n-ignore':''},'SN ' + d.board_sn),
            issue && h('small',null,issue)));
      })) : h('p',{role:'status'},a.query.trim() ? '未找到设备' : '请在 TitanX 工位接入中添加个人板卡并确认节点在线。')) :
    h('label',null,'调度方式',
      h('select',{name:'device_code',value:a.device,required:true,
        onChange:(e:import('preact').TargetedEvent<HTMLSelectElement>) => { a.device = e.currentTarget.value; actions.paint(); }},
        h('option',{value:''},'选择机房设备或自动调度'),
        h('option',{value:'auto'},'由 TitanX 自动调度'),
        page?.devices.map(d => h('option',{key:d.code,value:d.code,disabled:!d.available,'data-i18n-ignore':''},
          [d.code,d.name,d.chip,d.board_model,!d.available && '不可用'].filter(Boolean).join(' · '))))),
    page && (!personal || page.total > page.page_size) && h('div',{class:'ta-row'},
      h('button',{type:'button',disabled:page.page <= 1,onClick:() => actions.devices(page.page - 1)},'上一页'),
      h('small',null,page.total ? '第 ' + page.page + ' 页 · ' + page.total + ' 台' : '未找到设备'),
      h('button',{type:'button',disabled:page.page * page.page_size >= page.total,onClick:() => actions.devices(page.page + 1)},'下一页')));
}

export function ImportScript({a,actions}:Panel) {
  const waiting=verifying(a);
  return h(Fragment,null,
        h('button',{type:'button',disabled:!!waiting,onClick:(e:import('preact').TargetedMouseEvent<HTMLButtonElement>) =>
          e.currentTarget.parentElement?.querySelector<HTMLInputElement>('[name=script_file]')?.click()},'导入脚本文件'),
        h('input',{type:'file',name:'script_file',accept:'.sh,text/x-shellscript',hidden:true,
          onChange:(e:import('preact').TargetedEvent<HTMLInputElement>) => {
            const file = e.currentTarget.files?.[0];
            e.currentTarget.value = '';
            if (file) actions.importScript(file);
          }}));
}

export function ScriptBody({a,actions}:Panel) {
  return h(Fragment,null,
      h('label',null,'完整脚本',h('small',null,'LF 换行，最多 60 KiB'),
        h('textarea',{class:'ta-code',spellcheck:false,autoCapitalize:'off',autoComplete:'off',name:'script',rows:a.tab==='new'?6:12,
          required:a.tab!=='new',value:a.script,'data-i18n-ignore':'',
          placeholder:a.target === 'pc' ? '#!/bin/sh\n# @case.target pc\n' : '#!/bin/sh\n',
          onInput:(e:import('preact').TargetedEvent<HTMLTextAreaElement>) => {
            a.script = e.currentTarget.value;
            if (!a.scriptDirty) {
              const published = merged(a);
              a.scriptDirty = true;
              if (published) actions.devices(1);
              else actions.paint();
            }
          }})),
      h('p',{class:'ta-hint'},a.target === 'pc'
        ? '前 20 行须声明 # @case.target pc。通过 case-cli 操作板卡。'
        : '在板上直接执行。请输出 ##CASE_RESULT## 结果标记和规范要求的 JSON。'));
}

export function ScriptEditor({a,actions}:Panel) {
  const item = a.snapshot?.case;
  if (!item) return null;
  const v = a.verification;
  const main = a.current;
  const waiting = !!verifying(a);
  return h('div',{class:'ta-grid'},
    h('main',null,
      h('h3',{'data-i18n-ignore':''},item.name),
      (item.review_status !== 2 || a.snapshot?.draft) && h('p',{class:'ta-hint'},
        '用例评审和脚本合入分开进行。请先核对评审结果，脚本将按此编号提交到当前版本。'),
      h('div',{class:'ta-row'},
        h('label',null,'执行位置',h('select',{name:'target',value:a.target,
          onChange:(e:import('preact').TargetedEvent<HTMLSelectElement>) => {
            actions.target(e.currentTarget.value === 'pc' ? 'pc' : 'board');
          }},h('option',{value:'board'},'板端 Shell'),h('option',{value:'pc'},'上位机 Shell'))),
        h('button',{type:'button',onClick:actions.loadScript},'载入主分支脚本'),
        h(ImportScript,{a,actions})),
      main && h('p',{class:'ta-hint'},!main.found ? main.message || '尚无主分支脚本。'
        : main.engine !== 'shell' ? '此用例使用 Titan 引擎，请在 TitanX 平台维护脚本。' : '主分支版本 ' + (main.commit || '').slice(0,12)),
      h(ScriptBody,{a,actions}),
      a.guide ? h('details',null,h('summary',null,'TitanX 脚本规范 · ' + a.guide.commit.slice(0,12)),
        h('pre',{'data-i18n-ignore':''},a.guide.guide)) : h('p',null,'读取脚本规范后方可提交。')),
    h('aside',null,
      !waiting && !merged(a) && main?.engine !== 'titan' && h(VerificationDevices,{a,actions}),
      h('h3',null,'验证与合入'),
      a.fromLatest && v?.verify_id && h('p',{class:'ta-hint'},'按用例查询的最近一次验证，请核对验证编号。'),
      a.scriptDirty && v?.verify_id && h('p',{class:'ta-hint'},'编辑区内容已变化，以下结果对应先前提交的脚本。'),
      v && h(VerificationResult,{result:v}),
      !waiting && h('label',null,'验证编号',h('input',{value:a.verifyID,placeholder:'留空查询本用例最近一次验证',name:'verify_id',
        onInput:e => { a.verifyID = e.currentTarget.value; }})),
      !waiting && h('button',{type:'button',onClick:actions.check},'查询验证结果'),
      waiting && !a.loginRequired && h('p',{class:'ta-hint'},a.warning || a.scriptDirty
        ? '自动刷新已暂停，可手动刷新本次验证。'
        : waitingForScript(a) ? '查看本页时每 30 秒核对一次脚本版本。' : '查看本页时自动刷新验证与合入进度。'),
      a.options?.verification_url && /^https:\/\/[^@/?#\\\s]+\/case\//.test(a.options.verification_url) &&
        h('a',{href:a.options.verification_url,target:'_blank',rel:'noopener noreferrer'},'在 TitanX 查看验证记录 ↗')));
}
