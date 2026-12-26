'use strict';
require('../tools/prepare_frontend');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const source = fs.readFileSync(path.join(__dirname, '..', 'static/i18n.js'), 'utf8');

function fixture(saved, browser = 'en-US') {
  let observe, observers = 0, patterns = 0;
  function element(id, ignored = false) {
    return {nodeType: 1, childNodes: [], attributes: {}, value: '',
      closest() { return ignored ? this : null; },
      getAttribute(name) { return this.attributes[name] ?? null; },
      setAttribute(name, value) { this.attributes[name] = value; },
      addEventListener() {}};
  }
  const root = element('html');
  const select = element('language-select', true);
  const button = element('button');
  const terminal = element('terminal', true);
  const command = element('command', true);
  const label = element('label', true);
  const content = element('bc-content', true);
  function text(parent, value) {
    const node = {nodeType: 3, nodeValue: value, parentElement: parent};
    parent.childNodes.push(node); return node;
  }
  const heading = text(button, '占用输入');
  const output = text(terminal, '启动 在线 设备');
  const commandText = text(command, 'echo 在线');
  const labelText = text(label, '设备');
  const diffText = text(content, '启动 timeout');
  button.attributes.title = '可选占用串口输入，其他人仍可查看输出';
  root.childNodes.push(select, button, terminal, command, label, content);
  const storage = new Map(saved ? [['decklab-language', saved]] : []);
  const sandbox = {navigator: {language: browser},
    localStorage: {getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value)},
    document: {documentElement: root, querySelectorAll: () => [select]},
    CustomEvent: class {}, dispatchEvent() {},
    RegExp: class extends RegExp {constructor(...args) { super(...args); patterns++; }},
    MutationObserver: class {constructor(fn) { observe = fn; } observe() { observers++; }}};
  sandbox.window = sandbox;
  vm.runInNewContext(source, sandbox);
  return {api: sandbox.DeckLabI18n, heading, button, output, commandText, labelText, diffText,
    root, select, storage, usage: () => [observers, patterns],
    insert: node => observe([{type: 'childList', target: root, addedNodes: [node]}]),
    mutate: node => observe([{type: 'characterData', target: node}])};
}

const zh = fixture(null, 'zh-CN');
zh.api.setDefaultLocale('zh-CN');
assert.equal(zh.api.translate('占用输入'), '占用输入');
assert.deepEqual(zh.usage(), [0, 0], 'native-language pages do not watch mutations or compile the dictionary');
zh.heading.nodeValue = '释放输入';
zh.api.setDefaultLocale('en');
assert.equal(zh.heading.nodeValue, 'Release input', 'first translation uses current text');
assert.equal(zh.button.attributes.title, 'Reserve serial input; others can still view output');
const detached = zh.root.childNodes.splice(1, 1)[0];
zh.api.setLocale('zh-CN');
zh.root.childNodes.push(detached);
zh.insert(detached);
assert.equal(zh.heading.nodeValue, '释放输入');
assert.equal(zh.button.attributes.title, '可选占用串口输入，其他人仍可查看输出');
zh.api.setLocale('en');
assert.equal(zh.heading.nodeValue, 'Release input');
assert.deepEqual(zh.usage(), [1, 1], 'switches share one watcher and one expression');

const h = fixture(null, 'en-US');
assert.equal(h.api.translate('共 12 条命令 · 成功 9 · 失败 1 · 取消 1 · 结果未知 1 · 已归还'),
  '12 commands · Succeeded 9 · Failed 1 · Cancelled 1 · Unknown 1 · Released');
assert.equal(h.api.translate('共 1 条命令 · 成功 0 · 待确认恢复'), '1 command · Succeeded 0 · Recovery required');
assert.equal(h.heading.nodeValue, 'Reserve input');
assert.equal(h.root.lang, 'en');
assert.equal(h.select.value, 'en');
assert.equal(h.button.attributes.title, 'Reserve serial input; others can still view output');
h.api.setDefaultLocale('zh-CN');
assert.equal(h.heading.nodeValue, '占用输入');
assert.equal(h.storage.has('decklab-language'), false, 'host defaults are not personal preferences');
h.api.setLocale('en');
h.api.setDefaultLocale('zh-CN');
assert.equal(h.heading.nodeValue, 'Reserve input', 'explicit browser preference wins');
h.heading.nodeValue = '释放输入';
h.mutate(h.heading);
assert.equal(h.heading.nodeValue, 'Release input', 'dynamic ownership text is translated');
h.api.setLocale('zh-CN');
assert.equal(h.heading.nodeValue, '释放输入', 'reverse switch restores the source string');
assert.equal(h.output.nodeValue, '启动 在线 设备');
assert.equal(h.commandText.nodeValue, 'echo 在线');
assert.equal(h.labelText.nodeValue, '设备');
assert.equal(h.diffText.nodeValue, '启动 timeout');
assert.equal(fixture('en', 'zh-CN').api.locale, 'en');
const english = fixture('en').api;
assert.equal(english.translate('制卡写入可能不完整。请勿使用该介质，先在刷机记录中核对原任务。（诊断 aabbcc123456）'),
  'The write may be incomplete. Do not use this media. Check the original task in Flash history. (Diagnostic aabbcc123456)');
