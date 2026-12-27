export async function requestWiring<T>(fetcher: typeof fetch, data: object, signal?: AbortSignal): Promise<T> {
  const response = await fetcher('/api/control-slots', {method:'POST',
    keepalive:'action' in data && data.action === 'save-rack-layout',
    headers:{'Content-Type':'application/json'}, body:JSON.stringify(data), signal});
  const result: T & {error?: string; blocking_task_id?: string} = await response.json();
  if (!response.ok) {
    throw Object.assign(new Error(result.error || '工位请求失败'), {
      status:response.status, blockingTask:result.blocking_task_id,
    });
  }
  return result;
}

// Older browsers support fetch cancellation but not AbortSignal.timeout or any.
export async function timedWiring<T>(fetcher: typeof fetch, data: object, ms: number, signal?: AbortSignal) {
  if (typeof AbortSignal !== 'undefined' && typeof AbortSignal.timeout === 'function' &&
      (!signal || typeof AbortSignal.any === 'function')) {
    const limit = AbortSignal.timeout(ms);
    return requestWiring<T>(fetcher, data, signal ? AbortSignal.any([signal, limit]) : limit);
  }
  const controller = new AbortController();
  const cancel = () => controller.abort();
  if (signal?.aborted) cancel();
  else signal?.addEventListener('abort', cancel, {once:true});
  const timer = setTimeout(cancel, ms);
  try {
    return await requestWiring<T>(fetcher, data, controller.signal);
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener('abort', cancel);
  }
}
