import { useState, useCallback, useEffect, useRef } from 'react'
import { useShallow } from 'zustand/react/shallow'
import SearchBar from './components/SearchBar'
import MemeGrid from './components/MemeGrid'
import UploadButton from './components/UploadButton'
import UploadModal from './components/UploadModal'
import MemeModal from './components/MemeModal'
import DeleteConfirmModal from './components/DeleteConfirmModal'
import ProgressModal from './components/ProgressModal'
import AuthModal, { AuthMode } from './components/AuthModal'
import UserMenu from './components/UserMenu'
import { Meme, LoginRequiredError, deleteMeme, recomputeMeme } from './api/client'
import { useMediaStore } from './store/mediaStore'
import { useAuthStore } from './store/authStore'
const _cfg = (window as Window & { __MEMELO_CONFIG__?: { baseUrl?: string } }).__MEMELO_CONFIG__
const BASE = _cfg?.baseUrl ? _cfg.baseUrl.replace(/\/$/, '') + '/' : ''

const MEDIA_PAGE_PATH = `${BASE}media`

function mediaUrl(query?: string, tags?: string[], id?: string): string {
  const params = new URLSearchParams()
  if (query) params.set('q', query)
  tags?.forEach(t => params.append('tag', t))
  if (id) params.set('id', id)
  return `${MEDIA_PAGE_PATH}${params.size ? '?' + params : ''}`
}

