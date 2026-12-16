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
}
export interface Case extends Draft {
  id: string;
  name: string;
  kind: string;
  description?: string;
  steps?: string[];
  step_pairs?: CaseStep[];
  mechanisms?: string[];
}

interface SaveFields {
  name: string;
  timeout: number;
  commands: Command[];
  id?: string;
  revision?: number;
}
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
  changes: number;
  saving: boolean;
  status: string;
}

function DefinitionView({item,serialOnly}: {item: Case; serialOnly:boolean}) {
  const shell = item.kind === 'shell';
  return h('div', {id:'board-tests-definition-view'},
    h('p', {id:'board-tests-case-rules', class:'log-note', hidden:!shell},
      shell && (serialOnly ? '在当前串口用户下依次执行，整轮超时 ' : '以 root 依次执行，每轮超时 ')+item.timeout+' 秒。退出码须为 0，并核对已配置的串口输出。'),
    shell || item.step_pairs ? h(Steps, {id:'board-tests-case-steps', shell,
      items:shell ? item.commands?.length ? item.commands : [{command:item.script}] : item.step_pairs || []})
      : h('ol', {id:'board-tests-case-steps'}, item.steps?.map((step, index) => h('li', {key:index}, step))),
    h('details', {class:'case-extras', hidden:!item.script},
      h('summary', {id:'board-tests-trigger-title'}, shell ? '查看完整 Shell 脚本' : '查看板端命令'),
      h('pre', {id:'board-tests-case-script', 'data-i18n-ignore':''}, item.script)),
    h('details', {id:'board-tests-mechanisms', hidden:!item.mechanisms?.length},
      h('summary', null, '查看判定依据和超时限制'), h('ul', {id:'board-tests-case-mechanisms'},
        item.mechanisms?.map((detail, index) => h('li', {key:index}, detail)))));
}

interface CaseFormProps {
  serialOnly:boolean;
  editor: CaseEditor;
  add(): void;
  remove(command: CommandDraft): void;
  submit(form: HTMLFormElement): void;
}
function CaseForm({editor, serialOnly, add, remove, submit}: CaseFormProps) {
  const {item, commands} = editor;
  return h('form', {id:'board-tests-case-form', onInput:() => {editor.changes++;},
    onSubmit:(event: FormSubmit) => {event.preventDefault(); submit(event.currentTarget);}},
    h('div', {class:'board-tests-editor-fields'},
      h('label', {class:'ft-field'}, '用例名称',
        h('input', {id:'board-tests-case-name', name:'name', defaultValue:item.name || '', maxLength:80, required:true})),
      h('label', {class:'ft-field'}, '每轮超时（秒）',
        h('input', {id:'board-tests-case-timeout', name:'timeout', type:'number', min:1, max:180,
          defaultValue:String(item.timeout || 60), required:true}))),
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
    h('div', {class:'case-save-actions'},
      h('button', {id:'board-tests-add-command', type:'button', disabled:commands.length >= 16, onClick:add}, '添加命令'),
      h('button', {id:'board-tests-save-case', class:'pri', type:'submit', disabled:editor.saving}, '保存 Shell 用例'),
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
          ? (editor.item.id ? '编辑 Shell 用例' : '新建 Shell 用例') : '步骤与预期'),
        h('div', {class:'board-tests-log-actions'},
          h('button', {id:'board-tests-edit-case', type:'button', hidden:!!editor || viewedCase?.kind !== 'shell',
            onClick:() => {if (viewedCase) editDefinition(viewedCase);}}, '编辑用例'),
          h('button', {id:'board-tests-hide-case', type:'button', onClick:() => {
            const selected = editor && options.selected();
            if (selected) showDefinition(selected);
            else hideDefinition();
          }}, editor ? '取消编辑' : '收起步骤'))),
      editor ? h(CaseForm, {key:definitionKey, editor, serialOnly:options.serialOnly(),
        add:() => {
          if (editor !== draft || editor.commands.length >= 16) return;
          editor.commands.push({key:++nextCommandKey});
          editor.changes++;
          paintDefinition();
          host.querySelector<HTMLTextAreaElement>('.board-tests-command:last-child textarea')?.focus();
        },
        remove:command => {
          if (editor !== draft || editor.commands.length <= 1) return;
          editor.commands = editor.commands.filter(step => step !== command);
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
    const steps = item.commands?.length ? item.commands : [{command:item.script}];
    draft = {item, commands:steps.map(step => ({...step, key:++nextCommandKey})), changes:0, saving:false, status:''};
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
  async function saveDefinition(editor: CaseEditor, form: HTMLFormElement) {
    const scope = options.editScope();
    if (editor !== draft || editor.saving || scope === null || !form.reportValidity()) return;
    const changes = editor.changes;
    const data = new FormData(form);
    const expected = data.getAll('expected');
    const commands = data.getAll('command').map((command, index) => ({command:String(command), expected:String(expected[index] || '')}));
    const {id, revision} = editor.item;
    const payload = {name:String(data.get('name')), timeout:Number(data.get('timeout')), commands, ...(id && {id, revision})};
    editor.saving = true;
    editor.status = '正在保存用例…';
    paintDefinition();
    try {
      const item = await options.save(payload);
      if (options.editScope() !== scope) return;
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
