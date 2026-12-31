import { useEffect, useState, useMemo, useRef } from 'react'
import { Meme, updateMeme as updateMemeApi } from '../api/client'
import { useMediaStore } from '../store/mediaStore'
import Modal from './Modal'
import Dialog from './Dialog'
import { TagChip, TagInput } from './TagSuggest'

interface Props {
  index: number
  onClose: () => void
  // onTagClick searches for a tag clicked in the meme view.
  onTagClick?: (tag: string) => void
  onPrev?: () => void
  onNext?: () => void
  onRecompute?: () => void
  onDownload?: () => void
  onDelete?: () => void
}

// WIDE is the width from which the media and the fields sit side by side.
const WIDE = 1024
// SIDE_W is the width of the fields column in the wide layout (w-96).
const SIDE_W = 384
// HEADER_H is the height of the dialog's header bar.
const HEADER_H = 57
// MIN_WIDE_H keeps the fields column usable next to a very wide picture.
const MIN_WIDE_H = 420

function isWide(): boolean {
  return window.innerWidth >= WIDE
}

// computeMediaHeight is the height of the media box: in the wide layout the
// height of the whole row, so the picture fits without scrolling.
function computeMediaHeight(meme: Meme): number | null {
  const srcW = meme.original_w || meme.thumbnail_w
  const srcH = meme.original_h || meme.thumbnail_h
  if (!srcW || !srcH) return null
  const ratio = srcW / srcH
  if (isWide()) {
    const dialogW = Math.min(1200, window.innerWidth - 128)
    const maxH = window.innerHeight * 0.9 - HEADER_H
    return Math.round(Math.min(Math.max((dialogW - SIDE_W) / ratio, MIN_WIDE_H), maxH))
  }
  const isMobile = window.innerWidth < 640
  const dialogW = isMobile ? window.innerWidth : Math.min(window.innerWidth - 64, 768)
  const maxH = window.innerHeight * (isMobile ? 0.45 : 0.6)
  return Math.round(Math.min(dialogW / ratio, maxH))
}

// useViewport changes on every window resize, so sizes are computed again.
function useViewport(): string {
  const [size, setSize] = useState(() => `${window.innerWidth}x${window.innerHeight}`)
  useEffect(() => {
    const handler = () => setSize(`${window.innerWidth}x${window.innerHeight}`)
    window.addEventListener('resize', handler)
    return () => window.removeEventListener('resize', handler)
  }, [])
  return size
}

type EditableField = "id" | 'caption' | 'on_screen_text' | 'audio_transcript' | 'audio_track'

const FIELD_LABELS: Record<EditableField, string> = {
  id: "Id",
  caption: 'Caption',
  on_screen_text: 'On-screen text',
  audio_transcript: 'Audio transcript',
  audio_track: 'Audio track',
}

function PencilIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 20 20" fill="none" className="shrink-0">
      <path d="M14.85 2.15a2.12 2.12 0 0 1 3 3L6.5 16.5l-4 1 1-4L14.85 2.15z"
        stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round"/>
    </svg>
  )
}

interface FieldRowProps {
  label: string
  value: string
  fieldKey: EditableField
  onSave: (key: EditableField, value: string) => Promise<void>
  readOnly?: boolean
  copyable?: boolean
}

interface TagEditorProps {
  tags: string[]
  edited: boolean
  onSave: (tags: string[]) => Promise<void>
  onTagClick?: (tag: string) => void
}

