import {readScriptFile, scriptTarget} from './team-author-model';
import {conditionText,routeText,stepName,type Step} from './case-plan-model';
import {Steps, type CaseStep} from './case-components';

const {h, render:mount, Fragment} = window.preact;
type FormSubmit = import('preact').TargetedSubmitEvent<HTMLFormElement>;
export type Command = CaseStep;
interface Draft {
  id?: string;
  revision?: number;
  name?: string;
  timeout?: number;
  script?: string;
  commands?: Command[];
  target?:'pc'|'board';
  prerequisite?: string;
  step_pairs?: CaseStep[];
}
export interface Case extends Draft {
  id: string;
  name: string;
  kind: string;
  description?: string;
  steps?: (string|Step)[];
  mechanisms?: string[];
}

type SaveFields = Draft & {name:string; timeout:number};
interface EditorOptions {
  serialOnly(): boolean;
  selected(): Case | undefined;
  editScope(): number | null;
  save(payload: SaveFields): Promise<Case>;
  saved(item: Case, previousRevision: number | undefined, select: boolean): void;
  changed(): void;
}

interface CommandDraft extends Command {key: number}
interface CaseEditor {
  item: Draft;
  commands: CommandDraft[];
  pairs: CommandDraft[];
  raw: boolean;
  reading: boolean;
  changes: number;
  saving: boolean;
  status: string;
}

function DefinitionView({item,serialOnly}: {item: Case; serialOnly:boolean}) {
  const shell = item.kind === 'shell';
  const raw = shell && !item.commands?.length && !!item.script;
  const pc = item.target==='pc';
  return h('div', {id:'board-tests-definition-view'},
    h('p', {id:'board-tests-case-rules', class:'log-note', hidden:!shell},
      shell && (pc ? '上位机调试超时 ' : serialOnly ? '在当前串口用户下依次执行，整轮超时 ' : '以 root 依次执行，每轮超时 '),shell && item.timeout,
      shell && (pc ? ' 秒。断言或板端命令失败时停止。' : raw ? ' 秒。按脚本退出码判断。' : ' 秒。退出码须为 0，并核对已配置的串口输出。')),
    item.prerequisite && h('p',{'data-i18n-ignore':''},item.prerequisite),
    item.step_pairs?.length ? h(Steps,{id:'board-tests-case-steps',items:item.step_pairs}) :
      shell ? !raw && h(Steps, {id:'board-tests-case-steps',shell,items:item.commands || []}) :
        h('ol', {id:'board-tests-case-steps'}, item.steps?.map((step, index) => h('li', {key:index}, typeof step==='string' ? step :
          h(Fragment,null,h('strong',null,stepName(step),' ',step.case_revision && 'v'+step.case_revision),
            h('p',null,routeText(step),' · ',conditionText(step)))))),
    h('details', {class:'case-extras', hidden:!item.script,open:raw},
      h('summary', {id:'board-tests-trigger-title'}, shell ? '查看完整 Shell 脚本' : '查看板端命令'),
      h('pre', {id:'board-tests-case-script', 'data-i18n-ignore':''}, item.script)),
    h('details', {id:'board-tests-mechanisms', hidden:!item.mechanisms?.length},
      h('summary', null, '查看判定依据和超时限制'), h('ul', {id:'board-tests-case-mechanisms'},
        item.mechanisms?.map((detail, index) => h('li', {key:index}, detail)))));
}

interface CaseFormProps {
  serialOnly:boolean;
  editor: CaseEditor;
  change(): void;
  read(file:File):void;
  add(): void;
  remove(command: CommandDraft): void;
  submit(form: HTMLFormElement): void;
}
const samples={
  board:"#!/bin/sh\nset -e\nuname -a\nprintf '##CASE_RESULT## {\"run_id\":\"%s\",\"result\":\"PASS\"}\\n' \"$CASE_RUN_ID\"\n",
  pc:"#!/bin/sh\n# @case.target pc\nset -e\nversion=$(case-cli exec --channel uart --timeout 15s -- 'uname -a')\n[ -n \"$version\" ] || exit 1\nprintf '##CASE_RESULT## {\"run_id\":\"%s\",\"result\":\"PASS\"}\\n' \"$CASE_RUN_ID\"\n",
};

