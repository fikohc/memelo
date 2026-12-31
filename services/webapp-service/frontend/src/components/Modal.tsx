import { useEffect, useRef, ReactNode } from 'react'

interface Props {
  onClose: () => void
  canClose?: boolean
  children: ReactNode
}

export default function Modal({ onClose, canClose = true, children }: Props) {
  const containerRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const html = document.documentElement
    const scrollbarWidth = window.innerWidth - html.clientWidth
    const prevOverflow = html.style.overflow
    const prevPadding = html.style.paddingRight
    html.style.overflow = 'hidden'
    html.style.paddingRight = `${scrollbarWidth}px`
    return () => {
      html.style.overflow = prevOverflow
      html.style.paddingRight = prevPadding
    }
  }, [])

  // Take focus into the dialog so keys (Space, Enter) do not press the control
  // that opened it (a card button stays under the overlay), and put focus back
  // on that control when the dialog closes.
  useEffect(() => {
    const container = containerRef.current
    if (!container) return
    const previous = document.activeElement as HTMLElement | null
    if (!previous || !container.contains(previous)) {
      container.focus({ preventScroll: true })
    }
    return () => {
      if (previous && previous.isConnected) previous.focus({ preventScroll: true })
    }
  }, [])

  useEffect(() => {
    const handler = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && canClose) onClose()
    }
    window.addEventListener('keydown', handler)
    return () => window.removeEventListener('keydown', handler)
  }, [canClose, onClose])

  return (
    <div
      ref={containerRef}
      tabIndex={-1}
      className="fixed inset-0 z-50 bg-black/75 flex items-end sm:items-center justify-center sm:p-4 focus:outline-none"
      onClick={() => { if (canClose) onClose() }}
    >
      {children}
    </div>
  )
}
