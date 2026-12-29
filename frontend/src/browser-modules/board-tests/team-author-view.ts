import {icon, Steps} from './case-components';
import {canReview, canSelfReview, canVerify, editable, merged, selfReviewReady, unresolved, verifying, waitingForScript, type Author, type AuthorControls, type Definition} from './team-author-model';
import {ScriptEditor, ScriptBody, ImportScript} from './team-script-editor';

const {h, Fragment} = window.preact;
export interface Panel {a:Author; actions:AuthorControls}
function external(url:string | undefined, text:string) {
  if (!url || !/^https:\/\/[^@/?#\\\s]+\/case\//.test(url)) return null;
  return h('a',{href:url, target:'_blank', rel:'noopener noreferrer'},text,' ↗');
}
function Assistant({a,actions}:Panel) {
  return h('div',{class:'ta-assistant'},
    h('button',{type:'button',onClick:actions.copy,disabled:!a.code && !a.options,
      title:'生成一段可粘贴到 TitanX AI 助手的需求，不包含令牌和脚本正文'},icon('clipboard-text'),'复制需求给 TitanX AI'),
    external(a.options?.library_url,'打开 TitanX 用例库'),
    a.copiedPrompt && h('textarea',{value:a.copiedPrompt,readOnly:true,'aria-label':'待复制的需求',rows:4,'data-i18n-ignore':''}));
}

function DefinitionFields({a,actions}:Panel) {
  const d = a.draft;
  return h(Fragment,null,
      h('label',null,'用例名称',h('input',{name:'name',required:true,maxLength:200,value:d.name,
        placeholder:'简要说明要验证的行为',onInput:e => { d.name = e.currentTarget.value; }})),
      a.tab === 'new' && h(Fragment,null,
      h('div',{class:'ta-modes',role:'group','aria-label':'执行方式'},
        (['board','pc','ai_visual'] as const).map((mode,i) => h('button',{key:mode,type:'button',
          'aria-pressed':d.mode === mode,onClick:() => {
            if (d.mode===mode) return;
            if (a.script && mode==='ai_visual') {
              if (!window.confirm('AI 按步骤执行无需脚本。清空当前脚本草稿？')) return;
              a.script='';a.scriptDirty=false;
            }
            if (mode!=='ai_visual') a.target=mode;
            d.mode=mode;a.dirty=true;actions.paint();
          }},
          ['板端脚本','上位机脚本','AI 按步骤执行'][i]))),
      h('p',{class:'ta-hint'},d.mode === 'ai_visual' ? '评审通过后，可用 TitanX 或 DeckLab 按同一份步骤和预期运行。无需另交脚本。'
        : d.mode === 'pc' ? '脚本在工位或机房上位机执行，通过 case-cli 操作板卡。'
          : '脚本在板上执行。'),
      d.mode!=='ai_visual' && h('div',{class:'ta-draft-script'},
        h('div',{class:'ta-row'},h('strong',null,'脚本草稿（可选）'),h(ImportScript,{a,actions})),
        h(ScriptBody,{a,actions}),
        h('p',{class:'ta-hint'},'创建时只提交定义。脚本留在当前页面，取得用例编号后再选择验证设备并确认提交。'))),
      h('label',null,'前置条件',d.mode !== 'ai_visual' && h('small',null,'可选'),
        h('textarea',{name:'prerequisite',required:d.mode === 'ai_visual',rows:2,maxLength:500,value:d.prerequisite,
          placeholder:'需要的系统、软件和设备状态',onInput:(e:import('preact').TargetedEvent<HTMLTextAreaElement>) => { d.prerequisite = e.currentTarget.value; }})),
      h('div',{class:'ta-steps'},d.steps.map((step,i) => h('div',{key:i,class:'ta-step'},
        h('span',{class:'case-step-number'},i+1),
        h('label',null,'执行步骤',h('textarea',{required:true,rows:3,name:'command','aria-label':'第 ' + (i+1) + ' 步操作',
          placeholder:'执行什么操作',value:step.command,onInput:(e:import('preact').TargetedEvent<HTMLTextAreaElement>) => { step.command = e.currentTarget.value; }})),
        h('label',null,'预期结果',h('textarea',{required:true,rows:3,name:'expected','aria-label':'第 ' + (i+1) + ' 步预期结果',
          placeholder:'看到什么就算通过',value:step.expected,onInput:(e:import('preact').TargetedEvent<HTMLTextAreaElement>) => { step.expected = e.currentTarget.value; }})),
        h('div',{class:'ta-edit-step'},
          h('button',{type:'button',disabled:!i,title:'上移此步','aria-label':'上移第 ' + (i+1) + ' 步',onClick:() => {
            d.steps.splice(i-1,0,...d.steps.splice(i,1)); a.dirty = true; actions.paint();
          }},'↑'),
          h('button',{type:'button',disabled:d.steps.length === 1,title:'删除此步','aria-label':'删除第 ' + (i+1) + ' 步',onClick:() => {
            d.steps.splice(i,1); a.dirty = true; actions.paint();
          }},icon('close')))))),
      h('button',{type:'button',class:'ta-add-step',onClick:() => {
        d.steps.push({command:'',expected:''}); a.dirty = true; actions.paint();
        document.querySelector<HTMLTextAreaElement>('#team-author .ta-step:last-child textarea')?.focus();
      }},'＋ 添加步骤'));
}

function NewCase({a,actions}:Panel) {
  const d = a.draft, o = a.options;
  if (!o) return null;
  function select(name:'level'|'domain'|'module'|'submodule'|'case_type'|'priority', label:string, options:string[], optional = false) {
    return h('label',null,label,h('select',{name,value:d[name],required:!optional, disabled:!options.length,
      onChange:(e:import('preact').TargetedEvent<HTMLSelectElement>) => {
        d[name] = e.currentTarget.value;
        if (name === 'module') d.submodule = '';
        actions.paint();
      }}, h('option',{value:''},optional ? '可选' : !options.length ? '先选一级模块' : '请选择'),
    options.map(value => h('option',{key:value,value,'data-i18n-ignore':''},value))));
  }
  return h('div',{class:'ta-grid',onInput:() => { a.dirty = true; }},
    h('main',null,
      a.templates && a.templates.length > 0 && h('label',null,'选择本地用例',
        h('select',{value:'',name:'template',onChange:(e:import('preact').TargetedEvent<HTMLSelectElement>) => {
          const value = e.currentTarget.value;
          if (value) actions.reuse(Number(value));
          e.currentTarget.value = '';
        }},h('option',{value:''},'带入名称、前置条件、执行方式和步骤'),
        a.templates.map((item,i) => h('option',{key:i,value:String(i),'data-i18n-ignore':''},
          (item.mode === 'ai_visual' ? '图形 · ' : item.mode === 'pc' ? '上位机 · ' : '板端 · ') + item.name)))),
      a.imported && h('p',{class:'ta-hint'},'本地步骤可能含命令。复制或提交前请移除敏感信息，核对执行方式和预期。登录配置和历史未带入。'),
      h(DefinitionFields,{a,actions})),
    h('aside',null,
      h('h3',null,'用例归属'),
      h('label',null,'编号前缀',h('small',null,o.single_project ? 'TitanX 自动加项目名和序号' : 'TitanX 自动追加序号'),
        h('input',{name:'code_prefix',value:d.code_prefix,maxLength:95,required:true,pattern:'[a-zA-Z0-9_\\-]+',
          placeholder:'如 OS_UI',title:'字母、数字、下划线或短横线',onInput:e => { d.code_prefix = e.currentTarget.value; }})),
      h('div',{class:'ta-pair'},select('level','层级',o.levels),select('domain','功能域',o.domains),
        select('module','一级模块',Object.keys(o.modules)),select('submodule','二级模块',o.modules[d.module] || [])),
      h('label',null,o.single_project ? '所属项目' : '适用项目',h('small',null,o.single_project ? '创建后不可更改' : '可多选'),
        h('select',{name:'project',required:o.single_project, value:o.single_project ? d.projects[0] || '' : '',onChange:(e:import('preact').TargetedEvent<HTMLSelectElement>) => {
          const value = e.currentTarget.value;
          if (o.single_project) d.projects = value ? [value] : [];
          else if (value && !d.projects.includes(value)) d.projects.push(value);
          actions.paint();
        }},h('option',{value:''},!o.single_project && d.projects.length ? '再选一个项目' : '请选择适用项目'),
        o.projects.map(p => h('option',{key:p.code,value:p.code,disabled:!o.single_project && d.projects.includes(p.code),
          'data-i18n-ignore':''},p.name + ' · ' + p.code)))),
      h('p',{class:'ta-hint'},'发版计划可能按项目自动选例。Debian 专用用例请选择对应的 Debian 项目。'),
      !o.single_project && d.projects.length > 0 && h('div',{class:'ta-chosen'},d.projects.map(p => h('button',{type:'button',key:p,
        'aria-label':'移除 ' + p,onClick:() => { d.projects = d.projects.filter(code => code !== p); actions.paint(); }},
        h('span',{'data-i18n-ignore':''},o.projects.find(row => row.code === p)?.name || p),icon('close')))),
      o.single_project ? h('div',{class:'ta-pair'},
        select('case_type','用例类型',o.case_types),select('priority','优先级',o.priorities,true)) :
      h('details',null,h('summary',null,'用例类型与优先级'),h('div',{class:'ta-pair'},
        select('case_type','类型',o.case_types,true),select('priority','优先级',o.priorities,true)))));
}

const reviews = ['待送审','评审中','评审通过','评审未通过'];
function DefinitionText({item}: {item:Definition}) {
  const categories = [item.level,item.domain,item.module,item.submodule,item.case_type,item.priority,...item.projects].filter(Boolean);
  const field = (label:string,value?:string) => value && h('div',{class:'case-prerequisite'},
    h('strong',null,label),h('p',{'data-i18n-ignore':''},value));
  return h(Fragment,null,h('h3',{'data-i18n-ignore':''},item.name),
    h('p',{class:'ta-hint','data-i18n-ignore':''},[item.owner,...categories].filter(Boolean).join(' / ')),
    h('div',{class:'ta-definition'},
      h('div',{class:'ta-metadata'},
        h('strong',null,item.execution_mode === 'ai_visual' ? '图形 AI' : '脚本用例'),
        h('span',null,!item.is_automated ? '未启用自动化' : item.automation_completed ? '已自动化' : '待自动化'),
        item.special_firmware && h('strong',null,'需要特殊固件')),
      field('设备标签',item.device_labels?.join(' / ')),field('测试环境',item.test_environment),
      field('前置条件',item.prerequisite),field('备注',item.remark)),
    h(Steps,{items:item.steps}));
}

function ReviewMode({a,actions}:Panel) {
  if (!canSelfReview(a)) {
    const reason = a.snapshot?.self_review?.reason;
    return h('p',{class:'ta-hint'},reason && h('span',null,reason),
      (!reason || reason === '当前 TitanX 版本尚未开放自评。') &&
        h('span',null,'有用例评审权限时，送审前可在 TitanX 用例库勾选自己的用例，点「批量评审」。'));
  }
  return h('div',{class:'ta-modes ta-review-modes',role:'group','aria-label':'评审方式'},
    (['self','request'] as const).map(mode => h('button',{type:'button',key:mode,'aria-pressed':a.reviewMode === mode,
      onClick:() => {
        if (mode === a.reviewMode) return;
        a.reviewMode = mode;
        a.decision = undefined;
        actions.paint();
      }},mode === 'self' ? '自己评审' : '请他人评审')));
}

function SelfReview({a,actions}:Panel) {
  const reject = a.decision === 'reject';
  return h(Fragment,null,
    h('p',{class:'ta-hint'},a.snapshot?.draft ? '通过后，草稿将立即替换当前版本。不通过会保留草稿。'
      : '自评会直接记录在你的 TitanX 账号下。'),
    h('fieldset',{class:'ta-decision'},
      h('legend',null,'评审结论'),
      (['pass','reject'] as const).map(value => h('label',{key:value},
        h('input',{type:'radio',name:'decision',value,required:true,checked:a.decision === value,
          onChange:() => { a.decision = value; a.dirty = true; actions.paint(); }}),value === 'pass' ? '通过' : '不通过'))),
    h('label',null,reject ? '不通过的原因' : '评审意见',!reject && h('small',null,'可选'),
      h('textarea',{name:'review_comment',rows:3,maxLength:256,value:a.reviewComment,required:reject,
        onInput:(e:import('preact').TargetedEvent<HTMLTextAreaElement>) => {
          a.reviewComment = e.currentTarget.value; a.dirty = true; actions.paint();
        }})));
}

function Review({a,actions}:Panel) {
  if (!a.snapshot) return null;
  const {case:item,draft} = a.snapshot;
  const visual = (draft || item).execution_mode === 'ai_visual';
  const status = item.review_status;
  const list = a.reviewers;
  return h('div',{class:'ta-grid'},
    h('main',null,
      draft && h('strong',null,'待评审草稿'),
      h(DefinitionText,{item:draft || item}),
      draft && h('details',null,h('summary',null,'对照当前版本'),h(DefinitionText,{item}))),
    h('aside',null,h('h3',null,'发布进度'),
      h('div',{class:'ta-state'},draft && status === 2 ? '当前版本' : '用例评审',
        h('strong',{'data-review':status},reviews[status] || '待核对')),
      draft && status === 2 && h('div',{class:'ta-state'},'待评审草稿',h('strong',null,'待送审')),
      visual && h('p',{class:'ta-hint'},status === 2 && !draft
        ? '运行时请选择已开放桌面的板卡。' : '图形用例通过评审后，可在团队库选择已开放桌面的板卡运行。'),
      item.review_comment && h('p',{'data-i18n-ignore':''},item.review_comment),
      (status === 1 || a.submittedReview) && h('p',{class:'ta-hint'},'送审后，由指定评审人在 TitanX 投票。'),
      a.submittedReview && external(a.submittedReview.review_url,'查看评审详情'),
      a.submission?.action === 'self_review' && a.submission.state === 'accepted' &&
        external(a.submission.review_url,'查看自评记录'),
      canReview(a) && h(ReviewMode,{a,actions}),
      canReview(a) && (a.reviewMode === 'self' ? h(SelfReview,{a,actions}) : h(Fragment,null,
        draft && h('p',{class:'ta-hint'},'当前版本和草稿内容不同。送审将使用上方草稿。'),
        h('label',null,'评审名称',h('input',{required:true,value:a.reviewName,name:'review_name',maxLength:100,
          onInput:e => { a.reviewName = e.currentTarget.value; a.dirty = true; }})),
        list ? h('label',null,'评审人',h('small',null,'可多选'),
          h('select',{name:'reviewers',value:'',onChange:(e:import('preact').TargetedEvent<HTMLSelectElement>) => {
            const who = e.currentTarget.value;
            if (who && !a.chosen.includes(who)) a.chosen.push(who);
            a.dirty = true; actions.paint();
          }},h('option',{value:''},list.length ? '选择评审人' : '无可选评审人'),
          list.map(({username,email},i) => {
            const value = email || username;
            return h('option',{key:i,value,disabled:a.chosen.includes(value),'data-i18n-ignore':''},
              username + (email ? ' · ' + email : ''));
          }))) : h('button',{type:'button',onClick:actions.reviewers},'选择评审人'),
        a.chosen.length > 0 && h('div',{class:'ta-chosen'},a.chosen.map(value => h('button',{type:'button',
          key:value,'aria-label':'移除 ' + value,onClick:() => { a.chosen = a.chosen.filter(v => v !== value); actions.paint(); }},
          h('span',{'data-i18n-ignore':''},value),icon('close')))),
        h('label',null,'评审说明',h('small',null,'可选'),h('textarea',{rows:2,value:a.remark,maxLength:1024,
          onInput:(e:import('preact').TargetedEvent<HTMLTextAreaElement>) => { a.remark = e.currentTarget.value; a.dirty = true; }})))),
      external(a.options?.library_url,'在 TitanX 修改用例')));
}

function Lookup({a,actions}:Panel) {
  return h('div',{class:'ta-lookup'},
    h('label',null,'用例编号',h('input',{value:a.code,name:'case_code',maxLength:100,required:true,pattern:'.*\\S.*',placeholder:'输入完整编号',
      onInput:e => { a.code = e.currentTarget.value; }})),
    h('button',{class:'pri',type:'submit'},'打开用例'),
    h('label',null,'提交请求编号',h('input',{value:a.lookup,name:'request_id',maxLength:32,placeholder:'32 位请求编号',
      onInput:e => { a.lookup = e.currentTarget.value; },
      onKeyDown:e => {
        if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); actions.receipt(); }
      }})),
    h('button',{type:'button',onClick:actions.receipt},'查询回执'),
    h('p',{class:'ta-hint'},'可用编号打开 AI 创建的用例。提交中断时，先查回执。浏览器只记住本标签页最近一次请求编号。'));
}