assert.equal(english.translate('制卡回读校验未通过。请勿使用此介质启动或量产。'),
  'Readback failed. Do not boot or install from this media.');
assert.equal(english.translate('补打通用托盘 · 1 件'), 'Print a universal tray · 1 part');
assert.match(english.translate('仅供静置试装。左前弹扣只锁抽屉，板卡未固定。'), /stationary fit checks.*holds the drawer.*board rests loose/);
assert.match(english.translate('K1 样板未装散热器。模型中短铜柱约 6 mm，长铜柱约 13 mm。尺寸未经实测，请以实物为准。'),
  /no heatsink.*6 mm below and 13 mm above.*have not been measured/);
assert.equal(english.translate('当前目标'), 'Current target');
assert.equal(english.translate('输入前截图 1'), 'Pre-input screenshot 1');
assert.equal(english.translate('第 8 次输入前'), 'Before input 8');
assert.equal(english.translate('第 9 次输入'), 'Input 9');
assert.equal(english.translate('第 9 次输入前为调低画面'), 'Lowered position before input 9');
assert.match(english.translate('此页面不支持仅通过网络槽位进入下载。请接上日志串口。'), /This page.*network slot/);
assert.match(english.translate('无法确认原接线。请重新选择地址、控制器和槽位。'), /address, controller and slot/);
assert.match(english.translate('下载任务已结束，请查看原任务。'), /original task/);
assert.equal(english.translate('查看待识别串口'), 'View unidentified serial ports');
assert.match(english.translate('打开管理接线查看批量识别'), /batch identification/);
const missingPort = '这块板卡还没有已核实的刷机 USB 口。请先接上日志串口。';
assert.match(english.translate(missingPort + 'ESPHome 槽位 0：在设备列表选择这块板的待识别串口，点击“绑定控制槽位”，在“USB 串口接线”中选择控制器和槽位，再点击“进入下载模式并识别”。'),
  /Connect its serial console first.*ESPHome slot 0.*unidentified serial port.*USB serial wiring/);
assert.match(english.translate(missingPort + 'Home Assistant 槽位 3：请在“管理接线”中用“批量识别”核对这个槽位。'),
  /Home Assistant Slot 3.*batch identification/);
assert.equal(english.translate('上次是'), 'Previously');
assert.match(english.translate('请重新识别串口以核对板号'), /verify the board serial/);
assert.match(english.translate('注册库响应慢，暂时无法写入，请等待恢复'), /registry is slow/);
assert.match(english.translate('请重新选择原控制器并读取槽位，核对后才能补存。'), /original controller/);
assert.match(english.translate('无法核对原槽位和板号，不能补存。'), /board serial number/);
assert.equal(fixture('invalid', 'en-US').api.locale, 'en');
assert.equal(h.api.translate('未知文本'), '未知文本');
h.api.setLocale('en');
assert.equal(h.api.translate('载荷 513 字节，扇区尾部补零 511 字节'),
  'Payload 513 bytes; sector tail zero padding: 511 bytes');
assert.equal(h.api.translate('写入范围 SHA-256 · 载荷 SHA-256: abc'),
  'Written-range SHA-256 · Payload SHA-256: abc');
assert.equal(h.api.translate('写入结果未知或可能部分完成'), 'Write outcome unknown or possibly partial');
assert.equal(h.api.translate('串口主动探测失败：等待板子完整响应超时'),
  'Serial round-trip probe failed: Timed out waiting for a complete board response');