// TagEditor shows the meme's tags as chips (a click searches for the tag);
// the pencil edits them: only vocabulary tags can be added, Save stores them.
function TagEditor({ tags, edited, onSave, onTagClick }: TagEditorProps) {
  const vocabulary = useMediaStore(s => s.vocabulary)
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState(tags)
  const [text, setText] = useState('')
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const tagsKey = tags.join('\u0000')

  useEffect(() => {
    setDraft(tags)
    setEditing(false)
    setError(null)
  }, [tagsKey]) // eslint-disable-line react-hooks/exhaustive-deps

  const known = useMemo(() => new Set(vocabulary), [vocabulary])
  const changed = draft.join('\u0000') !== tagsKey

  const handleSave = async () => {
    if (!changed) { setEditing(false); return }
    setSaving(true)
    setError(null)
    try {
      await onSave(draft)
      setEditing(false)
    } catch (e) {
      setError((e as Error).message || 'Save failed')
    } finally {
      setSaving(false)
    }
  }

  const cancel = () => { setDraft(tags); setText(''); setError(null); setEditing(false) }

  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between gap-2">
        <span className="flex items-center gap-1.5 text-xs font-medium text-gray-500 uppercase tracking-wide">
          Tags
          {edited && (
            <span className="normal-case tracking-normal font-normal px-1.5 rounded bg-gray-800 text-gray-400"
                  title="Edited by hand: automatic tagging keeps these tags">
              edited
            </span>
          )}
        </span>
        {!editing && (
          <button
            onClick={() => { setDraft(tags); setText(''); setEditing(true) }}
            className="text-gray-500 hover:text-purple-400 transition-colors p-0.5"
            aria-label="Edit tags"
          >
            <PencilIcon />
          </button>
        )}
      </div>
      {editing ? (
        <div
          className="space-y-1"
          onKeyDown={e => { if (e.key === 'Escape' && !e.defaultPrevented) { e.stopPropagation(); cancel() } }}
        >
          <TagInput
            tags={draft}
            onTagsChange={setDraft}
            text={text}
            onTextChange={setText}
            vocabulary={vocabulary}
            isMuted={tag => !known.has(tag)}
            placeholder={vocabulary.length ? 'Add a tag…' : 'No tags in the vocabulary'}
            autoFocus
          />
          {error && <p className="text-xs text-red-400">{error}</p>}
          <div className="flex gap-2">
            <button
              onClick={handleSave}
              disabled={saving}
              className="text-xs bg-purple-600 hover:bg-purple-700 disabled:opacity-50 text-white rounded px-2 py-1 transition-colors"
            >
              {saving ? 'Saving…' : 'Save'}
            </button>
            <button
              onClick={cancel}
              className="text-xs text-gray-400 hover:text-white rounded px-2 py-1 transition-colors"
            >
              Cancel
            </button>
          </div>
        </div>
      ) : tags.length === 0 ? (
        <span className="text-sm text-gray-500 italic">none</span>
      ) : (
        <ul className="flex flex-wrap gap-1.5">
          {tags.map(tag => (
            <li key={tag} className="max-w-full">
              <TagChip tag={tag} muted={vocabulary.length > 0 && !known.has(tag)}
                       onClick={onTagClick ? () => onTagClick(tag) : undefined} />
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

function FieldRow({ label, value, fieldKey, onSave, readOnly, copyable }: FieldRowProps) {
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState(value)
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [copied, setCopied] = useState(false)
  const textareaRef = useRef<HTMLTextAreaElement>(null)

  const handleCopy = () => {
    navigator.clipboard.writeText(value).then(() => {
      setCopied(true)
      setTimeout(() => setCopied(false), 1500)
    })
  }

  useEffect(() => {
    setDraft(value)
    setEditing(false)
  }, [value])

  useEffect(() => {
    if (editing) textareaRef.current?.focus()
  }, [editing])

  const handleSave = async () => {
    if (draft === value) { setEditing(false); return }
    setSaving(true)
    setError(null)
    try {
      await onSave(fieldKey, draft)
      setEditing(false)
    } catch {
      setError('Save failed')
    } finally {
      setSaving(false)
    }
  }

  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs font-medium text-gray-500 uppercase tracking-wide">{label}</span>
        <div className="flex items-center gap-1">
          {copyable && (
            <button
              onClick={handleCopy}
              className="text-gray-500 hover:text-purple-400 transition-colors p-0.5"
              aria-label="Copy"
            >
              {copied ? (
                <svg width="14" height="14" viewBox="0 0 20 20" fill="none" className="shrink-0">
                  <path d="M4 10l5 5 7-7" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round"/>
                </svg>
              ) : (
                <svg width="14" height="14" viewBox="0 0 20 20" fill="none" className="shrink-0">
                  <rect x="7" y="7" width="10" height="10" rx="1.5" stroke="currentColor" strokeWidth="1.8"/>
                  <path d="M13 7V5a1.5 1.5 0 0 0-1.5-1.5h-7A1.5 1.5 0 0 0 3 5v7A1.5 1.5 0 0 0 4.5 13.5H7" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round"/>
                </svg>
              )}
            </button>
          )}
          {!readOnly && !editing && (
            <button
              onClick={() => { setDraft(value); setEditing(true) }}
              className="text-gray-500 hover:text-purple-400 transition-colors p-0.5"
              aria-label={`Edit ${label}`}
            >
              <PencilIcon />
            </button>
          )}
        </div>
      </div>
      {!readOnly && editing ? (
        <div className="space-y-1">
          <textarea
            ref={textareaRef}
            value={draft}
            onChange={e => setDraft(e.target.value)}
            rows={3}
            className="w-full bg-gray-800 border border-gray-600 focus:border-purple-500 rounded px-2 py-1
                       text-sm text-white resize-none outline-none"
          />
          {error && <p className="text-xs text-red-400">{error}</p>}
          <div className="flex gap-2">
            <button
              onClick={handleSave}
              disabled={saving}
              className="text-xs bg-purple-600 hover:bg-purple-700 disabled:opacity-50 text-white rounded px-2 py-1 transition-colors"
            >
              {saving ? 'Saving…' : 'Save'}
            </button>
            <button
              onClick={() => setEditing(false)}
              className="text-xs text-gray-400 hover:text-white rounded px-2 py-1 transition-colors"
            >
              Cancel
            </button>
          </div>
        </div>
      ) : (
        <p className={`text-sm font-mono break-all ${value ? 'text-gray-300' : 'text-gray-600 italic'}`}>
          {value || 'empty'}
        </p>
      )}
    </div>
  )
}

export default function MemeModal({ index, onClose, onTagClick, onPrev, onNext, onRecompute, onDownload, onDelete }: Props) {
  const meme = useMediaStore(s => index >= 0 ? s.memes[index] : s.detachedMeme)
  const updateMemeInStore = useMediaStore(s => s.updateMeme)

  const isVideo = meme?.type === 'video'
  const [loaded, setLoaded] = useState(isVideo ?? false)
  const viewport = useViewport()
  const mediaHeight = useMemo(() => meme ? computeMediaHeight(meme) : null, [meme?.id, viewport]) // eslint-disable-line react-hooks/exhaustive-deps
  const [dropdownOpen, setDropdownOpen] = useState(false)
  const dropdownRef = useRef<HTMLDivElement>(null)
  const videoRef = useRef<HTMLVideoElement>(null)

  useEffect(() => {
    if (!dropdownOpen) return
    const handler = (e: MouseEvent) => {
      if (!dropdownRef.current?.contains(e.target as Node)) setDropdownOpen(false)
    }
    document.addEventListener('mousedown', handler)
    return () => document.removeEventListener('mousedown', handler)
  }, [dropdownOpen])

  useEffect(() => {
    if (!isVideo) setLoaded(false)
  }, [meme?.id, isVideo]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    const handler = (e: KeyboardEvent) => {
      // Arrows move the cursor while typing in a field.
      const el = e.target as HTMLElement | null
      if (el?.closest('input, textarea, select, [contenteditable="true"]')) return
      if (e.key === 'ArrowLeft') onPrev?.()
      if (e.key === 'ArrowRight') onNext?.()
      if (e.key === ' ' || e.code === 'Space') {
        // Space activates the control that has focus (Close, prev/next, a menu
        // item); on the opened video it toggles play/pause.
        if (el?.closest('button, a, [role="button"]')) return
        if (!isVideo) return
        const video = videoRef.current
        if (!video) return
        e.preventDefault()
        if (e.repeat) return
        if (video.paused || video.ended) void video.play()
        else video.pause()
      }
    }
    window.addEventListener('keydown', handler)
    return () => window.removeEventListener('keydown', handler)
  }, [onPrev, onNext, isVideo])

  if (!meme) return null

  const handleFieldSave = async (key: EditableField, value: string) => {
    const updated = await updateMemeApi(meme.id, { [key]: value })
    updateMemeInStore(updated)
  }

  const handleTagsSave = async (tags: string[]) => {
    const updated = await updateMemeApi(meme.id, { tags })
    updateMemeInStore(updated)
  }

  const mediaStyle = mediaHeight ? { height: mediaHeight } : {}
  // In the wide layout the row takes the media height and the fields column
  // scrolls by itself.
  const rowStyle = mediaHeight && isWide() ? { height: mediaHeight } : {}

  return (
    <Modal onClose={onClose}>
      {onPrev && (
        <button
          onClick={e => { e.stopPropagation(); onPrev() }}
          className="hidden sm:flex fixed left-3 top-1/2 -translate-y-1/2 z-[60] items-center justify-center
                     w-11 h-11 rounded-full bg-black/60 hover:bg-purple-600/80 backdrop-blur-sm
                     text-white transition-all duration-150 hover:scale-110 focus:outline-none"
          aria-label="Previous"
        >
          <svg width="20" height="20" viewBox="0 0 20 20" fill="none">
            <path d="M13 4l-6 6 6 6" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"/>
          </svg>
        </button>
      )}
      {onNext && (
        <button
          onClick={e => { e.stopPropagation(); onNext() }}
          className="hidden sm:flex fixed right-3 top-1/2 -translate-y-1/2 z-[60] items-center justify-center
                     w-11 h-11 rounded-full bg-black/60 hover:bg-purple-600/80 backdrop-blur-sm
                     text-white transition-all duration-150 hover:scale-110 focus:outline-none"
          aria-label="Next"
        >
          <svg width="20" height="20" viewBox="0 0 20 20" fill="none">
            <path d="M7 4l6 6-6 6" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"/>
          </svg>
        </button>
      )}
      <div className="relative w-full sm:max-w-3xl lg:max-w-[min(1200px,calc(100vw-8rem))]">
      <Dialog onClose={onClose} className="w-full max-h-[90dvh] sm:max-h-[90vh] overflow-y-auto lg:overflow-hidden"
              onSwipeLeft={onNext} onSwipeRight={onPrev}>
        <div className="lg:flex" style={rowStyle}>
        <div className="relative w-full bg-black flex items-center justify-center overflow-hidden
                        lg:flex-1 lg:min-w-0 lg:rounded-bl-xl" style={mediaStyle}>
          {!loaded && (
            <div className="absolute inset-0 flex items-center justify-center bg-gray-900">
              <div className="w-8 h-8 border-2 border-purple-500 border-t-transparent rounded-full animate-spin" />
            </div>
          )}
          {isVideo ? (
            <video
              key={meme.id}
              ref={videoRef}
              src={meme.original_url}
              controls
              autoPlay
              className="w-full h-full object-contain"
            />
          ) : (
            <img
              key={meme.id}
              src={meme.original_url || meme.thumbnail_url}
              alt={meme.caption || 'meme'}
              className="w-full h-full object-contain"
              style={{ opacity: loaded ? 1 : 0 }}
              onLoad={() => setLoaded(true)}
            />
          )}
          {onPrev && (
            <button
              onClick={e => { e.stopPropagation(); onPrev() }}
              className="sm:hidden absolute left-2 top-1/2 -translate-y-1/2 z-10 flex items-center justify-center
                         w-9 h-9 rounded-full bg-black/60 text-white"
              aria-label="Previous"
            >
              <svg width="18" height="18" viewBox="0 0 20 20" fill="none">
                <path d="M13 4l-6 6 6 6" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"/>
              </svg>
            </button>
          )}
          {onNext && (
            <button
              onClick={e => { e.stopPropagation(); onNext() }}
              className="sm:hidden absolute right-2 top-1/2 -translate-y-1/2 z-10 flex items-center justify-center
                         w-9 h-9 rounded-full bg-black/60 text-white"
              aria-label="Next"
            >
              <svg width="18" height="18" viewBox="0 0 20 20" fill="none">
                <path d="M7 4l6 6-6 6" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round"/>
              </svg>
            </button>
          )}
        </div>
        <div className="lg:w-96 lg:shrink-0 lg:overflow-y-auto lg:border-l lg:border-gray-800">
        <div className="flex items-center justify-between px-3 py-1.5">
          <div>
            {meme.edited && (
              <span className="text-xs bg-yellow-500/20 text-yellow-400 rounded px-1.5 py-0.5">Edited</span>
            )}
          </div>
          {(onRecompute || onDownload || onDelete) && (
            <div className="relative" ref={dropdownRef}>
              <button
                onClick={() => setDropdownOpen(o => !o)}
                className="bg-black/40 hover:bg-black/70 text-white rounded px-2.5 py-1 text-base leading-none transition-colors"
                title="More options"
              >
                ···
              </button>
              {dropdownOpen && (
                <div className="absolute right-0 top-full mt-1 w-36 bg-gray-800 border border-gray-700 rounded-lg shadow-xl overflow-hidden z-10">
                  {onRecompute && (
                    <button
                      onClick={() => { setDropdownOpen(false); onRecompute() }}
                      className="w-full text-left px-3 py-2 text-sm text-white hover:bg-gray-700"
                    >
                      Recompute
                    </button>
                  )}
                  {onDownload && (
                    <button
                      onClick={() => { setDropdownOpen(false); onDownload() }}
                      className="w-full text-left px-3 py-2 text-sm text-white hover:bg-gray-700"
                    >
                      Download
                    </button>
                  )}
                  {onDelete && (
                    <button
                      onClick={() => { setDropdownOpen(false); onDelete() }}
                      className="w-full text-left px-3 py-2 text-sm text-red-400 hover:bg-gray-700"
                    >
                      Delete
                    </button>
                  )}
                </div>
              )}
            </div>
          )}
        </div>
        <div className="p-4 space-y-4">
          <FieldRow
            key="id"
            label={FIELD_LABELS['id']}
            value={meme.id}
            fieldKey="id"
            onSave={handleFieldSave}
            readOnly
            copyable
          />
          <TagEditor tags={meme.tags ?? []} edited={meme.tags_edited ?? false}
                     onSave={handleTagsSave} onTagClick={onTagClick} />
          {((['caption', 'on_screen_text', 'audio_transcript', 'audio_track'] as EditableField[])).map(key => (
            <FieldRow
              key={key}
              label={FIELD_LABELS[key]}
              value={meme[key] ?? ''}
              fieldKey={key}
              onSave={handleFieldSave}
            />
          ))}
        </div>
        </div>
        </div>
      </Dialog>
      </div>
    </Modal>
  )
}
