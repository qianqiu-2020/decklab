/* Station diagnostics can read the Web and collector independently. */
namespace DeckLabStationDiagnostics {
  interface WebHealth {
    version?: string;
    backend_transport?: string;
    listeners?: {http_port?: number; https?: {state?: string; port?: number; certificate?: string; phase?: string}};
  }
  interface CollectorHealth {
    version?: string;
    started?: number;
    online?: number;
    pending?: number;
    offline?: number;
    logging_ok?: boolean;
    storage?: {free?: number; total?: number};
    log_errors?: unknown[];
  }
  export async function load(
    request: <T>(url: string) => Promise<T>,
    origin: string,
    formatBytes: (bytes: number) => string,
  ): Promise<deckLabDiagnosticReport.Report> {
    const results = await Promise.allSettled([
      request<WebHealth>('/healthz'), request<CollectorHealth>('/api/health'),
    ]);
    const web = results[0].status === 'fulfilled' ? results[0].value || {} : {};
    const collector = results[1].status === 'fulfilled' ? results[1].value || {} : {};
    const storage = collector.storage || {};
    const listeners = web.listeners || {}, https = listeners.https || {};
    const {time, addTo, translate, known, sideError} = deckLabDiagnosticReport;
    const sections: deckLabDiagnosticReport.Section[] = [], section = addTo(sections);
    const size = (value?: number) => value != null && Number.isFinite(value) ? formatBytes(value) : '';
    section('网页服务', [['当前版本', web.version], ['访问地址', origin],
      ['硬件连接', known({local:'本机采集器', https:'远程硬件后端'}, web.backend_transport)],
      ['HTTP 监听端口', listeners.http_port],
      ['内置 HTTPS', known({disabled:'未启用', active:'监听中', failed:'启动失败'}, https.state)],
      ['HTTPS 端口', https.port || null],
      ['证书来源', known({'decklab-local':'DeckLab 本地证书', provided:'指定的证书'}, https.certificate)],
      ['失败阶段', known({configuration:'读取 HTTPS 配置', bind:'绑定端口', certificate:'加载或签发证书'}, https.phase)],
      ['读取失败', sideError(results[0])]]);
    section('采集与归档', [['当前版本', collector.version], ['启动时间', time(collector.started)],
      ['在线设备', collector.online], ['待识别串口', collector.pending], ['历史设备', collector.offline],
      ['日志写入', collector.logging_ok == null ? '' : translate(collector.logging_ok ? '正常' : '有写入错误')],
      ['日志磁盘剩余', size(storage.free)], ['日志磁盘容量', size(storage.total)],
      ['日志错误数', Array.isArray(collector.log_errors) ? collector.log_errors.length : ''],
      ['读取失败', sideError(results[1])]]);
    return {sections};
  }
}