for (const [message, expected] of [
  ['当前探测模式未启用 Linux 终端尺寸同步', 'Linux terminal size synchronization is disabled in the current probe mode'],
  ['无法读取已保存 SSH 配置，请检查服务端存储', 'Could not read the saved SSH configuration; check server storage'],
  ['设备尚未识别，SSH 凭据仅用于本次连接', 'The board is unidentified; these SSH credentials are used only for this connection'],
  ['SSH 已连接，但服务端凭据存储不可用', 'SSH connected, but server credential storage is unavailable'],
  ['SSH 已连接，但凭据保存失败，请检查服务端存储', 'SSH connected, but credentials could not be saved; check server storage'],
  ['SSH 已连接，但已保存配置或设备身份已变化，本次凭据未保存', 'SSH connected, but the saved configuration or board identity changed; these credentials were not saved'],
]) assert.equal(h.api.translate(message), expected);
for (const [message, expected] of [
  ['发送前的检查未通过，没有向控制器发出请求。', 'The preflight check failed. No request was sent to the controller.'],
  ['核对原板是否在线或被占用', 'Check whether the original board is online or in use'],
  ['枚举 ADB 连接（显示优先探测路径）', 'Listing ADB connections (preferred probe path shown)'],
  ['最近核实的 USB 路径 2-1.3 已枚举 ADB 接口，但没有在线调试连接。请在板端串口检查 systemctl status adbd。',
    'Last verified USB path 2-1.3 has an ADB interface but no online connection. Run systemctl status adbd on the board’s serial console.'],
  ['还没有看到这块板卡的 USB 调试连接（已登记的 USB 路径 2-1）。请等待板端 adbd 启动后重试，或核对 USB 接线。',
    'No USB debugging connection for this board yet (Registered USB path 2-1). Wait for adbd to start on the board or check the USB cable.'],
  ['最近核实的 USB 路径 2-3.2 的调试连接离线', 'Last verified USB path 2-3.2 is offline for USB debugging'],
  ['同一 USB 端口报告了多个在线 ADB 连接，请核对控制机的 adb devices -l。',
    'Multiple ADB connections are online at one USB port. Check adb devices -l on the host.'],
  ['控制器检查与诊断码矛盾，无法确认是否发出控制请求。',
    'The controller check conflicts with the diagnosis code. It is unclear whether the control request was sent.'],
  ['没有发出控制请求', 'Control request not sent'],
  ['该槽位的板卡仍被控制任务占用，未发送控制请求', 'A control task is still using the board in this slot. No control request was sent.'],
  ['已换板并绑定', 'Replaced board and bound'],
  ['身份已绑定，保存结果尚未记录', 'Identity bound; save result not recorded'],
  ['已复位', 'Reset'], ['复位已取消', 'Reset cancelled'],
  ['原板卡仍在另一处在线', 'The previous board is still online elsewhere'],
  ['串口连接代次无效', 'The serial connection generation is invalid'],
  ['槽位的刷机资源被其他任务占用', 'Another task holds this slot’s flash resources'],
  ['计划 2 个槽位 · 绑定 1 · 换板 0 · 跳过 1 · 失败 0 · 冲突 0 · 未运行 1',
    'Planned 2 slots · Bound 1 · Replacements 0 · Skipped 1 · Failed 0 · Conflicts 0 · Not run 1'],
  ['确认按槽位顺序逐个复位，让所选板卡进入下载模式？',
    'Reset the selected boards one at a time in slot order to enter download mode?'],
  ['第一遍逐个识别，不保存。第二遍每个槽位绑定成功后立即保存该槽位。',
    'The first pass identifies each board without saving. The second pass saves each slot as soon as its board is bound.'],
  ['已复位，正在等待系统启动', 'Reset sent. Waiting for the OS to boot'],
  ['已复位，已看到 Linux 启动信息', 'Reset sent. Linux boot messages seen'],
  ['已复位，未看到系统启动（等待超时）', 'Reset sent. Timed out waiting for boot messages'],
  ['已复位（未核对系统启动）', 'Reset sent (boot unverified)'],
  ['计划 2 个槽位 · 绑定 2 · 换板 0 · 跳过 0 · 失败 0 · 冲突 0 · 未运行 0 · 复位未核对 1',
    'Planned 2 slots · Bound 2 · Replacements 0 · Skipped 0 · Failed 0 · Conflicts 0 · Not run 0 · Boot unverified 1'],
  ['身份已绑定，保存结果未记录', 'Identity bound; save result not recorded'],
  ['配置已保存，正在核对平台上的板卡。', 'Settings saved. Checking boards on TitanX.'],
  ['已保存暂停设置，档案和历史已保留。', 'Pause setting saved. Profiles and history were kept.'],
  ['用时 12 秒。', 'Elapsed 12 s。'],
]) assert.equal(h.api.translate(message), expected);
console.log('ok - UI language defaults, live switching, persistence and raw-content isolation');
