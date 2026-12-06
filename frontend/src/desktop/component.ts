/* Workstation desktop component installation, independent of the active desktop session. */
namespace DeckLabDesktopComponent {
  type Timer = ReturnType<typeof window.setTimeout>;
  type Chrome = ReturnType<typeof deckLabDesktopUI.mount>;
  interface Options {
    request<T extends object>(url: string, payload?: object): Promise<T>;
    isOwner(): boolean;
    component: Chrome['component'];
    clearComponent: Chrome['clearComponent'];
    ready(): void;
  }
  interface RequestError extends Error {status?: number; result?: object}
  interface InstallFailure {version: string; component?: string; error?: string}
  interface ComponentStatus {
    needed?: boolean; package?: {url: string; name: string; sha256: string}; version?: string; local_install?: boolean;
  }
  interface ComponentView {version?: string; local?: boolean}

  export function create(options: Options) {
    let componentView: ComponentView | null = null, installingComponent = '', componentPoll: Timer | undefined, componentDeadline = 0;

    function clearComponent() {
      componentView = null;
      clearTimeout(componentPoll);
      options.clearComponent();
    }
    function componentMessage(text: string) { options.component({message:text}); }
    function componentReady() {
      installingComponent = '';
      options.component({install:false, reconnect:true, download:undefined, command:undefined});
      componentMessage('桌面组件已就绪，可以重新连接。');
      options.ready();
    }
    async function observeComponent(view: ComponentView) {
      if (componentView !== view || !installingComponent) return;
      try {
        const state = await options.request<ComponentStatus>('/api/components/desktop?status=1');
        if (componentView !== view || !installingComponent) return;
        if (state.needed === false) { componentReady(); return; }
        const access = await options.request<{update_install_failure?: InstallFailure}>('/api/access');
        if (componentView !== view || !installingComponent) return;
        const receipt = access.update_install_failure;
        if (receipt?.component === 'desktop' && receipt.version === installingComponent) {
          installingComponent = '';
          options.component({install:view.local});
          componentMessage(receipt.error || '桌面组件安装失败，可重试或在工位手动安装。');
          return;
        }
      } catch (_) { /* The workstation can briefly go offline while the installer runs. */ }
      if (componentView !== view) return;
      if (Date.now() >= componentDeadline) {
        installingComponent = '';
        componentMessage('安装结果尚未确认，请在工位核对后重新连接。');
        options.component({reconnect:true});
      } else componentPoll = setTimeout(function () { observeComponent(view); }, 3000);
    }
    async function showComponent() {
      clearComponent();
      const view: ComponentView = componentView = {};
      options.component({visible:true});
      if (!options.isOwner()) { componentMessage('请联系工位管理员安装桌面组件。'); return; }
      componentMessage('正在查找同版本桌面组件…');
      try {
        const state = await options.request<ComponentStatus>('/api/components/desktop');
        if (componentView !== view) return;
        if (state.needed === false) { componentReady(); return; }
        const pkg = state.package;
        if (!pkg || !/^https:\/\//i.test(pkg.url) || !/^[a-z0-9_.+-]+$/i.test(pkg.name) ||
            !/^[a-f0-9]{64}$/i.test(pkg.sha256) || !state.version) {
          componentMessage('请在运行采集器的工位，使用同渠道、同版本的离线安装包补装桌面组件。'); return;
        }
        view.version = state.version;
        view.local = state.local_install === true;
        options.component({download:pkg});
        if (installingComponent) { componentMessage('正在检查桌面组件安装结果…'); observeComponent(view); return; }
        options.component({install:view.local});
        if (view.local) {
          componentMessage(/\.exe$/i.test(pkg.name) ? '完整安装器将补装桌面组件并重启 DeckLab。' :
            '可下载并安装与工位版本匹配的桌面组件。');
        } else if (/\.deb$/i.test(pkg.name) || /\.zip$/i.test(pkg.name)) {
          const windows = /\.zip$/i.test(pkg.name);
          componentMessage(windows ? '在工位把 ZIP 下载到 DeckLab 安装目录，在该目录执行。' :
            '在工位下载组件，核对 SHA-256 后，在下载目录执行。');
          options.component({command:windows ? '.\\decklab.exe update --desktop-archive ".\\' + pkg.name + '" --sha256 ' + pkg.sha256 :
            'sudo apt install ./' + pkg.name});
        } else componentMessage('在运行采集器的工位下载此文件，核对 SHA-256 后运行安装器。');
      } catch (error) {
        const problem = error as RequestError;
        if (componentView === view) componentMessage(problem?.status === 409 || problem?.status === 403 ?
          (problem.message || String(error)) : '请在运行采集器的工位，使用同渠道、同版本的离线安装包补装桌面组件。');
      }
    }
    async function installComponent() {
      const view = componentView;
      if (!view?.local || !view.version || installingComponent) return;
      installingComponent = view.version;
      componentDeadline = Date.now() + 15 * 60 * 1000;
      options.component({install:false});
      componentMessage('正在下载并校验安装包…');
      try {
        await options.request('/api/components/desktop/install', {version:view.version});
      } catch (error) {
        const problem = error as RequestError;
        if (problem?.result) {
          installingComponent = '';
          if (componentView?.local && componentView.version === view.version) {
            options.component({install:true});
            componentMessage((problem.message || String(error)));
          }
          return;
        }
        // A service restart can drop the receipt after the installer was launched.
      }
      if (componentView !== view) return;
      componentMessage('正在检查桌面组件安装结果…');
      observeComponent(view);
    }
    return {show: showComponent, clear: clearComponent, install: installComponent};
  }
}
