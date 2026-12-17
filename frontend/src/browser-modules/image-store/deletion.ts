export interface ImageDeleteReceipt {
  artifact?: {id: string; state: string};
  image_cache?: {status: 'absent' | 'removed' | 'retained'; released_bytes?: number};
}

export function imageDeleted(receipt: ImageDeleteReceipt, id: string) {
  return receipt.artifact?.id === id && receipt.artifact.state === 'deleted';
}

export function deletionMessage(receipt: ImageDeleteReceipt, format: (size: number) => string) {
  const t = (message: string) => window.DeckLabI18n?.translate(message) ?? message;
  const cache = receipt.image_cache;
  if (cache?.status === 'retained') {
    return t('镜像已删除。解包缓存仍在使用、由其他镜像共享或暂时无法安全清理。');
  }
  if (cache?.status === 'removed') {
    const size = cache.released_bytes;
    return t('镜像已删除，解包缓存已清理。') + (size && size > 0 ? ' ' + format(size) : '');
  }
  return t('镜像已删除。');
}
