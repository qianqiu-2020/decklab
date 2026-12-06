export function loadScript(document: Document, path: string, registered: () => boolean) {
  if (registered()) return Promise.resolve();
  return new Promise<void>((resolve, reject) => {
    const script = document.createElement('script');
    script.src = path;
    const unavailable = () => {
      script.remove();
      reject(new Error(path));
    };
    script.onerror = unavailable;
    script.onload = () => { if (registered()) resolve(); else unavailable(); };
    document.head.appendChild(script);
  });
}
