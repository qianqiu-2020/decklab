/* Station diagnostics can read the Web and collector independently. */
import {time, addTo, translate, known, sideError, type Report, type Section} from './report-model';

interface WebHealth {
  version?: string;
  listeners?: {http_port?: number; https?: {state?: string; port?: number; certificate?: string; phase?: string;
    certificate_status?: string; certificate_expires?: number; pending_listeners?: number}};
}
interface CollectorHealth {
  version?: string;
  started?: number;
  online?: number;
  pending?: number;
  offline?: number;
  logging_ok?: boolean;
  input_audit_issue?: string;
  storage?: {free?: number; total?: number};
  log_errors?: unknown[];
}
interface ManagementDiagnostic {
  id: string;
  provider: string;
  state: string;
  checked_at?: number;
}
const managementStates = {
  pending: '等待首次检查',
  verified: '身份已核实',
  'mapping-verified': '管理记录已匹配',
  'identity-unverified': '目标身份无法核实',
  'processor-absent': '控制器报告处理器缺失，无法核实身份',
  'certificate-unverified': '控制器证书无法验证',
  'read-failed': '无法读取控制器',
};

export async function load(
  request: <T>(url: string) => Promise<T>,
  origin: string,
  formatBytes: (bytes: number) => string,
): Promise<Report> {
  const results = await Promise.allSettled([
    request<WebHealth>('/healthz'), request<CollectorHealth>('/api/health'),
    request<{management?: ManagementDiagnostic[]}>('/api/diagnostics'),
  ]);
  const web = results[0].status === 'fulfilled' ? results[0].value || {} : {};
  const collector = results[1].status === 'fulfilled' ? results[1].value || {} : {};
  const storage = collector.storage || {};
  const listeners = web.listeners || {}, https = listeners.https || {};
  const sections: Section[] = [], section = addTo(sections);
  const size = (value?: number) => value != null && Number.isFinite(value) ? formatBytes(value) : '';
  section('网页服务', [['当前版本', web.version], ['访问地址', origin],
    ['HTTP 监听端口', listeners.http_port],
    ['内置 HTTPS', known({disabled:'未启用', active:'监听中', failed:'启动失败'}, https.state)],
    ['HTTPS 端口', https.port || null],
    ['等待重试的 HTTPS 地址数', https.pending_listeners || null],
    ['证书来源', known({'decklab-local':'DeckLab 本地证书', provided:'指定的证书',
      'center-issued':'由已注册的中心签发'}, https.certificate)],
    ['中心证书状态', known({active:'已启用', checking:'正在检查中心',
      'not-enrolled':'等待工位注册', 'registration-refused':'中心拒绝工位凭据',
      'address-not-assigned':'中心尚未授权工位地址', 'issuer-unavailable':'中心未启用签发',
      'registration-changed':'工位注册已变更', retrying:'将重试证书申请'}, https.certificate_status)],
    ['证书到期时间', time(https.certificate_expires)],
    ['失败阶段', known({configuration:'读取 HTTPS 配置', bind:'绑定端口', certificate:'加载或签发证书'}, https.phase)],
    ['读取失败', sideError(results[0])]]);
  section('采集与归档', [['当前版本', collector.version], ['启动时间', time(collector.started)],
    ['在线设备', collector.online], ['待识别串口', collector.pending], ['历史设备', collector.offline],
    ['串口日志写入', collector.logging_ok == null ? '' : translate(collector.logging_ok ? '正常' : '有写入错误'),
      collector.logging_ok === false ? 'error' : undefined],
    ['终端输入审计', collector.input_audit_issue === 'directory-permissions' ? translate('目录权限过宽，已阻止输入') :
      collector.input_audit_issue === 'directory-unavailable' ? translate('无法访问审计目录') : '', 'error'],
    ['日志磁盘剩余', size(storage.free)], ['日志磁盘容量', size(storage.total)],
    ['日志错误数', Array.isArray(collector.log_errors) ? collector.log_errors.length : ''],
    ['读取失败', sideError(results[1])]]);
  if (results[2].status === 'fulfilled') {
    const targets = results[2].value?.management;
    if (Array.isArray(targets)) {
      section('管理控制器', targets.map(target => [
        (target.provider === 'redfish' ? 'Redfish' : 'BMC') + ' · ' + target.id,
        [known(managementStates, target.state), time(target.checked_at)].filter(Boolean).join(' · '),
      ]));
    }
  } else {
    section('管理控制器', [['读取失败', sideError(results[2])]]);
  }
  return {sections};
}
