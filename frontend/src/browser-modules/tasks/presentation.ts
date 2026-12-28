import {lookup} from './client';
import {sshRestorePhases} from './ssh-restore';
import type {ControlResult, ControlRoute, Task, TransferRoute, TransportTask} from './model';

export function commandLeaseLabel(task: Task) {
  if (!task.lease_channel) return '';
  const label = {serial:'仅预约串口', adb:'ADB 命令会话', ssh:'SSH 命令会话'}[task.lease_channel];
  if (!label) return '';
  return [label, task.lease_generation && '#' + task.lease_generation, task.session_name].filter(Boolean).join(' ');
}

const stages = {...sshRestorePhases, 'checking-probe-settings':'检查探测设置', 'acquiring-console':'获取串口输入权限',
  'sending-slot-reset':'通过串口控制器发送复位', 'waiting-slot-boot':'复位已确认，等待原串口启动',
  'verifying-command':'分片发送并回读校验串口命令',
  'checking-shell':'确认 shell 提示符或自动登录', 'sending-probe':'发送探测命令',
  'waiting-probe-response':'等待探测命令完整响应', 'reading-probe-result':'解析探测结果',
  'applying-probe-result':'核对身份并保存结果', 'probe-finished':'探测结束',
  'checking-session-target':'核对当前板卡和会话目标', 'selecting-ssh-address':'选择板卡的 SSH 地址',
  'reading-ssh-address-from-console':'通过串口读取 IP 地址', 'found-ssh-address':'选定 SSH 地址',
  'reusing-ssh-session':'复用已有 SSH 会话', 'reading-ssh-settings':'读取 SSH 连接设置',
  'ssh-credentials-needed':'等待用户提供 SSH 凭据', 'authenticating-ssh-explicit':'使用本次填写的账号验证 SSH',
  'authenticating-ssh-saved':'使用已保存的账号验证 SSH', 'authenticating-ssh-default':'使用默认连接设置验证 SSH',
  'authenticating-ssh-key':'使用工位密钥验证 SSH',
  'opening-ssh-terminal':'打开 SSH 终端', 'listing-adb-usb':'枚举 ADB 连接（显示优先探测路径）',
  'matching-adb-board':'从 ADB 回读板卡序列号和启动编号', 'verified-adb-port':'确认 ADB 端口',
  'verified-moved-adb-port':'核实板卡已换到新 USB 端口', 'opening-adb-terminal':'打开 ADB 终端',
  'checking-adbd-over-serial':'通过串口检查板端 ADB 服务',
  'adb-serial-evidence-unavailable':'未取得板端 ADB 诊断证据',
  'adbd-running':'板端 adbd 正在运行', 'adbd-not-running':'板端 adbd 服务未运行',
  'adb-gadget-configured':'板端 USB 设备控制器已完成配置',
  'adb-gadget-detached':'板端 USB 设备控制器未连接',
  'adb-usb-transport-closed':'本次启动最近的 ADB USB 日志显示连接关闭',
  'restarting-adbd-over-serial':'通过串口请求重启板端 adbd',
  'adbd-restart-acknowledged':'板端已接受重启 adbd 请求',
  'adbd-restart-unconfirmed':'串口未确认重启结果，正在回查 USB',
  'waiting-adb-recovery':'等待原板卡的 ADB 连接',
  'session-ready':'终端会话已建立',
  'resolving-image-host':'解析镜像服务器', 'connecting-image-server':'连接镜像服务器',
  'checking-image-tls':'验证服务器证书', 'connecting-organization-tls':'连接组织镜像服务器',
  'waiting-image-response':'等待镜像服务器响应', 'following-image-redirect':'跟随镜像重定向',
  'reserving-image-cache':'预留镜像缓存', 'image-download':'接收镜像文件',
  'sealing-image-cache':'计算 SHA-256 并保存镜像', 'image-ready':'镜像已缓存',
  'checking-image-sha256':'校验镜像', 'expanding-image':'解压镜像', 'checking-payloads':'校验包内文件',
  'reading-payload-metadata':'读取基本信息', 'sealing-preview':'DeckLab 保存预览', 'reclaiming-image-cache':'回收镜像准备缓存',
  'image-preparation-ready':'镜像准备完成',
  'checking-board-control-target':'核对板卡和控制权限', 'preparing-board-controller':'准备控制器',
  'sending-board-control':'交付控制请求', 'board-controller-acknowledged':'收到控制器回执',
  'board-control-finished':'控制请求结束', 'recording-existing-usb-targets':'记录操作前的 USB 设备',
  'checking-usb-identity':'等待新 USB 连接并核对串口关联', 'reading-board-serial':'读取板载序列号',
  'slot-usb-observation-stopped':'已结束 USB 匹配',
  'board-usb-identity-verified':'已核对板卡的 USB 和串口',
  'preparing-batch-slot':'准备批量识别的槽位', 'finishing-batch-slot':'结束这个槽位',
  'committing-batch':'检查批内重复序列号', 'binding-batch-slot':'绑定板卡身份',
  'saving-batch-slot':'保存槽位接线', 'restoring-board-os':'正在复位并核对系统启动',
  'batch-finished':'批量识别结束',
  'creating-team-plan':'正在创建 TitanX 计划', 'verifying-team-plan':'正在核对 TitanX 计划、用例和板卡',
  'starting-team-plan':'正在请求 TitanX 启动计划', 'waiting-team-plan':'已启动，等待 TitanX 返回原计划结果',
  'reading-team-results':'正在读取 TitanX 各轮结果', 'team-test-completed':'TitanX 全部轮次通过',
  'team-test-incomplete':'TitanX 计划未通过，请核对逐轮结果', 'team-plan-not-started':'未启动 TitanX 计划',
  'team-plan-unconfirmed':'尚未确认 TitanX 原计划是否结束', 'team-plan-stopped':'TitanX 计划已取消或中断',
  'team-results-unconfirmed':'TitanX 计划已结束，轮次结果待核对',
  'board-test-round':'正在执行用例轮次', 'board-test-completed':'用例轮次已结束'};
