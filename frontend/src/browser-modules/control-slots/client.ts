export async function requestWiring<T>(fetcher: typeof fetch, data: object): Promise<T> {
  const response = await fetcher('/api/control-slots', {method:'POST',
    headers:{'Content-Type':'application/json'}, body:JSON.stringify(data)});
  const result: T & {error?: string; blocking_task_id?: string} = await response.json();
  if (!response.ok) {
    throw Object.assign(new Error(result.error || '工位请求失败'), {
      status:response.status, blockingTask:result.blocking_task_id,
    });
  }
  return result;
}
