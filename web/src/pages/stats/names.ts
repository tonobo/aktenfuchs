import { useFormat } from '@/lib/format'
import type { ColumnItem } from './charts'
import type { Bucket } from './data'

export function useBucketNames() {
  const { month, monthShort } = useFormat()
  return {
    long: (b: Bucket) => (b.unit === 'year' ? b.key : month(b.key)),
    items: (buckets: Bucket[]): ColumnItem[] =>
      buckets.map((b, i) => ({
        key: b.key,
        value: b.value,
        long: b.unit === 'year' ? b.key : month(b.key),
        short: b.unit === 'year' ? b.key : monthShort(b.key).replace('.', ''),
        group: b.unit === 'month' && (i === 0 || b.key.endsWith('-01')) ? b.key.slice(0, 4) : undefined,
      })),
  }
}
