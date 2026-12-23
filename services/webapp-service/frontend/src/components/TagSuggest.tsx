import { useEffect, useMemo, useRef, useState, KeyboardEvent, ReactNode } from 'react'

// suggestTags lists the vocabulary tags that contain word, prefix matches
// first, without the excluded ones.
export function suggestTags(vocabulary: string[], word: string, exclude: string[], limit: number): string[] {
  const w = word.trim().toLowerCase()
  const skip = new Set(exclude)
  const prefix: string[] = []
  const inner: string[] = []
  for (const tag of vocabulary) {
    if (skip.has(tag)) continue
    if (w === '' || tag.startsWith(w)) prefix.push(tag)
    else if (tag.includes(w)) inner.push(tag)
  }
  return [...prefix, ...inner].slice(0, limit)
}

interface ChipProps {
  tag: string
  onRemove?: () => void
  onClick?: () => void
  // muted: a tag the meme has that is no longer in the vocabulary.
  muted?: boolean
}

// TagChip is a tag; with onRemove it has a × button, with onClick it is a
// button itself.
export function TagChip({ tag, onRemove, onClick, muted }: ChipProps) {
  const color = muted ? 'bg-gray-700/60 text-gray-300' : 'bg-purple-600/20 text-purple-300'
  const label = onClick ? (
    <button type="button" onClick={onClick} className="break-all text-left hover:text-white transition-colors"
            title={`Search for ${tag}`}>
      {tag}
    </button>
  ) : <span className="break-all">{tag}</span>
  return (
    <span className={`inline-flex items-center gap-0.5 max-w-full rounded-full pl-2 ${onRemove ? 'pr-0.5' : 'pr-2'} py-0.5
                      text-xs sm:text-sm ${color}`}>
      {label}
      {onRemove && (
        <button
          type="button"
          onMouseDown={e => e.preventDefault()}
          onClick={onRemove}
          aria-label={`Remove ${tag}`}
          className="shrink-0 w-6 h-6 sm:w-5 sm:h-5 grid place-items-center rounded-full hover:bg-white/10 hover:text-white"
        >
          <svg width="10" height="10" viewBox="0 0 10 10" fill="none" aria-hidden>
            <path d="M2 2l6 6M8 2l-6 6" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
          </svg>
        </button>
      )}
    </span>
  )
}

interface TagInputProps {
  tags: string[]
  // onTagsChange gets the new text too when picking a tag changed it.
  onTagsChange: (tags: string[], text?: string) => void
  text: string
  onTextChange: (text: string) => void
  vocabulary: string[]
  // freeText: the text is a search query too, and only its last word is
  // matched against the vocabulary; otherwise the text only picks a tag.
  freeText?: boolean
  placeholder?: string
  autoFocus?: boolean
  className?: string
  // isMuted marks chips of tags no longer in the vocabulary.
  isMuted?: (tag: string) => boolean
  trailing?: ReactNode
}

const lastWordRe = /(\S*)$/

