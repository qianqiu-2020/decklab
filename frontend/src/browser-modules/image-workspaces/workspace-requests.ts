interface Client {request<T>(endpoint: string, payload: object): Promise<T>}
interface ImportRequest {action: 'import' | 'import-archive'; path: string; request_id: string}
interface TaskResult {task?: {id: string; request_id?: string}}

export function isDefinitiveFailure(error: unknown) {
  if (!(error instanceof Error)) return false;
  if ('permanent' in error && error.permanent === true) return true;
  const status = 'status' in error ? error.status : undefined;
  return typeof status === 'number' && status >= 400 && status < 500 && status !== 408;
}

export async function importImage<T extends TaskResult>(client: Client, endpoint: string, request: ImportRequest) {
  try {
    const reply = await client.request<T>(endpoint, request);
    if (reply.task?.id && reply.task.request_id === request.request_id) return reply;
    throw new Error('镜像导入回执不匹配。');
  } catch (error) {
    if (isDefinitiveFailure(error)) throw error;
    const lookup = {action:'import-status', path:request.path, request_id:request.request_id,
      ...(request.action === 'import-archive' ? {archive_only:true} : {})};
    const original = await client.request<T>(endpoint, lookup).catch(() => null);
    if (original?.task?.id && original.task.request_id === request.request_id) return original;
    throw error;
  }
}

export async function editImage<T extends TaskResult>(client: Client, endpoint: string, request: {
  request_id: string;
}) {
  try {
    const reply = await client.request<T>(endpoint, request);
    if (reply.task?.id && reply.task.request_id === request.request_id) return reply;
    throw new Error('镜像编辑回执不匹配。');
  } catch (error) {
    if (isDefinitiveFailure(error)) throw error;
    const original = await client.request<T>(endpoint, {...request, lookup_only:true}).catch(() => null);
    if (original?.task?.id && original.task.request_id === request.request_id) return original;
    throw error;
  }
}
