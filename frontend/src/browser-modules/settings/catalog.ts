export type SettingPart = readonly [name: string, fields: readonly string[], collapsed?: boolean, documents?: readonly string[]];
export type SettingGroup = readonly [id: string, title: string, sections: readonly SettingPart[]];
export const groups: SettingGroup[] = [
  ['access', '访问与共享', [
    ['网页登录', ['PORT', 'BIND', 'PUBLIC_ORIGIN', 'AUTH_TOKEN', 'UI_LANGUAGE', 'SHARE_SECONDS']],
    ['团队用例（TitanX）', ['TEAM_CATALOGUE_URL', 'TEAM_CATALOGUE_TOKEN']],
    ['AI 接入（MCP）', ['MCP_ENABLED']],
    ['HTTPS 证书', ['HTTPS_CERT_MODE', 'HTTPS_PORT', 'HTTPS_LISTEN_ADDRESSES', 'HTTPS_CERT', 'HTTPS_KEY'], true],
    ['高级访问设置', ['TRUST_LOOPBACK', 'MCP_PYTHON', 'MCP_ALLOWED_HOSTS', 'AGENT_TOKENS_FILE'], true, ['agent_tokens']]
  ]],
  ['serial', '串口与登录', [
    ['串口连接', ['BAUD', 'DATA_BITS', 'PARITY', 'STOP_BITS', 'FLOW_CONTROL', 'NEWLINE']],
    ['设备识别', ['PROBE', 'AUTO_CONFIGURE_SSH', 'PROBE_COMMAND']],
    ['登录默认值', ['SSH_USER', 'SSH_PASSWORD', 'CONSOLE_USER', 'CONSOLE_PASSWORD'], true]
  ]],
  ['flash', '刷机与接线', [
    ['组织镜像', ['IMAGE_INTERNAL_BROWSE', 'IMAGE_INTERNAL_DOWNLOAD']],
    ['下载模式 USB', ['FLASH_K3_USB_SPEED']],
    ['高级刷机设置', ['HARDWARE', 'FLASH', 'FLASH_EXECUTOR', 'FLASH_LOADERS', 'FLASH_USB2_PORTS', 'RESCUE_BIN'], true, ['hardware', 'flash']]
  ]],
  ['storage', '日志与文件', [
    ['日志保留', ['LOG_RETENTION_DAYS', 'LOG_RETENTION_KEEP_MARKED', 'DISK_MIN_FREE_MB', 'DISK_MIN_FREE_PERCENT']],
    ['传输与会话限额', ['TRANSFER_MAX_FILES', 'TRANSFER_MAX_FILE_BYTES', 'TRANSFER_MAX_TOTAL_BYTES', 'TRANSFER_MIN_FREE_BYTES', 'TRANSFER_IDLE_SECONDS', 'TRANSFER_RETENTION_SECONDS', 'SCROLLBACK', 'SSH_LIMIT', 'SSH_IDLE'], true]
  ]],
  ['advanced', '高级', [
    ['节点间连接', ['BACKEND_URL', 'BACKEND_TOKEN', 'BACKEND_CA', 'BACKEND_BIND', 'BACKEND_PORT', 'BACKEND_CERT', 'BACKEND_KEY'], true],
    ['服务路径', ['BASE', 'STATIC', 'SOCKET', 'HANDOFF', 'BY_PATH'], true],
    ['板卡配置与图形接入', ['PROFILES', 'DESKTOP'], true, ['profiles', 'desktop']]
  ]]
];
export const labels: Record<string, string> = {
  PUBLIC_ORIGIN: '工位对外地址',
  IMAGE_INTERNAL_BROWSE: '组织 Nexus 地址', IMAGE_INTERNAL_DOWNLOAD: '自定义下载地址（可选）',
  TEAM_CATALOGUE_URL: '平台 HTTPS 地址', TEAM_CATALOGUE_TOKEN: '平台访问令牌',
  DESKTOP: '图形接入配置文件',
  BACKEND_URL: '后端 HTTPS 地址', BACKEND_TOKEN: '节点间访问密钥', BACKEND_CA: '后端 CA 证书文件',
  BACKEND_BIND: '后端监听地址', BACKEND_PORT: '后端监听端口', BACKEND_CERT: '后端 TLS 证书文件', BACKEND_KEY: '后端 TLS 私钥文件',
  FLASH_K3_USB_SPEED: 'K3 下载模式 USB 速度',
  FLASH_USB2_PORTS: 'K3 使用 USB 2.0 的刷机端口（填写 USB 路径，多个用逗号分隔）',
  FLASH_LOADERS: '预备刷机环境清单',
  UI_LANGUAGE: '默认界面语言', SCROLLBACK: '实时输出缓存', SSH_LIMIT: '每设备终端会话上限', SSH_IDLE: '终端会话空闲超时（秒）', SHARE_SECONDS: '网页分享有效期（秒）',
  PORT: '监听端口', HTTPS_PORT: '内置 HTTPS 端口', BIND: '监听地址', AUTH_TOKEN: '主访问密码', TRUST_LOOPBACK: '信任本机访问（Windows）',
  HTTPS_CERT_MODE: '证书来源', HTTPS_CERT: '证书链文件', HTTPS_KEY: '私钥文件',
  HTTPS_LISTEN_ADDRESSES: 'HTTPS 监听地址',
  MCP_ENABLED: '启用服务端 MCP', MCP_PYTHON: 'MCP Python（留空使用内置运行时）', MCP_ALLOWED_HOSTS: 'MCP 代理域名（逗号分隔）',
  BAUD: '波特率', DATA_BITS: '数据位', PARITY: '校验位', STOP_BITS: '停止位', FLOW_CONTROL: '流控', NEWLINE: '换行方式',
  PROBE: '默认探测模式', PROBE_COMMAND: '自定义探测命令', AUTO_CONFIGURE_SSH: '允许从串口设置 root SSH',
  SSH_USER: 'SSH 用户', SSH_PASSWORD: 'SSH 密码', CONSOLE_USER: '串口用户', CONSOLE_PASSWORD: '串口密码',
  LOG_RETENTION_DAYS: '日志保留天数（0 为不清理）', DISK_MIN_FREE_MB: '磁盘最低剩余 MB', DISK_MIN_FREE_PERCENT: '磁盘最低剩余百分比',
  LOG_RETENTION_KEEP_MARKED: '跳过已标记日志',
  TRANSFER_MAX_FILES: '缓存文件数上限', TRANSFER_MAX_FILE_BYTES: '单文件上限', TRANSFER_MAX_TOTAL_BYTES: '文件缓存总额度',
  TRANSFER_MIN_FREE_BYTES: '暂存保留空闲', TRANSFER_IDLE_SECONDS: '未完成上传超时（秒）', TRANSFER_RETENTION_SECONDS: '暂存保留时间（秒）',
  BASE: '运行数据目录', STATIC: '页面资源目录', SOCKET: '采集器通信路径（Linux）', HANDOFF: '重启接续文件',
  BY_PATH: '串口发现目录（Linux）', RESCUE_BIN: 'USB 恢复工具', AGENT_TOKENS_FILE: 'Agent 令牌文件',
  PROFILES: '板卡配置文件', HARDWARE: '硬件动作文件', FLASH: '刷机配置文件', FLASH_EXECUTOR: '自动刷机执行器'
};
export const docs: Record<string, string> = {profiles: '板卡配置与分配', hardware: '硬件动作', flash: '刷机绑定', desktop: '图形接入', agent_tokens: '固定 Agent 令牌'};
export const labelsByChoice: Record<string, string> = {
  '0': '关闭', '1': '开启', 'true': '开启', 'false': '关闭', auto: '自动',
  'center-issued': '由已注册的中心签发', provided: '使用已有证书', 'self-signed': '由工位自签',
  linux: '内置 Linux 探测', manual: '仅终端', custom: '自定义命令',
  none: '无', rtscts: '硬件（RTS/CTS）', xonxoff: '软件（XON/XOFF）',
  N: '无校验', E: '偶校验', O: '奇校验', en: 'English', 'zh-CN': '简体中文'
};
export const headers: Record<string, string> = {access: '控制其他人如何访问这台 DeckLab，以及网页分享链接的有效期。',
  serial: '作为新接入串口的默认值。单块板的识别和 SSH 请在设备页设置。',
  flash: '配置镜像来源和开发板的复位、下载模式接线。',
  storage: '管理串口日志保留时间，以及镜像、传输文件和任务附件共用的控制机缓存额度。',
  advanced: '多机部署、服务路径及批量配置。修改数据目录不会迁移已有数据。'};

