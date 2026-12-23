import { useState, useEffect, useRef } from 'react'
import { useMediaStore } from '../store/mediaStore'
import { TagInput } from './TagSuggest'

interface Props {
  query: string
  tags: string[]
  // onSearch runs the search: at once for a tag change, debounced for text.
  onSearch: (query: string, tags: string[]) => void
}

// SearchBar is the search text with the chosen tags as chips; typing
// suggests vocabulary tags.
export default function SearchBar({ query, tags, onSearch }: Props) {
  const vocabulary = useMediaStore(s => s.vocabulary)
  const [text, setText] = useState(query)
  const latest = useRef({ query, tags, onSearch })
  latest.current = { query, tags, onSearch }

  // Back/forward or a tag click changes the query from outside.
  useEffect(() => { setText(query) }, [query])

  useEffect(() => {
    if (text === latest.current.query) return
    const t = setTimeout(() => latest.current.onSearch(text, latest.current.tags), 400)
    return () => clearTimeout(t)
  }, [text])

  return (
    <TagInput
      className="flex-1 min-w-0"
      tags={tags}
      onTagsChange={(next, rest) => onSearch(rest ?? text, next)}
      text={text}
      onTextChange={setText}
      vocabulary={vocabulary}
      freeText
      placeholder="Search memes or #tags…"
    />
  )
}