function CaseForm({editor, serialOnly, add, remove, submit, change, read}: CaseFormProps) {
  const {item, commands, pairs, raw} = editor;
  const pc=item.target==='pc';
  const busy=editor.saving || editor.reading;
  const mode=(value:boolean,label:string) => h('button',{type:'button','aria-pressed':raw===value,
    id:value?'case-full-script':'case-command-mode',disabled:busy,onClick:()=>{
      if (editor.raw===value) return;
      editor.raw=value; change();
    }},label);
  return h('form', {id:'board-tests-case-form', onInput:() => {editor.changes++;},
    onSubmit:(event: FormSubmit) => {event.preventDefault(); submit(event.currentTarget);}},
    h('div', {class:'board-tests-editor-fields'},
      h('label', {class:'ft-field'}, '用例名称',
        h('input', {id:'board-tests-case-name', name:'name', defaultValue:item.name || '', maxLength:80, required:true})),
      h('label', {class:'ft-field'}, '每轮超时（秒）',
        h('input', {id:'board-tests-case-timeout', name:'timeout', type:'number', min:1, max:180,
          defaultValue:String(item.timeout || 60), required:true}))),
    h('div',{class:'case-method'},
      h('strong',null,pc?'上位机脚本':'板端脚本'),
      !pc && h(Fragment,null,mode(true,'完整脚本'),mode(false,'逐条命令'))),
    h('fieldset',{class:'case-script-fields',hidden:!raw,disabled:!raw},
      h('div',{class:'case-definition-head board-tests-log-head'},h('label',{for:'case-local-script'},'Shell 脚本'),
        h('div',{class:'board-tests-log-actions'},
          h('button',{type:'button',disabled:busy,onClick:()=>{
            if (!item.script || window.confirm('用示例覆盖当前脚本？')) {
              item.script=samples[pc?'pc':'board'];
              change();
            }
          }},'填入示例'),
          h('button',{type:'button',disabled:busy,onClick:(event:import('preact').TargetedMouseEvent<HTMLButtonElement>)=>event.currentTarget.parentElement?.querySelector('input')?.click()},'导入脚本文件'),
          h('input',{type:'file',accept:'.sh,text/x-shellscript',hidden:true,onChange:event=>{
            const file=event.currentTarget.files?.[0];
            event.currentTarget.value='';
            if (file) read(file);
          }}))),
      h('textarea',{id:'case-local-script',name:'script',class:'ta-code',spellcheck:false,rows:8,maxLength:8192,
        placeholder:samples[pc?'pc':'board'],autoComplete:'off',autoCapitalize:'off',required:raw,
        'data-i18n-ignore':'',value:item.script || '',onInput:(event:import('preact').TargetedEvent<HTMLTextAreaElement>)=>{item.script=event.currentTarget.value;}}),
      h('p',{class:'log-note'},pc ?
        '上位机支持条件判断、文本输出和 case-cli exec。请指定 uart、adb 或 ssh。预检会拒绝其他工位程序和文件操作。' :
        '脚本在板端运行，退出码为 0 表示本机调试通过。'),
      h('p',{class:'log-note'},'脚本最多 8192 字节。不要填写口令。保存和调试无需接入 TitanX。'),
      h('label',{class:'ft-field'},'前置条件（可选）',h('input',{name:'prerequisite',maxLength:500,defaultValue:item.prerequisite || ''})),
      h('strong',null,'用例定义（可选）'),
      h('p',{class:'log-note'},'操作和预期会带入 TitanX。自动检查请写进脚本。'),
      pairs.map((pair,i)=>h('div',{key:pair.key,class:'case-pair-fields case-local-pair'},
        h('label',{class:'ft-field'},'操作 '+(i+1),h('textarea',{name:'step',rows:2,defaultValue:pair.command || ''})),
        h('label',{class:'ft-field'},'预期结果',h('textarea',{name:'result',rows:2,defaultValue:pair.expected || ''})),
        pairs.length>1 && h('button',{type:'button',onClick:()=>remove(pair)},'移除'))),
      h('button',{type:'button',disabled:pairs.length>=16,onClick:add},'添加步骤')),
    h('fieldset',{class:'case-script-fields',hidden:raw,disabled:raw},
    h('p', {class:'log-note'}, serialOnly ? '与单板的本地 Shell 用例共用定义。接口模式使用当前串口用户，单板模式使用 root。' : '命令在所选板卡上以 root 依次执行。',
      '预期输出按原文查找，可留空。需要共用变量或工作目录时，把命令放在同一条中。'),
    h('div', {id:'board-tests-commands'}, commands.map((step, index) => h('section', {key:step.key, class:'board-tests-command'},
      h('div', {class:'board-tests-log-head'}, h('strong', null, '命令 '+(index+1)),
        h('button', {type:'button', hidden:commands.length < 2, onClick:() => remove(step)}, '移除此命令')),
      h('div', {class:'case-pair-fields'},
      h('label', {class:'ft-field'}, '执行命令', h('textarea', {name:'command', rows:step.command?.includes('\n') ? 5 : 2,
        spellcheck:false, required:true, defaultValue:step.command || ''})),
      h('label', {class:'ft-field'}, '预期串口输出（可选）', h('input', {name:'expected', maxLength:256, spellcheck:false,
        placeholder:'留空只检查退出码', defaultValue:step.expected || ''})))))),
      h('button', {id:'board-tests-add-command', type:'button', disabled:commands.length >= 16, onClick:add}, '添加命令')),
    h('div', {class:'case-save-actions'},
      h('button', {id:'board-tests-save-case', class:'pri', type:'submit', disabled:busy}, '保存到本机'),
      h('span', {id:'board-tests-edit-status', role:'status'}, editor.status)));
}