export function phaseLabel(phase?: string, kind?: string) {
  if (kind === 'identify' && phase === 'sending-probe') return '正在分片发送探测命令并回读校验';
  if (kind === 'serial-command') {
    if (phase === 'sending-probe') return '发送串口命令';
    if (phase === 'waiting-probe-response') return '等待串口命令回执';
  }
  return lookup(stages, phase);
}
export function serialWaitLabel(received?: number) {
  if (received === undefined || !Number.isSafeInteger(received) || received < 0) return '';
  const t = (s: string) => window.DeckLabI18n?.translate(s) || s;
  const count = t('串口命令已写出，超时前收到 {bytes} 字节。').replace('{bytes}', String(received));
  return count + ' ' + t(received === 0 ? '板端执行结果未知，请检查主机串口和 USB 连接。' : '未收到完整退出回执，板端执行结果未知。');
}
const loginSources = {key:'DeckLab 工位密钥', saved:'DeckLab 本板已保存账号', profile:'DeckLab 默认配置', job:'TitanX 作业账号'};
export function sshLoginLabel(source?: string) {
  const label = lookup(loginSources, source);
  if (!label) return '';
  const t = (s: string) => window.DeckLabI18n?.translate(s) || s;
  return t('SSH 登录来源') + ' · ' + t(label);
}
const transferNames = {'file-upload':'上传文件', 'file-download':'下载文件', 'file-copy':'板间复制'};
export function fileTransferName(task: Task) {
  return lookup(transferNames, task.kind);
}
export function fileTransferRoute(record: TransferRoute) {
  const labels = { serial: '串口', adb: 'USB ADB', ssh: 'SSH' };
  return [record.channel || record.source_channel, record.destination_channel]
    .map(channel => lookup(labels, channel)).filter(Boolean)
    .map(label => window.DeckLabI18n?.translate(label) || label).join(' → ');
}
export function controlTransportLabel(control?: ControlRoute) {
  if (control?.transport === 'serial') return 'USB 串口';
  if (control?.transport === 'home-assistant' || control?.provider === 'home-assistant') return 'Home Assistant（网络）';
  return lookup({'serial-relay':'串口（Modbus）', 'serial-driver':'自制串口驱动', bmc:'BMC（网络）', redfish:'Redfish（网络）',
    external:'外置板控驱动', command:'控制机程序'}, control?.provider);
}

