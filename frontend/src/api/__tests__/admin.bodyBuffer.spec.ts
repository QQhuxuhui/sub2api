import { beforeEach, describe, expect, it, vi } from 'vitest'

const { get, put, post } = vi.hoisted(() => ({
  get: vi.fn(),
  put: vi.fn(),
  post: vi.fn()
}))

vi.mock('@/api/client', () => ({
  apiClient: { get, put, post }
}))

import {
  getGroups,
  getMetrics,
  getSettings,
  getSpillStatus,
  resetSpillBreaker,
  updateSettings,
  updateSpillSettings
} from '@/api/admin/bodyBuffer'

describe('admin body buffer api', () => {
  beforeEach(() => {
    get.mockReset()
    put.mockReset()
    post.mockReset()
  })

  it('requests metrics with the range, optional filters and the abort signal', async () => {
    get.mockResolvedValue({ data: { bucket_seconds: 60, points: null } })
    const controller = new AbortController()
    const params = { start_time: '2026-12-13T00:00:00.000Z', end_time: '2026-12-13T01:00:00.000Z', group_id: 4 }

    const result = await getMetrics(params, { signal: controller.signal })

    expect(get).toHaveBeenCalledWith('/admin/body-buffer/metrics', { params, signal: controller.signal })
    expect(result.points).toEqual([])
    expect(result.bucket_seconds).toBe(60)
  })

  it('requests the per-group breakdown for the same window', async () => {
    get.mockResolvedValue({ data: { groups: null, truncated: false } })
    const controller = new AbortController()
    const params = { start_time: '2026-12-13T00:00:00.000Z', end_time: '2026-12-13T01:00:00.000Z' }

    const result = await getGroups(params, { signal: controller.signal })

    expect(get).toHaveBeenCalledWith('/admin/body-buffer/groups', { params, signal: controller.signal })
    expect(result.groups).toEqual([])
  })

  it('reads and updates the collection switch', async () => {
    get.mockResolvedValue({ data: { enabled: true } })
    put.mockResolvedValue({ data: { enabled: false } })

    await expect(getSettings()).resolves.toEqual({ enabled: true })
    expect(get).toHaveBeenCalledWith('/admin/body-buffer/settings')

    await expect(updateSettings({ enabled: false })).resolves.toEqual({ enabled: false })
    expect(put).toHaveBeenCalledWith('/admin/body-buffer/settings', { enabled: false })
  })

  it('reads, saves and resets disk spill, normalising missing lists', async () => {
    const raw = { enabled: true, group_ids: null, config: {}, state: { blocked_reasons: null, live: 2 } }
    get.mockResolvedValue({ data: raw })
    put.mockResolvedValue({ data: { ...raw, group_ids: [4] } })
    post.mockResolvedValue({ data: raw })

    const status = await getSpillStatus()
    expect(get).toHaveBeenCalledWith('/admin/body-buffer/spill', { signal: undefined })
    expect(status.group_ids).toEqual([])
    expect(status.state.blocked_reasons).toEqual([])
    expect(status.state.live).toBe(2)

    const saved = await updateSpillSettings({ enabled: true, group_ids: [4] })
    expect(put).toHaveBeenCalledWith('/admin/body-buffer/spill', { enabled: true, group_ids: [4] })
    expect(saved.group_ids).toEqual([4])

    await resetSpillBreaker()
    expect(post).toHaveBeenCalledWith('/admin/body-buffer/spill/reset-breaker')
  })
})