// TagInput is a field of tag chips and a text input whose dropdown suggests
// vocabulary tags. ↑/↓ move, Enter/Tab pick, Esc closes, Backspace on an
// empty input removes the last chip.
export function TagInput({
  tags, onTagsChange, text, onTextChange, vocabulary, freeText, placeholder, autoFocus, className, isMuted, trailing,
}: TagInputProps) {
  const [focused, setFocused] = useState(false)
  const [open, setOpen] = useState(true)
  const [active, setActive] = useState(freeText ? -1 : 0)
  const inputRef = useRef<HTMLInputElement>(null)
  const listRef = useRef<HTMLUListElement>(null)

  const word = freeText ? (lastWordRe.exec(text)?.[1] ?? '') : text
  const suggestions = useMemo(
    () => (freeText && word === '' ? [] : suggestTags(vocabulary, word, tags, freeText ? 8 : 50)),
    [vocabulary, word, tags, freeText],
  )
  const shown = focused && open && suggestions.length > 0

  useEffect(() => { setActive(freeText ? -1 : 0) }, [word, freeText])
  useEffect(() => {
    if (active >= 0) listRef.current?.children[active]?.scrollIntoView({ block: 'nearest' })
  }, [active])

  const pick = (tag: string) => {
    const rest = freeText ? text.replace(lastWordRe, '').trimEnd() : ''
    onTextChange(rest)
    onTagsChange([...tags, tag], rest)
    setOpen(true)
    inputRef.current?.focus()
  }

  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Backspace' && text === '' && tags.length > 0) {
      onTagsChange(tags.slice(0, -1))
      return
    }
    if (!shown) {
      if (e.key === 'ArrowDown' && suggestions.length > 0) { setOpen(true); e.preventDefault() }
      return
    }
    switch (e.key) {
      case 'ArrowDown':
        setActive(a => (a + 1) % suggestions.length); e.preventDefault(); break
      case 'ArrowUp':
        setActive(a => (a <= 0 ? suggestions.length - 1 : a - 1)); e.preventDefault(); break
      case 'Enter':
        if (active >= 0) { pick(suggestions[active]); e.preventDefault() }
        break
      case 'Tab':
        if (word !== '' || !freeText) { pick(suggestions[Math.max(active, 0)]); e.preventDefault() }
        break
      case 'Escape':
        setOpen(false); e.preventDefault(); e.stopPropagation(); break
    }
  }

  return (
    <div className={`relative ${className ?? ''}`}>
      <div
        onClick={() => inputRef.current?.focus()}
        className={`flex flex-wrap items-center gap-1.5 rounded-lg bg-gray-800 px-2 py-1.5 min-h-[2.5rem] cursor-text
                    ${focused ? 'ring-2 ring-purple-500' : ''}`}
      >
        {tags.map(tag => (
          <TagChip key={tag} tag={tag} muted={isMuted?.(tag)}
                   onRemove={() => onTagsChange(tags.filter(t => t !== tag))} />
        ))}
        <input
          ref={inputRef}
          type={freeText ? 'search' : 'text'}
          value={text}
          autoFocus={autoFocus}
          onChange={e => { onTextChange(e.target.value); setOpen(true) }}
          onKeyDown={onKeyDown}
          onFocus={() => setFocused(true)}
          onBlur={() => setFocused(false)}
          placeholder={tags.length === 0 ? placeholder : ''}
          role="combobox"
          aria-expanded={shown}
          aria-autocomplete="list"
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
          className="flex-1 min-w-[6rem] bg-transparent px-1 py-0.5 text-base sm:text-sm text-white
                     placeholder-gray-500 outline-none"
        />
        {trailing}
      </div>
      {shown && (
        <ul
          ref={listRef}
          role="listbox"
          className="absolute left-0 right-0 top-full mt-1 z-30 max-h-60 overflow-y-auto rounded-lg
                     border border-gray-700 bg-gray-900 py-1 shadow-xl"
        >
          {suggestions.map((tag, i) => (
            <li
              key={tag}
              role="option"
              aria-selected={i === active}
              onMouseDown={e => e.preventDefault()}
              onClick={() => pick(tag)}
              onMouseEnter={() => setActive(i)}
              className={`flex items-center gap-2 px-3 py-2.5 sm:py-1.5 text-sm cursor-pointer
                          ${i === active ? 'bg-purple-600/30 text-white' : 'text-gray-300'}`}
            >
              <span className="text-purple-400" aria-hidden>#</span>
              <Highlight tag={tag} word={word} />
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

function Highlight({ tag, word }: { tag: string; word: string }) {
  const w = word.trim().toLowerCase()
  const at = w ? tag.indexOf(w) : -1
  if (at < 0) return <span className="break-all">{tag}</span>
  return (
    <span className="break-all">
      {tag.slice(0, at)}<span className="font-semibold text-white">{tag.slice(at, at + w.length)}</span>{tag.slice(at + w.length)}
    </span>
  )
}