// Keep the instrument's sign, precision and exponent. The numeric unit in
// control is a bus address and must never be used as a measurement unit.
export function driverReceipt(task: {kind: string; state?: string; outcome?: string; result?: ControlResult}) {
  const result = task.result, control = result?.control;
  if (task.kind !== 'hardware-driver' || control?.provider !== 'serial-driver' || !control.driver_action) return {};
  // Use this dispatch's label even if the driver was renamed or removed.
  const action = control.driver_action, label = control.driver_action_label;
  const name = typeof label === 'string' && label.trim() === label && !label.includes('\uFFFD') &&
    /^[\p{L}\p{M}\p{N}\p{P}\p{S} ]{1,64}$/u.test(label) ? label : action;
  const reading = result?.reading;
  if (task.state !== 'completed' || task.outcome !== 'acknowledged' || result?.action !== 'driver' ||
      result.ok !== true || control.acknowledged !== true || result.control_result !== 'acknowledged' ||
      typeof reading?.value !== 'string' || reading.value.length > 48 || typeof reading.unit !== 'string' ||
      reading.unit.trim() !== reading.unit || !/^[\p{L}\p{M}\p{N}\p{P}\p{S} ]{1,16}$/u.test(reading.unit) ||
      !/^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/.test(reading.value) ||
      !Number.isFinite(Number(reading.value))) return {action, name};
  return {action, name, reading:reading.value + ' ' + reading.unit};
}
export function configuredControlRoute(providers?: string[]) {
  if (!Array.isArray(providers)) return '';
  return providers.map((provider, index) => {
    if (typeof provider !== 'string') return '';
    const label = provider === 'esphome-board' ? 'USB 串口' : controlTransportLabel({provider});
    return label ? (index ? '备用 ' : '') + label : '';
  }).filter(Boolean).join(' · ');
}
export function taskControlTransport(task: TransportTask) {
  const result = task.result || {}, control = result.control;
  const dispatched = ['issued', 'acknowledged', 'observed', 'verified'].includes(task.outcome || '') ||
    (task.outcome === 'unknown' && task.progress?.stages?.some(step => step.phase === 'sending-board-control'));
  const confirmed = control?.serial_written || control?.acknowledged || result.control_result === 'acknowledged';
  return dispatched || confirmed ? controlTransportLabel(control || {provider:result.provider}) : '';
}
const stageTransports = {
  'verifying-command':'串口', 'sending-probe':'串口', 'waiting-probe-response':'串口',
  'adbd-running':'串口', 'adbd-not-running':'串口', 'adb-gadget-detached':'串口', 'adb-gadget-configured':'串口',
  'adb-usb-transport-closed':'串口', 'adbd-restart-acknowledged':'串口', 'adbd-restart-unconfirmed':'串口',
  'authenticating-ssh-explicit':'SSH', 'authenticating-ssh-saved':'SSH', 'authenticating-ssh-key':'SSH',
  'authenticating-ssh-default':'SSH', 'opening-ssh-terminal':'SSH', 'reusing-ssh-session':'SSH',
  'verified-adb-port':'USB ADB', 'verified-moved-adb-port':'USB ADB', 'opening-adb-terminal':'USB ADB',
  'reading-board-serial':'USB Fastboot', 'board-usb-identity-verified':'USB Fastboot',
  'waiting-slot-boot':'USB 串口',
};
export function taskStageTransport(task: TransportTask, phase: string) {
  if (['sending-board-control', 'board-controller-acknowledged'].includes(phase)) return taskControlTransport(task);
  return lookup(stageTransports, phase);
}
export function taskTransportRoute(task: TransportTask) {
  const result = task.result || {};
  if (lookup(transferNames, task.kind)) {
    const transfer = task.progress?.transfer;
    if (transfer) return fileTransferRoute({source_channel:transfer.source?.started_at ? transfer.source.channel : '',
      destination_channel:transfer.destination?.started_at ? transfer.destination.channel : ''});
    return task.outcome === 'not-issued' ? '' : fileTransferRoute(result) || fileTransferRoute(task.progress || {});
  }
  const desktop = lookup({'rdp-usb':'RDP（USB）', 'rdp-network':'RDP（网络）',
    'vnc-usb':'WayVNC（USB）', 'vnc-network':'VNC（网络）', helper:'桌面辅助程序'}, result.desktop_route);
  if (desktop && task.outcome !== 'not-issued') return desktop;
  const coveredCommand = (receipt?: {state?: string}) => receipt &&
    (['issued','unknown','observed','verified'].includes(task.outcome || '') || receipt.state === 'exited')
    && !['checking', 'unavailable', 'auth-failed'].includes(receipt.state || '');
  const route = (task.progress?.stages || []).map(step => taskStageTransport(task, step.phase)).filter(Boolean);
  const setup = coveredCommand(result.ssh_enable_receipt) ? result.ssh_enable_receipt : undefined;
  const recorded = [
    taskControlTransport(task),
    setup ? setup.channel === 'station' ? '本工位' : setup.channel === 'adb' ? 'USB ADB' : '串口' : '',
    setup?.key_status === 'verified' || setup?.key_status === 'verification-failed' ? 'SSH' : '',
    coveredCommand(result.adb_receipt) || (result.sid && task.kind === 'adb-connect') ? 'USB ADB' : '',
    coveredCommand(result.ssh_receipt) || (result.sid && task.kind === 'ssh-connect') ? 'SSH' : '',
    coveredCommand(result.serial_receipt) ? '串口' : '',
    task.flash_targets?.length && ['issued', 'acknowledged', 'observed', 'verified'].includes(task.outcome || '')
      && ['flash', 'ram-boot', 'flash-inspect', 'flash-preview'].includes(task.kind) ? 'USB Fastboot' : '',
  ];
  for (const label of recorded) if (label && !route.includes(label)) route.push(label);
  return route.filter((label, index) => index === 0 || label !== route[index - 1])
    .map(label => window.DeckLabI18n?.translate(label) || label).join(' → ');
}
export function desktopActionLabel(task: {kind: string; result?: {action?: string}}) {
  return task.kind === 'desktop-input' && task.result?.action === 'clipboard' ? '写入桌面剪贴板' : '';
}

