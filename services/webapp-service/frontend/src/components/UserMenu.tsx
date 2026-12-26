import { useEffect, useRef, useState } from 'react'
import { useAuthStore } from '../store/authStore'
import type { AuthMode } from './AuthModal'

interface Props {
  onAuth: (mode: AuthMode) => void
  // onLoggedOut runs after a logout, e.g. to close a meme view.
  onLoggedOut: () => void
}

// UserMenu is the header's login: Log in / Sign up for an anonymous visitor,
// the user's name with a Log out menu once logged in.
export default function UserMenu({ onAuth, onLoggedOut }: Props) {
  const user = useAuthStore(s => s.user)
  const loaded = useAuthStore(s => s.loaded)
  const logout = useAuthStore(s => s.logout)
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!open) return
    const handler = (e: MouseEvent) => {
      if (!ref.current?.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('mousedown', handler)
    return () => document.removeEventListener('mousedown', handler)
  }, [open])

  if (!loaded) return <div className="w-9 h-9 shrink-0" />

  if (!user) {
    return (
      <div className="shrink-0 flex items-center gap-2">
        <button
          onClick={() => onAuth('login')}
          className="rounded-lg border border-gray-700 hover:border-purple-500 hover:text-purple-300
                     px-3 py-2 text-sm font-medium text-white transition-colors whitespace-nowrap"
        >
          Log in
        </button>
        <button
          onClick={() => onAuth('signup')}
          className="hidden sm:block rounded-lg bg-purple-600 hover:bg-purple-700
                     px-3 py-2 text-sm font-medium text-white transition-colors whitespace-nowrap"
        >
          Sign up
        </button>
      </div>
    )
  }

  const handleLogout = async () => {
    setOpen(false)
    try {
      await logout()
      onLoggedOut()
    } catch (e) {
      console.error('logout failed', e)
    }
  }

  return (
    <div ref={ref} className="relative shrink-0">
      <button
        onClick={() => setOpen(o => !o)}
        className="flex items-center gap-2 rounded-lg hover:bg-gray-800 sm:pl-1 sm:pr-3 py-1 transition-colors"
        aria-label="Account"
        aria-expanded={open}
      >
        <span className="w-8 h-8 rounded-full bg-purple-600 flex items-center justify-center text-sm font-semibold uppercase">
          {user.username.charAt(0)}
        </span>
        <span className="hidden sm:inline max-w-[10rem] truncate text-sm text-gray-200">{user.username}</span>
      </button>
      {open && (
        <div className="absolute right-0 top-full mt-1 w-48 bg-gray-800 border border-gray-700 rounded-lg shadow-xl overflow-hidden z-20">
          <div className="px-3 py-2 text-xs text-gray-400 border-b border-gray-700 truncate">
            Logged in as <span className="text-gray-200">{user.username}</span>
          </div>
          <button
            onClick={handleLogout}
            className="w-full text-left px-3 py-2 text-sm text-white hover:bg-gray-700"
          >
            Log out
          </button>
        </div>
      )}
    </div>
  )
}
