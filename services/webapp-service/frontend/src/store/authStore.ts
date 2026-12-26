import { create } from 'zustand'
import { User, me, login, signup, logout } from '../api/client'
import { useMediaStore } from './mediaStore'

interface AuthState {
  // user is the logged-in user; null for an anonymous visitor.
  user: User | null
  // loaded: the login was read from the server.
  loaded: boolean

  init: () => Promise<void>
  login: (username: string, password: string) => Promise<void>
  signup: (username: string, password: string) => Promise<void>
  logout: () => Promise<void>
  // loggedOut forgets a login the server no longer accepts (a 401).
  loggedOut: () => void
}

// reload searches again: a login changes which memes there are and which
// of them can be changed.
function reload() {
  const { load, currentQuery, currentTags } = useMediaStore.getState()
  void load(currentQuery, currentTags)
}

export const useAuthStore = create<AuthState>((set, get) => ({
  user: null,
  loaded: false,

  init: async () => {
    try {
      set({ user: await me(), loaded: true })
    } catch (e) {
      console.error('get user failed', e)
      set({ user: null, loaded: true })
    }
  },

  login: async (username: string, password: string) => {
    set({ user: await login(username, password), loaded: true })
    reload()
  },

  signup: async (username: string, password: string) => {
    set({ user: await signup(username, password), loaded: true })
    reload()
  },

  logout: async () => {
    await logout()
    set({ user: null })
    reload()
  },

  loggedOut: () => {
    if (!get().user) return
    set({ user: null })
    reload()
  },
}))