const taskNames = {
  'desktop-input':'桌面输入', identify:'识别设备', 'serial-rescue':'重新连接串口',
  'ssh-enable':'启用 SSH', 'ssh-connect':'建立 SSH', 'ssh-command':'SSH 命令', 'serial-command':'串口命令', 'command-session':'命令会话',
  'board-test':'板卡用例', 'team-plan':'TitanX 用例', 'adb-command':'ADB 命令', 'adb-connect':'建立 ADB 终端',
  'image-download':'下载刷机镜像', 'image-prepare':'准备刷机镜像',
  'hardware-power-on':'硬件上电', 'hardware-power-off':'硬件断电', 'hardware-wake':'硬件唤醒',
  'hardware-reset':'硬件复位', 'hardware-enter-download':'进入下载模式', 'hardware-flash':'外部刷机', 'hardware-driver':'驱动动作',
  flash:'刷机', 'flash-inspect':'刷机预检', 'flash-preview':'预览刷写范围', 'ram-boot':'内存启动',
};
export function taskName(task: {kind: string; result?: {action?: string; operation?: string; ssh_enable_receipt?: {key_action?: string}}}) {
  if (task.result?.operation === 'identify-batch') return '批量识别';
  if (task.result?.ssh_enable_receipt?.key_action === 'install') return '配置 SSH 免密登录';
  if (task.result?.ssh_enable_receipt?.key_action === 'remove') return '移除 SSH 公钥';
  if (task.result?.ssh_enable_receipt?.key_action === 'preference') return '保存免密登录自动恢复设置';
  return lookup(transferNames, task.kind) || desktopActionLabel(task) || lookup(taskNames, task.kind) || task.kind;
}