export function AuthorView({a,actions}:Panel) {
  const creating = a.tab === 'new', editing = a.tab === 'edit', lookup = a.tab === 'lookup', script = a.tab === 'script';
  const effective = a.tab === 'review' && a.snapshot?.case.review_status === 2 && !a.snapshot.draft;
  const scripted = a.snapshot?.case.execution_mode === 'script';
  const self = a.tab === 'review' && canReview(a) && a.reviewMode === 'self';
  const blocked = !!a.busy || !!unresolved(a) || !!a.loginRequired;
  const s = a.submission;
  return h(Fragment,null,
    h('header',{class:'ta-top'},
      h('button',{type:'button',onClick:actions.close},'← 返回用例库'),
      h('h2',{id:'team-author-title',tabIndex:-1},creating ? '新建 TitanX 用例' : lookup ? '按编号查询' :
        h('span',{'data-i18n-ignore':''},a.code)),
      creating && h('button',{type:'button',disabled:blocked || !a.options,onClick:actions.local},'沿用本地步骤'),
      a.tab === 'review' && editable(a) && h('button',{type:'button',id:'team-edit',disabled:blocked,onClick:actions.edit},'编辑用例'),
      editing && h('button',{type:'button',disabled:blocked,onClick:() => actions.tab('review')},'取消编辑'),
      !editing && scripted && h('div',{class:'is-tabs',role:'group','aria-label':'发布步骤'},
        h('button',{type:'button',disabled:blocked,'aria-pressed':!script,onClick:() => actions.tab('review')},'用例评审'),
        h('button',{type:'button',disabled:blocked,'aria-pressed':script,onClick:() => actions.tab('script')},'脚本与发布')),
      !lookup && !editing && h('button',{type:'button',disabled:blocked,onClick:actions.reload},icon('refresh'),creating ? '刷新分类' : '刷新状态')),
    h('form',{class:'ta-form','aria-busy':!!a.busy,onSubmit:(e:import('preact').TargetedSubmitEvent<HTMLFormElement>) => {
      e.preventDefault();
      if (!blocked) lookup ? actions.find() : actions.submit();
    }},
    h('div',{class:'ta-content'},h('fieldset',{disabled:blocked},
      lookup ? h(Lookup,{a,actions}) : creating ? h(NewCase,{a,actions}) :
        editing ? h('div',{class:'ta-grid',onInput:() => { a.dirty = true; }},
          h('main',null,h(DefinitionFields,{a,actions})),
          h('aside',null,h('h3',null,'修改 TitanX 用例'),
            h('p',{class:'ta-hint'},'只修改名称、前置条件和步骤。执行方式、项目、分类和已提交的脚本保持不变。'),
            a.snapshot && h('code',null,a.snapshot.revision.slice(0,12)))) :
        script ? h(ScriptEditor,{a,actions}) : h(Review,{a,actions}),
      !a.busy && !lookup && !(creating ? a.options : a.snapshot) && h('p',{class:'ta-hint'},'未能载入所需信息，请刷新重试。'),
      (creating || script) && h(Assistant,{a,actions}))),
    h('footer',{class:'ta-bottom'},
      h('div',{'aria-live':'polite'},
        a.busy ? h('strong',{role:'status'},a.busy) : h(Fragment,null,
          a.notice && h('div',{role:'status'},a.notice),
          a.loginRequired && h('div',{role:'alert'},
            '工位登录已过期。请保留此页，在新标签页登录后回来继续。',' ',
            h('a',{href:'/login',target:'_blank',rel:'noopener noreferrer'},'重新登录工位 ↗')),
          a.warning && h('div',{role:'alert'},a.warning),
          s?.receipt_warning && h('div',{role:'alert'},s.receipt_warning),
          !a.loginRequired && !a.warning && !a.notice && !lookup && h('span',{class:'ta-hint'},script && merged(a)
            ? (waitingForScript(a) ? '已合入，等待核对平台脚本。' : '脚本已合入。回到团队用例库查看可运行状态。') : creating ? (a.draft.mode==='ai_visual'?'按团队设置，用例可能立即生效。':'创建时只提交定义，脚本需另行提交验证。')
            : editing ? '修改可能立即生效，也可能生成待评审草稿。' : script ? '验证可能重启所选设备，脚本有效后可自动合入 GitLab。' :
            effective ? (scripted ? '用例已生效。脚本验证和合入状态请在「脚本与发布」查看。' : '图形用例已生效，可返回团队用例库运行。') :
            self ? (scripted ? '自评只决定用例内容，脚本仍需单独验证。' : '请核对步骤和预期结果，再选择评审结论。') :
            canReview(a) ? '送审会通知所选评审人。' : '完成评审后请刷新状态。')),
        s && h('small',null,'请求编号 ',h('code',{'data-i18n-ignore':''},s.request_id))),
      unresolved(a) || (a.loginRequired && lookup) ? h('button',{type:'button',disabled:!!a.busy,onClick:actions.receipt},'查询原回执') :
        a.loginRequired ? h('button',{type:'button',class:'pri',onClick:actions.reload},'已登录，刷新状态') :
        script && waitingForScript(a) ? h('button',{type:'button',class:'pri',disabled:blocked,onClick:actions.check},'核对脚本版本') :
        (script && merged(a) || effective && !scripted) ? h('button',{type:'button',class:'pri',onClick:actions.close},'查看团队用例') :
        script && verifying(a) ? h('button',{type:'button',class:'pri',disabled:blocked,onClick:actions.check},'刷新本次验证') :
        editing ? h('button',{type:'submit',class:'pri',disabled:blocked || !editable(a)},'保存到 TitanX') :
        !lookup && (creating || script || canReview(a)) && h('button',{type:'submit',class:'pri',
          disabled:blocked || (creating ? !a.options : script ? !canVerify(a) : self ? !selfReviewReady(a) : !a.chosen.length)},
        creating ? '在 TitanX 创建用例' : script ? '提交脚本并验证' : self ? '提交自评' : '提交评审'),
      !blocked && !editing && scripted && !script && !canReview(a) && h('button',{type:'button',class:'pri',
        onClick:() => actions.tab('script')},'准备脚本'))));
}
