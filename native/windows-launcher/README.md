# Windows 工位降权启动

本目录提供将整个工位进程树降到 Windows 中完整性的 Win32 启动函数。工位主管进程、采集器、Web、Agent 及它们启动的工具沿用实际子进程令牌。调用方必须先确认启动器及其加载文件的来源。现有安装包入口尚未调用此组件。

## 启动条件与令牌

DeckLabNeedsRestrictedStation 检查当前进程是否持有完整管理员令牌、是否属于可见的交互会话，以及 Windows 的管理员审批模式是否关闭。普通用户和开启 UAC 后用普通权限启动的进程继续使用现有入口。启动函数再次核验条件。失败时应显示当前错误并退出，由操作者重新选择启动路径。

启动函数保留工位用户和 Windows 会话，把 Administrators 组改成仅用于拒绝访问，移除除 SeChangeNotifyPrivilege 外的权限，并设置中完整性。默认访问控制仅授予此用户与 SYSTEM，供匿名管道等新建对象使用。子进程在独立的非交互窗口站和桌面上以挂起状态创建。函数读取 Windows 返回的子进程令牌并确认用户、会话、完整性、管理员状态、权限、UIAccess 和禁止向上写入，再恢复执行。子进程不会继承启动器的句柄。

调用方在单线程且尚未加载工位配置时调用。它需要持有返回的窗口站和桌面句柄，直到低权限工位完成附着。关闭返回的句柄不会终止工位。该用户可写的个人文件、HKCU 与登录启动项仍由同一用户拥有，因此需要用独立 Windows 工作账号隔离会接触不受信代码的工位。

现有冻结工位在后台启动时需要有效的标准流。先用此函数启动已降权的原生入口，再由它打开标准输入和日志文件，传给同一低权限令牌下的实际工位进程。高权限进程不负责打开这些日志，也不把自身句柄传给低权限入口。

## 打包接入前的约束

- 现有安装器以最低权限运行，能把应用装到任意数据盘，应用目录也可由安装用户修改。需要经过签名或已核实摘要的机器级引导安装，把小型启动器和它以管理员权限加载的所有文件放在普通用户不可写的固定路径内。校验完整父路径及重解析点，固定 DLL 搜索范围。现有个人安装目录继续用于工位数据，升级时沿用历史、访问配置和本机 TLS。
- 受保护启动器在降权前只处理固定启动入口及 Windows 提供的令牌信息。它不能读取用户可写的 Python 模块或配置，也不能把管理员权限留给后端。DeckLabStartRestrictedStation 依赖调用方提供可信的可执行文件、命令行、工作目录和环境。路径格式检查只负责要求带盘符的绝对路径。预期的代码和只读清单必须由受保护发布流程鉴别。
- 更新 Windows 启动捷径和局域网启动器时，保留当前实际监听进程和工位身份的核验。现有局域网脚本通过进程号确认监听者，整包升级脚本通过父进程识别原启动方式。若使用新的原生进程链，这两处要在同一个候选中联调。局域网防火墙工具仍需由受保护的组织配置启动。
- 独立网页更新继承工位的真实低权限令牌，在现有渠道内检查版本及摘要。完整安装仍由操作者在交互桌面启动。安装器迁移原工位前，验证 HTTPS、活动终端、数据恢复、DPAPI 凭据、串口、ADB 和 Fastboot WinUSB。
- 构建器若单独编译启动器，在恢复 LocalFast 缓存之后、生成 bundle-manifest.json 之前加入它，并对完整包和轻装工位包做解包验收。若将其编入冻结入口，把原生源码与编译条件纳入冻结缓存键。管理员启动路径必须在执行 Python 之前降权。

完整安装或启动遇到限制时，保留现有交互启动、单进程恢复与独立网页回滚入口。

## 原生测试

在构建主机使用 x64 MinGW 交叉编译。测试程序只用于隔离 Windows 试验，构建流程不把它装入 DeckLab。

```sh
x86_64-w64-mingw32-gcc -D_WIN32_WINNT=0x0a00 -std=c11 -Wall -Wextra -Werror -Wconversion \
  -municode -Wl,--subsystem,windows -static restricted_station.c test_restricted_station.c \
  -o test_restricted_station.exe -ladvapi32 -luser32 -lbcrypt -lshell32
```

在只有虚拟设备的 Windows 客体，从关闭 UAC 的管理员交互会话，在新建的测试目录运行测试。它记录进程的隔离桌面和匿名管道，并验证低权限子进程无法写入高完整性文件或父进程。用普通账号运行 `test_restricted_station.exe --ordinary`，确认现有用户不进入降权启动。日志为测试目录中的 `parent.txt` 和 `child.txt`。