export function create(host: HTMLElement, options: EditorOptions) {
  let nextCommandKey = 0, definitionKey = 0;
  let viewedCase: Case | null = null, draft: CaseEditor | null = null;

  function paintDefinition() {
    host.hidden = !viewedCase && !draft;
    if (host.hidden) { mount(null, host); return; }
    const editor = draft;
    mount(h(Fragment, null,
      h('div', {class:'board-tests-log-head case-definition-head'},
        h('strong', {id:'board-tests-definition-title'}, editor
          ? (editor.item.id ? '编辑用例' : '新建 TitanX 用例') : '步骤与预期'),
        h('div', {class:'board-tests-log-actions'},
          h('button', {id:'board-tests-edit-case', type:'button', hidden:!!editor || viewedCase?.kind !== 'shell',
            onClick:() => {if (viewedCase) editDefinition(viewedCase);}}, '编辑用例'),
          h('button', {id:'board-tests-hide-case', type:'button', onClick:() => {
            const selected = editor && options.selected();
            if (selected) showDefinition(selected);
            else hideDefinition();
          }}, editor ? '取消编辑' : '收起步骤'))),
      editor ? h(CaseForm, {key:definitionKey, editor, serialOnly:options.serialOnly(),
        change:()=>{editor.changes++;editor.status='';paintDefinition();},
        read:file=>readScript(editor,file),
        add:() => {
          const list=editor.raw?editor.pairs:editor.commands;
          if (editor !== draft || list.length >= 16) return;
          list.push({key:++nextCommandKey});
          editor.changes++;
          paintDefinition();
          host.querySelector<HTMLTextAreaElement>(editor.raw?'.case-local-pair:last-of-type textarea':'.board-tests-command:last-child textarea')?.focus();
        },
        remove:command => {
          const list=editor.raw?editor.pairs:editor.commands;
          if (editor !== draft || list.length <= 1 || !list.includes(command)) return;
          list.splice(list.indexOf(command),1);
          editor.changes++;
          paintDefinition();
        },
        submit:form => saveDefinition(editor, form)})
        : viewedCase && h(DefinitionView, {key:definitionKey, item:viewedCase, serialOnly:options.serialOnly()})), host);
  }
  function showDefinition(item?: Case) {
    if (!item) return;
    draft = null;
    viewedCase = item;
    definitionKey++;
    paintDefinition();
    options.changed();
    host.parentElement?.scrollTo({top:0});
  }
  function editDefinition(item: Draft = {}) {
    if (options.editScope() === null) return;
    definitionKey++;
    viewedCase = null;
    const rows=(steps?:CaseStep[]) => (steps?.length ? steps : [{}]).map(step=>({...step,key:++nextCommandKey}));
    draft = {item:{...item}, raw:!item.commands?.length, reading:false, pairs:rows(item.step_pairs),
      commands:rows(item.commands), changes:0, saving:false, status:''};
    paintDefinition();
    options.changed();
    host.parentElement?.scrollTo({top:0});
    host.querySelector<HTMLInputElement>('#board-tests-case-name')?.focus();
  }
  function hideDefinition() {
    viewedCase = null;
    draft = null;
    paintDefinition();
    options.changed();
  }
  async function readScript(editor:CaseEditor,file:File) {
    const scope=options.editScope();
    if (editor!==draft || editor.reading || editor.saving || scope===null) return;
    editor.reading=true;
    paintDefinition();
    try {
      const {script,target}=await readScriptFile(file);
      if (editor!==draft || options.editScope()!==scope) return;
      if (new TextEncoder().encode(script).length>8192) throw new Error('本机调试的脚本最多 8192 字节');
      if ((editor.item.target || 'board')!==target) throw new Error('执行位置与脚本不一致。上位机脚本须在前 20 行声明 # @case.target pc');
      if (editor.item.script && !window.confirm('使用本地文件覆盖编辑区的脚本？')) return;
      editor.item.script=script;
      editor.changes++;
      editor.status='脚本已载入，尚未保存。';
    } catch (e) { editor.status=e instanceof Error?e.message:String(e); }
    finally {editor.reading=false;if (editor===draft && scope===options.editScope()) paintDefinition();}
  }
  async function saveDefinition(editor: CaseEditor, form: HTMLFormElement) {
    const scope = options.editScope();
    if (editor !== draft || editor.saving || editor.reading || scope === null || !form.reportValidity()) return;
    const changes = editor.changes;
    const data = new FormData(form);
    const expected = data.getAll('expected');
    const commands = data.getAll('command').map((command, index) => ({command:String(command), expected:String(expected[index] || '')}));
    const {id, revision} = editor.item;
    const payload:SaveFields = {name:String(data.get('name')), timeout:Number(data.get('timeout')), ...(id && {id, revision})};
    if (editor.raw) {
      const script=String(data.get('script') || '');
      const target=editor.item.target || 'board';
      const results=data.getAll('result');
      const pairs=data.getAll('step').map((command,i)=>({command:String(command).trim(),expected:String(results[i] || '').trim()}))
        .filter(row=>row.command || row.expected);
      editor.status= !script.trim() ? '请填写脚本。' :
        new TextEncoder().encode(script).length>8192 ? '本机调试的脚本最多 8192 字节' :
        scriptTarget(script)!==target ? '执行位置与脚本不一致。上位机脚本须在前 20 行声明 # @case.target pc' :
        pairs.some(s=>!s.command || !s.expected) ? '请同时填写操作和预期结果。' : '';
      if (editor.status) {paintDefinition();return;}
      Object.assign(payload,{script,target,prerequisite:String(data.get('prerequisite') || ''),step_pairs:pairs});
    } else payload.commands=commands;
    editor.saving = true;
    editor.status = '正在保存用例…';
    paintDefinition();
    try {
      const item = await options.save(payload);
      if (options.editScope() !== scope) return;
      if (!item?.id || item.kind!=='shell' || item.revision!==(revision || 0)+1 ||
          (id && item.id!==id) || (item.target || 'board')!==(payload.target || 'board') ||
          (payload.script && item.script!==payload.script)) {
        throw new Error('保存回执与用例不符，请先刷新用例库核对。');
      }
      options.saved(item, revision, editor === draft);
      if (editor !== draft) return;
      if (changes === editor.changes) { showDefinition(item); return; }
      // Edits typed during the save belong to the next revision, including a newly created case's ID.
      editor.item = {...editor.item, id:item.id, revision:item.revision};
      editor.status = '';
    } catch (cause) {
      editor.status = cause instanceof Error ? cause.message : String(cause);
    } finally {
      editor.saving = false;
      if (options.editScope() === scope && editor === draft) paintDefinition();
    }
  }
  return {
    get viewing() { return !!viewedCase; },
    get editing() { return !!draft; },
    show: showDefinition,
    edit: editDefinition,
    hide: hideDefinition,
  };
}
