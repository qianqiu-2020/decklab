namespace deckLabWorkspaceRequests {
  interface Client {request<T>(endpoint: string, payload: object): Promise<T>}
  interface ImportRequest {action: string; path: string; request_id: string}
  interface TaskResult {task?: {id: string; request_id?: string}}

  export function isDefinitiveFailure(error: unknown) {
    if (!(error instanceof Error)) return false;
    if ('permanent' in error && error.permanent === true) return true;
    const status = 'status' in error ? error.status : undefined;
    return typeof status === 'number' && status >= 400 && status < 500 && status !== 408;
  }

  export async function importImage<T extends TaskResult>(client: Client, endpoint: string, request: ImportRequest) {
    try {
      return await client.request<T>(endpoint, request);
    } catch (error) {
      if (isDefinitiveFailure(error)) throw error;
      // The lookup validates the path against the saved request without queueing another import.
      const original = await client.request<T>(endpoint, {...request, action:'import-status'}).catch(() => null);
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
}