Microsoft API 文档见 [EnableLUA](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-gpsb/958053ae-5397-4f96-977f-b7700ee461ec)、[CreateRestrictedToken](https://learn.microsoft.com/en-us/windows/win32/api/securitybaseapi/nf-securitybaseapi-createrestrictedtoken)、[CreateProcessAsUserW](https://learn.microsoft.com/en-us/windows/win32/api/processthreadsapi/nf-processthreadsapi-createprocessasuserw) 和 [CreateWindowStationW](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-createwindowstationw)。

## 独立的机器级安装

现有 Inno 安装器仍提供原来的按用户安装。以下安装选项用于关闭 UAC 的管理员工位，也能由普通用户启动已安装的受保护工位。机器级入口独立于现有 Inno 发布和默认升级路径。

### 构建签名交付目录

在可信构建环境按上文编译命令，将测试入口换成 `machine_station.c`，链接时加上 `-lcrypt32`，输出 `DeckLabMachineLauncher.exe`。用同一发行版的 Windows 冻结包目录作为 Application。该目录需要包含完整文件清单及定稿的发行渠道、版本和安装配置。DataSchema 由发布方按整个工位持久化数据的兼容性维护。出现较新版才可读取的数据库结构时提高此值。

```powershell
.\Build-DeckLabMachinePayload.ps1 -Application C:\release\application -Launcher C:\release\DeckLabMachineLauncher.exe -CertificateThumbprint $publisherThumbprint -Profile complete -DataSchema 1 -Output C:\release\decklab-machine
```

构建器核验分发清单，再签名启动器、覆盖整个 payload 目录的 SHA-256 Windows 文件目录及管理脚本。它输出实际签名证书的 SHA-256。正式通道应通过可信的签名发布记录提供该值。构建器使用已经获准的签名证书和 Windows 信任配置。

### 初次建立信任

由 Windows 管理员或组织部署工具从受信任的发布渠道取得文件。用已有的受信任工具将签名管理脚本放在 x64 Program Files 的 `DeckLabMachine` 目录，把数据包的 `payload` 和 `payload.cat` 放在 Program Files 下 `DeckLabMachineStaging\<版本>` 的新目录。相关目录和文件应由 Administrators、SYSTEM 或 TrustedInstaller 拥有，普通用户只拥有读取和执行权限。禁止重解析点。部署工具应先建立目标访问控制，再创建文件。

初次执行管理脚本前，在可信 Windows PowerShell 中，以 `-NoProfile` 启动并只加载系统自带模块。用 `Get-AuthenticodeSignature` 核实管理脚本的结果是 Valid，再计算其 `SignerCertificate.RawData` 的 SHA-256，与组织发布的已批准值比较。只有通过这两项检查，才从受保护目录运行管理脚本。签名链或明确批准的证书值缺失时保持现有安装。此流程不导入证书或改变 Windows 策略。

工位需要已有的组织策略允许执行受信任的签名 PowerShell 脚本。若策略禁止执行，保留现有安装。独立启动器应从受保护安装入口启动。

### 安装、使用和回滚

在受保护目录使用 `Manage-DeckLabMachine.ps1`。以下命令中的路径、证书 SHA-256 和发行版取自已审核的交付记录。

```powershell
.\Manage-DeckLabMachine.ps1 -Action Install -SignerSha256 $approvedPublisher -Edition internal -Stage 'C:\Program Files\DeckLabMachineStaging\1.19.117'
.\Manage-DeckLabMachine.ps1 -Action Start -SignerSha256 $approvedPublisher -DataDirectory 'D:\DeckLab\data'
.\Manage-DeckLabMachine.ps1 -Action Stop -SignerSha256 $approvedPublisher -DataDirectory 'D:\DeckLab\data'
.\Manage-DeckLabMachine.ps1 -Action Rollback -SignerSha256 $approvedPublisher
```

装新版本前，通过原有入口关闭当前采集器。后续使用 Stop 时，主管进程先从实际采集器取得停止许可，再按顺序关闭 Web、Agent 和采集器。存在占用或在途操作时，采集器会拒绝停机。Install 和 Rollback 检查受保护工位的实际可执行文件路径。仍有匹配进程时，保留当前选择。Start 要求原工位用户提供同一个绝对数据目录，并检查是否另有 DeckLab 进程，避免两个采集器同时打开串口。

如果同一 Windows 用户曾通过局域网快捷方式启动工位，保留原数据目录中的 `lan-token.dpapi`。有显式启动凭据时沿用该凭据，否则普通权限的启动阶段会读取原文件。无法解密时启动失败，保留原文件供核对用户和数据目录。监听地址、端口和环回信任沿用现有配置。

受保护目录中，每个版本独立存放。管理脚本在受保护副本上核对批准的 Authenticode 发布者、完整目录摘要、渠道及版本，再原子替换活动版本记录。回滚只允许已签名、同渠道且数据兼容的上一版本。整包切换不恢复数据库备份，也不覆盖日志或证书。切换完成后通过 Start 启动所选版本。安装文件移到版本新目录时，独立网页组件需要重新通过新版本兼容性检查。对同一已运行版本，现有的独立网页更新仍只替换 Web 进程。

本机启动日志在原数据目录的 `station-bootstrap.log`。以 `station-processes.json` 及本机 HTTP/HTTPS 验证实际主管、采集器、Web 和 Agent 的运行情况。原生启动器自身的进程号不用于标识工位。此选项尚未接入现有普通版的 GitHub/Nexus 发布任务。