export default function MediaPage() {
  const [query, setQuery] = useState(() => new URLSearchParams(window.location.search).get('q') ?? '')
  const [tags, setTags] = useState<string[]>(() => new URLSearchParams(window.location.search).getAll('tag'))
  const [selectedIndex, setSelectedIndex] = useState<number | null>(null)
  const [uploadOpen, setUploadOpen] = useState(false)
  const [notFound, setNotFound] = useState(false)
  const [confirmDeleteMeme, setConfirmDeleteMeme] = useState<Meme | null>(null)
  const [recomputingMeme, setRecomputingMeme] = useState<Meme | null>(null)
  const [auth, setAuth] = useState<{ mode: AuthMode; reason?: string } | null>(null)
  const user = useAuthStore(s => s.user)

  useEffect(() => { void useAuthStore.getState().init() }, [])

  // A login or logout reloads the memes, so an open meme view is closed.
  const userId = user?.user_id ?? null
  const prevUserId = useRef(userId)
  useEffect(() => {
    if (prevUserId.current === userId) return
    prevUserId.current = userId
    setSelectedIndex(null)
    setUploadOpen(false)
    window.history.replaceState({ query, tags }, '', mediaUrl(query, tags))
  }, [userId]) // eslint-disable-line react-hooks/exhaustive-deps

  // onFailure handles a failed change: a lost login asks to log in again.
  const onFailure = useCallback((what: string, err: unknown) => {
    if (err instanceof LoginRequiredError) {
      useAuthStore.getState().loggedOut()
      setAuth({ mode: 'login', reason: 'Your login has expired. Log in again to continue.' })
      return
    }
    console.error(`${what} failed`, err)
  }, [])

  const { memes, hasMore, prependMeme, getById, setDetachedMeme, removeMeme, updateMeme, loadTags } = useMediaStore(
    useShallow(s => ({
      memes: s.memes,
      hasMore: s.hasMore,
      prependMeme: s.prependMeme,
      getById: s.getById,
      setDetachedMeme: s.setDetachedMeme,
      removeMeme: s.removeMeme,
      updateMeme: s.updateMeme,
      loadTags: s.loadTags,
    }))
  )

  useEffect(() => { void loadTags() }, [loadTags])

  useEffect(() => {
    if (window.location.pathname === '/') {
      window.history.replaceState(null, '', MEDIA_PAGE_PATH)
    }
    const id = new URLSearchParams(window.location.search).get('id')
    if (!id) return
    getById(id).then(meme => {
      if (!meme) { setNotFound(true); return }
      const idx = useMediaStore.getState().memes.findIndex(m => m.id === id)
      if (idx >= 0) {
        setSelectedIndex(idx)
      } else {
        setDetachedMeme(meme)
        setSelectedIndex(-1)
      }
    })
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    const handler = (e: PopStateEvent) => {
      const s = e.state
      if (s?.index !== undefined && s.index !== null) {
        setSelectedIndex(s.index)
        setQuery(s.query ?? '')
        setTags(s.tags ?? [])
      } else {
        setSelectedIndex(null)
        setQuery(s?.query ?? '')
        setTags(s?.tags ?? [])
      }
    }
    window.addEventListener('popstate', handler)
    return () => window.removeEventListener('popstate', handler)
  }, [])

  const handleSearch = useCallback((q: string, t: string[]) => {
    setQuery(q)
    setTags(t)
    window.history.replaceState({ query: q, tags: t }, '', mediaUrl(q, t))
  }, [])

  // A tag clicked in the meme view searches for that tag.
  const handleTagClick = useCallback((tag: string) => {
    setSelectedIndex(null)
    setQuery('')
    setTags([tag])
    window.history.pushState({ query: '', tags: [tag] }, '', mediaUrl('', [tag]))
  }, [])

  const handleUploaded = useCallback((meme: Meme) => prependMeme(meme), [prependMeme])

  const handleRecompute = useCallback(async (meme: Meme) => {
    setRecomputingMeme(meme)
    try {
      const updated = await recomputeMeme(meme.id)
      if (updated) {
        updateMeme(updated)
      } else {
        // A duplicate of another meme: storage-service deleted it.
        removeMeme(meme.id)
      }
    } catch (err) {
      onFailure('recompute', err)
    }
    setRecomputingMeme(null)
  }, [updateMeme, removeMeme, onFailure])

  const handleDownload = useCallback((meme: Meme) => {
    window.open(meme.original_url, '_blank')
  }, [])

  const handleDelete = useCallback((meme: Meme) => {
    setConfirmDeleteMeme(meme)
  }, [])

  const handleConfirmDelete = useCallback(async () => {
    if (!confirmDeleteMeme) return
    try {
      await deleteMeme(confirmDeleteMeme.id)
      removeMeme(confirmDeleteMeme.id)
    } catch (err) {
      onFailure('delete', err)
    }
    setConfirmDeleteMeme(null)
  }, [confirmDeleteMeme, removeMeme, onFailure])

  const handleSelect = useCallback((index: number) => {
    const meme = useMediaStore.getState().memes[index]
    if (!meme) return
    setSelectedIndex(index)
    window.history.pushState({ index, query, tags }, '', mediaUrl(query, tags, meme.id))
  }, [query, tags])

  const handlePrev = useCallback(() => {
    if (selectedIndex === null || selectedIndex <= 0) return
    const newIndex = selectedIndex - 1
    const meme = useMediaStore.getState().memes[newIndex]
    if (!meme) return
    setSelectedIndex(newIndex)
    window.history.replaceState({ index: newIndex, query, tags }, '', mediaUrl(query, tags, meme.id))
  }, [selectedIndex, query, tags])

  const handleNext = useCallback(() => {
    if (selectedIndex === null) return
    const { memes: currentMemes, hasMore: currentHasMore, loadMore: doLoadMore } = useMediaStore.getState()
    const newIndex = selectedIndex + 1
    if (newIndex >= currentMemes.length - 3 && currentHasMore) void doLoadMore()
    if (newIndex >= currentMemes.length) return
    const meme = currentMemes[newIndex]
    setSelectedIndex(newIndex)
    window.history.replaceState({ index: newIndex, query, tags }, '', mediaUrl(query, tags, meme.id))
  }, [selectedIndex, query, tags])

  return (
    <div className="min-h-screen bg-gray-950 text-white flex flex-col">
      <header className="sticky top-0 z-10 bg-gray-900 border-b border-gray-800 px-4 py-3 flex items-center gap-3">
        <h1 className="hidden sm:block text-lg font-bold text-purple-400 shrink-0">Memelo</h1>
        <SearchBar query={query} tags={tags} onSearch={handleSearch} />
        {user && <UploadButton onOpen={() => setUploadOpen(true)} />}
        <UserMenu onAuth={mode => setAuth({ mode })} onLoggedOut={() => setConfirmDeleteMeme(null)} />
      </header>
      <main className="flex-1 p-4">
        <MemeGrid
          query={query}
          tags={tags}
          onSelect={handleSelect}
          onRecompute={handleRecompute}
          onDownload={handleDownload}
          onDelete={handleDelete}
        />
      </main>
      {uploadOpen && (
        <UploadModal
          onClose={() => setUploadOpen(false)}
          onUploaded={handleUploaded}
        />
      )}
      {selectedIndex !== null && (
        <MemeModal
          index={selectedIndex}
          onClose={() => {
            setSelectedIndex(null)
            window.history.pushState({ query, tags }, '', mediaUrl(query, tags))
          }}
          onTagClick={handleTagClick}
          onPrev={selectedIndex > 0 ? handlePrev : undefined}
          onNext={selectedIndex < memes.length - 1 || hasMore ? handleNext : undefined}
          onRecompute={() => {
            const s = useMediaStore.getState()
            const meme = selectedIndex >= 0 ? s.memes[selectedIndex] : s.detachedMeme
            if (meme) handleRecompute(meme)
          }}
          onDownload={() => {
            const s = useMediaStore.getState()
            const meme = selectedIndex >= 0 ? s.memes[selectedIndex] : s.detachedMeme
            if (meme) handleDownload(meme)
          }}
          onDelete={() => {
            const s = useMediaStore.getState()
            const meme = selectedIndex >= 0 ? s.memes[selectedIndex] : s.detachedMeme
            if (meme) handleDelete(meme)
          }}
        />
      )}
      {notFound && (
        <div className="fixed bottom-4 left-1/2 -translate-x-1/2 bg-red-600 text-white px-4 py-2 rounded-lg shadow-lg z-50 flex items-center gap-2">
          Image not found
          <button onClick={() => setNotFound(false)} className="ml-2 text-white/70 hover:text-white">✕</button>
        </div>
      )}
      {confirmDeleteMeme && (
        <DeleteConfirmModal
          onClose={() => setConfirmDeleteMeme(null)}
          onConfirm={handleConfirmDelete}
        />
      )}
      {recomputingMeme && <ProgressModal title="Recomputing…" message="This may take a moment." />}
      {auth && <AuthModal mode={auth.mode} reason={auth.reason} onClose={() => setAuth(null)} />}
    </div>
  )
}
