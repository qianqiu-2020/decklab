export type DeviceUsageKey = 1 | 2 | 3 | string;
export type DeviceUsageNumber = number | null | undefined;
export type DeviceUsagePoint = [time: number, cpu?: DeviceUsageNumber, memory?: DeviceUsageNumber,
  disk?: DeviceUsageNumber, cores?: Record<string, DeviceUsageNumber> | null];
export type DeviceUsageMetric = [label: string, capacity: string, key: DeviceUsageKey,
  percent?: DeviceUsageNumber, separatePercent?: boolean];
export interface DeviceUsageResource {used_kib?: number; total_kib?: number; percent?: DeviceUsageNumber}
export interface DeviceUsage {
  sampled_at?: number;
  source?: string;
  cpu?: DeviceUsageNumber;
  cpu_cores?: {used?: DeviceUsageNumber; total: number; models?: {
    name: string; count: number; used?: DeviceUsageNumber; percent?: DeviceUsageNumber;
  }[]};
  memory?: DeviceUsageResource;
  disk?: DeviceUsageResource;
  trend?: DeviceUsagePoint[];
}

export function usageValue(point: DeviceUsagePoint, key: DeviceUsageKey) {
  return typeof key === 'string' ? point[4]?.[key] : point[key];
}
export function defined(value: DeviceUsageNumber): value is number {
  return typeof value === 'number' && Number.isFinite(value);
}
function capacity(metric?: DeviceUsageResource) {
  if (!metric || !defined(metric.total_kib) || metric.total_kib <= 0) return '—';
  const units = ['KiB', 'MiB', 'GiB', 'TiB'];
  let amount = metric.total_kib, scale = 1, index = 0;
  while (amount >= 1024 && index < units.length - 1) { amount /= 1024; scale *= 1024; index++; }
  return (defined(metric.used_kib) ? (metric.used_kib / scale).toFixed(1) : '—') +
    ' / ' + amount.toFixed(1) + ' ' + units[index];
}
export function usageMetrics(usage: DeviceUsage, translate: (label: string) => string) {
  function formatCores(used: DeviceUsageNumber, total: number) {
    const value = defined(used) ? used.toLocaleString(undefined, {minimumFractionDigits:1, maximumFractionDigits:2}) : '—';
    return value + ' / ' + total + ' ' + translate('核');
  }
  const cores = usage.cpu_cores, groups = cores?.models || [];
  const metrics: DeviceUsageMetric[] = groups.map(group => {
    const aggregate = groups.length === 1 && !defined(group.used);
    return [group.name, formatCores(aggregate ? cores?.used : group.used, group.count),
      aggregate ? 1 : group.name, aggregate ? usage.cpu : group.percent, !aggregate];
  });
  if (!metrics.length) {
    const cpu = cores ? formatCores(cores.used, cores.total) : defined(usage.cpu) ? usage.cpu + '%' : '—';
    metrics.push(['CPU', cpu, 1, usage.cpu]);
  }
  metrics.push(['内存', capacity(usage.memory), 2, usage.memory?.percent],
    ['磁盘 /', capacity(usage.disk), 3, usage.disk?.percent]);
  return metrics;
}