export const logins = [
  ['console_user', 'console_password', '串口用户', '串口密码'],
  ['ssh_user', 'ssh_password', 'SSH 用户', 'SSH 密码'],
] as const;
export const placeholders: Record<string, string> = {
  IMAGE_INTERNAL_BROWSE:'https://repo.example.test/',
  IMAGE_INTERNAL_DOWNLOAD:'https://repo.example.test/repository/image/',
};
export const fieldHelp: Record<string, string> = {
  IMAGE_INTERNAL_BROWSE:'填写 Nexus 根地址即可使用 image 仓库。组织镜像支持自签证书。',
  IMAGE_INTERNAL_DOWNLOAD:'仅自定义浏览目录时填写。',
  BIND:'127.0.0.1 仅本机访问，0.0.0.0 监听所有网卡。',
  HTTPS_PORT:'使用外部 HTTPS 代理时填 0。',
  HTTPS_LISTEN_ADDRESSES:'填写本机 IP，用英文逗号分隔。留空时沿用 HTTP 的监听地址。',
  HTTPS_CERT_MODE:'中心签发需要工位注册，并由中心分配 IP 或域名。使用已有证书时，请填写工位上的绝对路径。',
  PUBLIC_ORIGIN:'填入设备、日志和 MCP 共用的 HTTPS 地址。留空时优先使用中心分配的地址。',
  LOG_RETENTION_KEEP_MARKED:'保护设置了别名的日志文件及启动记录。跨天启动记录会保留涉及的所有日志文件。',
  AUTH_TOKEN:'远程管理时使用用户名 decklab 和此密码。保存并应用后生效。清空后，能访问此地址的人可以打开 DeckLab。',
  AUTO_CONFIGURE_SSH:'仅在内置 Linux 探测模式下可用。手动触发后会设置板端 root 密码和 SSH 服务策略。',
};
