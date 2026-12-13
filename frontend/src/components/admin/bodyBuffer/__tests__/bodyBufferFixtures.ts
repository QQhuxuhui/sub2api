import type {
  BodyBufferCell,
  BodyBufferMem,
  BodyBufferMetrics,
  BodyBufferPoint,
  BodyBufferPointData,
  BodyBufferRecent,
  BodyBufferSummary
} from '@/api/admin/bodyBuffer'

export const GIB = 1024 ** 3

export function cell(n: number, extra: Partial<BodyBufferCell> = {}): BodyBufferCell {
  return { n, b: n * 1024, ...extra }
}

export function mem(budgetUsed: number, heap: number | null, container: number | null): BodyBufferMem {
  const gauge = (value: number | null) => ({ avg: value, peak: value, samples: value === null ? 0 : 1 })
  return {
    budget_used: gauge(budgetUsed),
    budget_limit: gauge(8 * GIB),
    heap_objects: gauge(heap),
    container: gauge(container)
  }
}

export function pointData(overrides: Partial<BodyBufferPointData> = {}): BodyBufferPointData {
  return {
    sizes: { unknown: cell(0), le_1m: cell(100), le_5m: cell(10, { ri: 1 }), gt_5m: cell(4, { ri: 1, rh: 1 }) },
    retry: { n: 4, ok: 3, fail: 1, cancel: 0, success_rate: 0.75 },
    wait: {
      hist: [0, 0, 0, 0, 0, 0, 0, 0, 0, 0],
      paired: 12,
      sum_ms: 24000,
      byte_ms: 0,
      waiting_ms: 24000,
      calls_without_send: 0,
      sends_unpaired: 0,
      p50_ms: 1500,
      p90_ms: 4000
    },
    mem: mem(2 * GIB, 4 * GIB, 6 * GIB),
    ...overrides
  }
}

export function point(minute: number, data: BodyBufferPointData | null, incomplete = false): BodyBufferPoint {
  return {
    bucket_start: `2026-12-13T00:${String(minute).padStart(2, '0')}:00Z`,
    minutes_expected: 1,
    minutes_present: data && !incomplete ? 1 : 0,
    incomplete,
    data
  }
}

export function summary(overrides: Partial<BodyBufferSummary> = {}): BodyBufferSummary {
  const data = pointData()
  return {
    minutes_expected: 60,
    minutes_present: 59,
    incomplete_points: 1,
    sizes: data.sizes,
    large_reject_rate: 0.5,
    unknown_size_rejected: 3,
    retry: data.retry,
    wait: { ...data.wait, calls_without_send: 2, sends_unpaired: 5 },
    mem: data.mem,
    ...overrides
  }
}

export function recent(overrides: Partial<BodyBufferRecent> = {}): BodyBufferRecent {
  return { minutes: 10, requests: 114, rejected: 0, budget_used: 2 * GIB, budget_limit: 8 * GIB, ...overrides }
}

export function metrics(
  points: BodyBufferPoint[],
  summaryOverrides: Partial<BodyBufferSummary> = {},
  recentOverrides: Partial<BodyBufferRecent> = {}
): BodyBufferMetrics {
  return {
    recent: recent(recentOverrides),
    effective_start: '2026-12-13T00:00:00Z',
    effective_end: '2026-12-13T01:00:00Z',
    bucket_seconds: 60,
    family: 'http_body',
    points,
    summary: summary(summaryOverrides),
    coverage: {
      retry_routes: ['/responses'],
      retry_not_covered: ['websocket'],
      wait_scope: 'native_http',
      memory_is_global: true,
      wait_is_global: true
    }
  }
}
