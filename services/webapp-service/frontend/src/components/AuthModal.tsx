import { FormEvent, useState } from 'react'
import Modal from './Modal'
import Dialog from './Dialog'
import { useAuthStore } from '../store/authStore'

export type AuthMode = 'login' | 'signup'

interface Props {
  mode: AuthMode
  // reason says why the dialog opened, e.g. an action that needs a login.
  reason?: string
  onClose: () => void
}

const inputClass = `w-full rounded-lg bg-gray-800 border border-gray-700 px-3 py-2.5
  text-base sm:text-sm text-white placeholder-gray-500
  focus:outline-none focus:border-purple-500 focus:ring-1 focus:ring-purple-500`

// AuthModal logs a user in or signs them up; on a phone it is a bottom sheet.
export default function AuthModal({ mode: initialMode, reason, onClose }: Props) {
  const [mode, setMode] = useState<AuthMode>(initialMode)
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const { login, signup } = useAuthStore.getState()

  const isSignup = mode === 'signup'

  const switchMode = (next: AuthMode) => {
    setMode(next)
    setError(null)
    setConfirm('')
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (isSignup && password !== confirm) {
      setError('Passwords do not match')
      return
    }
    setBusy(true)
    setError(null)
    try {
      if (isSignup) await signup(username, password)
      else await login(username, password)
      onClose()
    } catch (err) {
      setError((err as Error).message || 'Something went wrong')
      setBusy(false)
    }
  }

  return (
    <Modal onClose={onClose} canClose={!busy}>
      <Dialog title={isSignup ? 'Sign up' : 'Log in'} onClose={onClose} canClose={!busy}
              className="w-full sm:max-w-sm overflow-hidden">
        <form onSubmit={submit} className="p-5 space-y-4 pb-[max(1.25rem,env(safe-area-inset-bottom))]">
          <div className="grid grid-cols-2 gap-1 rounded-lg bg-gray-800 p-1" role="tablist">
            {(['login', 'signup'] as AuthMode[]).map(m => (
              <button
                key={m}
                type="button"
                role="tab"
                aria-selected={mode === m}
                onClick={() => switchMode(m)}
                disabled={busy}
                className={`rounded-md py-2 text-sm font-medium transition-colors ${
                  mode === m ? 'bg-purple-600 text-white' : 'text-gray-400 hover:text-white'
                }`}
              >
                {m === 'login' ? 'Log in' : 'Sign up'}
              </button>
            ))}
          </div>

          {reason && <p className="text-sm text-gray-400">{reason}</p>}

          <label className="block space-y-1">
            <span className="text-xs font-medium text-gray-500 uppercase tracking-wide">Username</span>
            <input
              className={inputClass}
              value={username}
              onChange={e => setUsername(e.target.value)}
              autoComplete="username"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              autoFocus
              required
            />
            {isSignup && (
              <span className="block text-xs text-gray-500">3–32 characters: a–z, 0–9, _ . -</span>
            )}
          </label>

          <label className="block space-y-1">
            <span className="text-xs font-medium text-gray-500 uppercase tracking-wide">Password</span>
            <input
              className={inputClass}
              type="password"
              value={password}
              onChange={e => setPassword(e.target.value)}
              autoComplete={isSignup ? 'new-password' : 'current-password'}
              required
            />
            {isSignup && <span className="block text-xs text-gray-500">At least 8 characters</span>}
          </label>

          {isSignup && (
            <label className="block space-y-1">
              <span className="text-xs font-medium text-gray-500 uppercase tracking-wide">Repeat password</span>
              <input
                className={inputClass}
                type="password"
                value={confirm}
                onChange={e => setConfirm(e.target.value)}
                autoComplete="new-password"
                required
              />
            </label>
          )}

          {error && <p className="text-sm text-red-400" role="alert">{error}</p>}

          <button
            type="submit"
            disabled={busy}
            className="w-full rounded-lg bg-purple-600 hover:bg-purple-700 disabled:opacity-50
                       py-2.5 text-sm font-medium text-white transition-colors"
          >
            {busy ? (isSignup ? 'Signing up…' : 'Logging in…') : (isSignup ? 'Sign up' : 'Log in')}
          </button>
        </form>
      </Dialog>
    </Modal>
  )
}
