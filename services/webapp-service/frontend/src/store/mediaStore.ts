import { create } from 'zustand'
import { Meme, Pagination, searchMemes, getMeme, listTags } from '../api/client'

interface MediaState {
  memes: Meme[]
  nextPage: Pagination | null
  hasMore: boolean
  loading: boolean
  currentQuery: string
  currentTags: string[]
  detachedMeme: Meme | null
  _loadController: AbortController | null
  // vocabulary is the tag names storage-service knows, for suggestions.
  vocabulary: string[]

  load: (query: string, tags: string[]) => Promise<void>
  loadTags: () => Promise<void>
  loadMore: () => Promise<void>
  getByIndex: (index: number) => Meme | undefined
  getById: (id: string) => Promise<Meme | null>
  prependMeme: (meme: Meme) => void
  updateMeme: (updated: Meme) => void
  removeMeme: (id: string) => void
  setDetachedMeme: (meme: Meme | null) => void
}

export const useMediaStore = create<MediaState>((set, get) => ({
  memes: [],
  nextPage: null,
  hasMore: true,
  loading: false,
  currentQuery: '',
  currentTags: [],
  detachedMeme: null,
  _loadController: null,
  vocabulary: [],

  load: async (query: string, tags: string[]) => {
    get()._loadController?.abort()
    const controller = new AbortController()
    set({ memes: [], nextPage: null, hasMore: true, loading: true, currentQuery: query, currentTags: tags, _loadController: controller })
    try {
      const resp = await searchMemes(query, tags, null, 20, controller.signal)
      set({ memes: resp.memes, nextPage: resp.next_page, hasMore: resp.memes.length > 0 && resp.next_page !== null, loading: false, _loadController: null })
    } catch (e) {
      if ((e as Error).name === 'AbortError') return
      console.error('media load error', e)
      set({ loading: false, _loadController: null })
    }
  },

  loadMore: async () => {
    const { loading, hasMore, nextPage, currentQuery, currentTags, memes } = get()
    if (loading || !hasMore) return
    set({ loading: true })
    try {
      const resp = await searchMemes(currentQuery, currentTags, nextPage)
      set({
        memes: [...memes, ...resp.memes],
        nextPage: resp.next_page,
        hasMore: resp.memes.length > 0 && resp.next_page !== null,
        loading: false,
      })
    } catch (e) {
      console.error('media loadMore error', e)
      set({ loading: false })
    }
  },

  loadTags: async () => {
    try {
      const tags = await listTags()
      set({ vocabulary: tags.map(t => t.name).sort() })
    } catch (e) {
      console.error('tags load error', e)
    }
  },

  getByIndex: (index: number) => get().memes[index],

  getById: async (id: string) => {
    const found = get().memes.find(m => m.id === id)
    if (found) return found
    return getMeme(id)
  },

  prependMeme: (meme: Meme) => set(s => ({ memes: [meme, ...s.memes] })),

  updateMeme: (updated: Meme) =>
    set(s => ({
      memes: s.memes.map(m => m.id === updated.id ? updated : m),
      detachedMeme: s.detachedMeme?.id === updated.id ? updated : s.detachedMeme,
    })),

  removeMeme: (id: string) =>
    set(s => ({ memes: s.memes.filter(m => m.id !== id) })),

  setDetachedMeme: (meme: Meme | null) => set({ detachedMeme: meme }),
}))
