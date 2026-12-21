import type {Case} from './local-definition';
import type {VisualCase} from './visual-runs';
import type {Draft} from './team-author-model';

export type Template = Pick<Draft,'name'|'steps'|'mode'|'prerequisite'> & {script?:string};

// Keep the preparation visible in both engines. This is descriptive text,
// never a source of login credentials or permission to control a session.
function preparation(item:VisualCase) {
  const session = item.session === 'setup' ? 'GNOME 首次设置向导可见，尚未完成设置。'
    : item.session === 'login' ? 'GNOME 登录测试环境，使用独立的测试账号和受保护的口令输入。'
      : '已登录测试桌面，可以查看远程画面。';
  const constraints = [
    item.requirement,
    item.fixture && '使用样例 ' + item.fixture + '，{sample} 表示该文件在测试桌面的完整路径。',
    item.camera_test_card && '相机须只对准专用测试卡。',
    item.desktop === 'observe' && '只观察，不发送输入。',
  ].filter(Boolean);
  const label = !item.custom && /^GUI-\d+$/.test(item.id) ? 'DeckLab ' + item.id + ' · ' : '';
  return label + [session,...constraints].join(' ');
}

// Only offer editable content. Keep usernames, credentials, input grants,
// generated wrapper scripts and previous run results out of the definition.
export function templates(local:Case[], visual:VisualCase[]):Template[] {
  const choices:Template[] = [];
  for (const item of local) {
    if (item.kind === 'shell') {
      // A complete script belongs to the separate, unsent verification
      // draft. Never put its body in the definition or the AI prompt.
      if (!item.commands?.length && item.script?.trim()) {
        const mode=item.target || 'board';
        const steps=item.step_pairs?.length ? item.step_pairs.map(s=>({command:s.command || '',expected:s.expected || ''})) :
          [{command:item.name,expected:'退出码为 0'}];
        choices.push({name:item.name,mode,steps,prerequisite:item.prerequisite || '',script:item.script});
        continue;
      }
      // Never use the generated wrapper when structured steps are present.
      const commands = item.commands || [];
      if (!commands.length) continue;
      choices.push({name:item.name,mode:'board',prerequisite:item.prerequisite || '板端可执行 Shell 命令。',steps:commands.map(pair => ({
        command:pair.command || '',
        expected:pair.expected ? '退出码为 0，串口输出包含「' + pair.expected + '」' : '退出码为 0',
      }))});
    } else if (item.step_pairs?.length) {
      choices.push({name:item.name,mode:'pc',prerequisite:item.description || '',steps:item.step_pairs.map(({command,expected}) =>
        ({command:command || '',expected:expected || ''}))});
    }
  }
  for (const item of visual) {
    const steps = item.step_pairs?.length ? item.step_pairs : [{command:item.steps,expected:item.assertion}];
    choices.push({name:item.title,mode:'ai_visual',prerequisite:preparation(item),steps:steps.map(({command,expected}) => ({command,expected}))});
  }
  return choices;
}
