import { reactive } from 'vue'
import { IQ_SHOWCASE_SVG_BATCH, iqShowcaseSVGDataURL } from '@/api/iqShowcase'
import type { IQShowcaseCardSVG } from '@/api/iqShowcase'

const MAX_MISSES = 3

export interface IQCardImages {
  /** Card id -> data URL. A card never changes, so each is fetched once. */
  svgs: Record<number, string>
  /**
   * Cards that will not show: the browser could not draw the SVG, or the
   * server left the card out of several answers in a row. They get a static
   * notice instead of a placeholder that pulses forever.
   */
  broken: Set<number>
  /** Cards that arrived after the first listing; they animate in once. */
  fresh: Set<number>
}

/** Keeps the SVGs of the listed cards. Shared by the user and admin pages. */
export function useIQCards(fetchCards: (ids: number[]) => Promise<{ data: { cards: IQShowcaseCardSVG[] } }>) {
  const images: IQCardImages = reactive({ svgs: {}, broken: new Set<number>(), fresh: new Set<number>() })
  const seen = new Set<number>()
  const misses = new Map<number, number>()
  const loading = new Set<number>()
  let listed = new Set<number>()
  let first = true

  async function load(ids: number[]) {
    for (let i = 0; i < ids.length; i += IQ_SHOWCASE_SVG_BATCH) {
      const batch = ids.slice(i, i + IQ_SHOWCASE_SVG_BATCH)
      batch.forEach((id) => loading.add(id))
      try {
        const got = new Set<number>()
        for (const card of (await fetchCards(batch)).data.cards ?? []) {
          if (!card.svg || !listed.has(card.id)) continue
          images.svgs[card.id] = iqShowcaseSVGDataURL(card.svg)
          got.add(card.id)
          misses.delete(card.id)
        }
        for (const id of batch) {
          if (got.has(id) || !listed.has(id)) continue
          const n = (misses.get(id) ?? 0) + 1
          misses.set(id, n)
          if (n >= MAX_MISSES) images.broken.add(id)
        }
      } catch {
        // These stay placeholders; the next listing asks for them again.
      } finally {
        batch.forEach((id) => loading.delete(id))
      }
    }
  }

  /** Takes the ids now on the page, forgets the others and fetches what is missing. */
  function show(ids: number[]) {
    listed = new Set(ids)
    for (const id of Object.keys(images.svgs).map(Number)) if (!listed.has(id)) delete images.svgs[id]
    for (const id of [...images.broken]) if (!listed.has(id)) images.broken.delete(id)
    for (const id of [...misses.keys()]) if (!listed.has(id)) misses.delete(id)
    images.fresh.clear()
    for (const id of listed) {
      if (!first && !seen.has(id)) images.fresh.add(id)
      seen.add(id)
    }
    first = false
    return load([...listed].filter((id) => !(id in images.svgs) && !images.broken.has(id) && !loading.has(id)))
  }

  return { images, show }
}
